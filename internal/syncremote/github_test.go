package syncremote

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	oldBlobSHA = "95b966ae1c166bd92f8ae7d1c313e738c731dfc3"
	newBlobSHA = "329688480d39049927147c162b9d2deaf885005f"
)

func TestGitHubReadAndConditionalWrites(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/v3/repos/owner/repo/contents/sync/payload.bin" ||
			request.Header.Get("Authorization") != "Bearer test-token" ||
			request.Header.Get("X-GitHub-Api-Version") != githubAPIVersion {
			t.Error("incorrect GitHub request metadata")
		}
		if request.Method == http.MethodGet {
			_, _ = io.WriteString(writer, fmt.Sprintf(
				`{"type":"file","encoding":"base64","content":"b3BhcXVl\n","size":6,"sha":%q,"name":"payload.bin"}`, oldBlobSHA))
			return
		}
		if request.Method != http.MethodPut {
			t.Errorf("unexpected method: %s", request.Method)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var payload map[string]string
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
			return
		}
		if payload["content"] != "bmV4dA==" || payload["message"] != "sync" {
			t.Errorf("incorrect GitHub payload: %+v", payload)
		}
		if sha, exists := payload["sha"]; exists && sha != oldBlobSHA {
			t.Errorf("incorrect expected SHA: %q", sha)
		}
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, fmt.Sprintf(`{"content":{"sha":%q},"commit":{"sha":%q}}`, newBlobSHA, oldBlobSHA))
	}))
	t.Cleanup(server.Close)
	store, err := NewGitHubFile(server.URL+"/api/v3", "owner", "repo", "sync/payload.bin", "test-token", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	object, err := store.Read(t.Context())
	if err != nil || object.Version != oldBlobSHA || string(object.Data) != "opaque" {
		t.Fatalf("Read() = %+v, %v", object, err)
	}
	for _, options := range []WriteOptions{
		{ExpectedVersion: object.Version, CommitMessage: "sync"},
		{RequireAbsent: true, CommitMessage: "sync"},
	} {
		updated, err := store.Write(t.Context(), []byte("next"), options)
		if err != nil || updated.Version != newBlobSHA || updated.Data != nil {
			t.Fatalf("Write() = %+v, %v", updated, err)
		}
	}
}

func TestGitHubCreationOmitsSHA(t *testing.T) {
	store := newTestStore(t, "github", &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		if _, exists := payload["sha"]; exists || payload["message"] != defaultCommitMessage {
			t.Fatalf("creation payload = %+v", payload)
		}
		return testResponse(http.StatusCreated, fmt.Sprintf(`{"content":{"sha":%q}}`, newBlobSHA)), nil
	})})
	if _, err := store.Write(t.Context(), nil, WriteOptions{RequireAbsent: true}); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubUpdateSendsExactSHA(t *testing.T) {
	store := newTestStore(t, "github", &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		if payload["sha"] != oldBlobSHA {
			t.Fatalf("update lost exact SHA: %+v", payload)
		}
		return testResponse(http.StatusOK, fmt.Sprintf(`{"content":{"sha":%q}}`, newBlobSHA)), nil
	})})
	if _, err := store.Write(t.Context(), nil, WriteOptions{ExpectedVersion: oldBlobSHA}); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubRepositoryPaths(t *testing.T) {
	for _, filePath := range []string{"", "/absolute", "../escape", "a/./b", "a//b", "a\\b", "a/..", "a\x00b", string([]byte{0xff})} {
		t.Run(filePath, func(test *testing.T) {
			if _, err := NewGitHubFile("https://api.github.com", "owner", "repo", filePath, "", nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("path %q: %v", filePath, err)
			}
		})
	}
	for _, part := range []string{"", "../other", "owner/repo", "?query", "#fragment"} {
		t.Run("repository "+part, func(test *testing.T) {
			if _, err := NewGitHubFile("https://api.github.com", part, "repo", "file", "", nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("owner %q: %v", part, err)
			}
			if _, err := NewGitHubFile("https://api.github.com", "owner", part, "file", "", nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("repository %q: %v", part, err)
			}
		})
	}
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/api v3/repos/owner/repo/contents/sync/a b%?#中文.bin" || request.URL.RawQuery != "" || request.URL.Fragment != "" {
			t.Errorf("incorrect escaped URL: %s", request.URL)
		}
		return testResponse(http.StatusNotFound, ""), nil
	})}
	store, err := NewGitHubFile("https://enterprise.test/api%20v3", "owner", "repo", "sync/a b%?#中文.bin", "", client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestGitHubRejectsInvalidContentResponse(t *testing.T) {
	cases := map[string]string{
		"directory": `[]`, "null": `null`, "missing fields": `{}`,
		"not base64":    fmt.Sprintf(`{"type":"file","encoding":"none","content":"","sha":%q,"size":0}`, oldBlobSHA),
		"missing size":  fmt.Sprintf(`{"type":"file","encoding":"base64","content":"","sha":%q}`, oldBlobSHA),
		"wrong size":    fmt.Sprintf(`{"type":"file","encoding":"base64","content":"YQ==","sha":%q,"size":0}`, oldBlobSHA),
		"null content":  fmt.Sprintf(`{"type":"file","encoding":"base64","content":null,"sha":%q,"size":0}`, oldBlobSHA),
		"bad base64":    fmt.Sprintf(`{"type":"file","encoding":"base64","content":"YR==","sha":%q,"size":1}`, oldBlobSHA),
		"base64 spaces": fmt.Sprintf(`{"type":"file","encoding":"base64","content":"Y Q==","sha":%q,"size":1}`, oldBlobSHA),
		"oversized":     fmt.Sprintf(`{"type":"file","encoding":"base64","content":"","sha":%q,"size":%d}`, oldBlobSHA, MaxGitHubFileBytes+1),
		"bad sha":       `{"type":"file","encoding":"base64","content":"","sha":"*","size":0}`,
	}
	for name, payload := range cases {
		t.Run(name, func(test *testing.T) {
			body := &observedBody{Reader: strings.NewReader(payload)}
			store := newTestStore(test, "github", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
			})})
			object, err := store.Read(test.Context())
			if !errors.Is(err, ErrResponse) || object.Data != nil || object.Version != "" || !body.closed {
				test.Fatalf("Read() = %+v, %v, closed=%v", object, err, body.closed)
			}
		})
	}
}

func TestGitHubRejectsInvalidWriteResponse(t *testing.T) {
	for name, payload := range map[string]string{
		"top-level SHA": fmt.Sprintf(`{"sha":%q}`, newBlobSHA),
		"commit SHA":    fmt.Sprintf(`{"commit":{"sha":%q}}`, newBlobSHA),
		"null content":  `{"content":null}`, "invalid SHA": `{"content":{"sha":"*"}}`,
	} {
		t.Run(name, func(test *testing.T) {
			store := newTestStore(test, "github", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return testResponse(http.StatusCreated, payload), nil
			})})
			object, err := store.Write(test.Context(), nil, WriteOptions{RequireAbsent: true})
			if !errors.Is(err, ErrResponse) || object.Version != "" {
				test.Fatalf("Write() = %+v, %v", object, err)
			}
		})
	}
}

func TestGitHubRejectsInvalidWritesBeforeTransport(t *testing.T) {
	cases := []struct {
		name    string
		data    []byte
		options WriteOptions
		want    error
	}{
		{name: "unconditional", want: ErrInvalidRequest},
		{name: "both conditions", options: WriteOptions{ExpectedVersion: oldBlobSHA, RequireAbsent: true}, want: ErrInvalidRequest},
		{name: "wildcard sha", options: WriteOptions{ExpectedVersion: "*"}, want: ErrInvalidRequest},
		{name: "etag instead of sha", options: WriteOptions{ExpectedVersion: `"v1"`}, want: ErrInvalidRequest},
		{name: "control message", options: WriteOptions{RequireAbsent: true, CommitMessage: "message\n"}, want: ErrInvalidRequest},
		{name: "long message", options: WriteOptions{RequireAbsent: true, CommitMessage: strings.Repeat("x", maxCommitMessageChars+1)}, want: ErrInvalidRequest},
		{name: "invalid utf8", options: WriteOptions{RequireAbsent: true, CommitMessage: string([]byte{0xff})}, want: ErrInvalidRequest},
		{name: "oversized", options: WriteOptions{RequireAbsent: true}, data: make([]byte, MaxGitHubFileBytes+1), want: ErrTooLarge},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test, "github", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				test.Fatal("invalid write reached transport")
				return nil, nil
			})})
			if _, err := store.Write(test.Context(), testCase.data, testCase.options); !errors.Is(err, testCase.want) {
				test.Fatalf("Write() = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestGitHubSmallFileBoundary(t *testing.T) {
	for _, size := range []int{0, MaxGitHubFileBytes} {
		t.Run(fmt.Sprint(size), func(test *testing.T) {
			data := strings.Repeat("a", size)
			encoded := base64.StdEncoding.EncodeToString([]byte(data))
			store := newTestStore(test, "github", &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method == http.MethodGet {
					return testResponse(http.StatusOK, fmt.Sprintf(
						`{"type":"file","encoding":"base64","content":%q,"sha":%q,"size":%d}`, encoded, oldBlobSHA, size)), nil
				}
				return testResponse(http.StatusOK, fmt.Sprintf(`{"content":{"sha":%q}}`, newBlobSHA)), nil
			})})
			object, err := store.Read(test.Context())
			if err != nil || string(object.Data) != data {
				test.Fatalf("Read() size=%d, err=%v", len(object.Data), err)
			}
			if _, err := store.Write(test.Context(), object.Data, WriteOptions{ExpectedVersion: object.Version}); err != nil {
				test.Fatal(err)
			}
		})
	}
}
