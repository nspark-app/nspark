package syncremote

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebDAVReadAndConditionalWrites(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		username, credential, ok := request.BasicAuth()
		if !ok || username != "user" || credential != "test-credential" || request.URL.Path != "/sync.bin" {
			t.Error("incorrect request path or authentication")
		}
		switch request.Method {
		case http.MethodGet:
			writer.Header().Set("ETag", `"v1"`)
			_, _ = io.WriteString(writer, "opaque")
		case http.MethodPut:
			body, err := io.ReadAll(request.Body)
			if err != nil || string(body) != "next" || request.Header.Get("Content-Type") != "application/octet-stream" {
				t.Errorf("PUT body = %q, error=%v", body, err)
			}
			match, noneMatch := request.Header.Get("If-Match"), request.Header.Get("If-None-Match")
			if !(match == `"v1"` && noneMatch == "" || match == "" && noneMatch == "*") {
				t.Errorf("invalid conditions: %q, %q", match, noneMatch)
			}
			writer.Header().Set("ETag", `"v2"`)
			writer.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected method %s", request.Method)
		}
	}))
	t.Cleanup(server.Close)
	store, err := NewWebDAV(server.URL+"/sync.bin", "user", "test-credential", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	object, err := store.Read(t.Context())
	if err != nil || string(object.Data) != "opaque" || object.Version != `"v1"` {
		t.Fatalf("Read() = %+v, %v", object, err)
	}
	for _, options := range []WriteOptions{{ExpectedVersion: object.Version}, {RequireAbsent: true}} {
		updated, err := store.Write(t.Context(), []byte("next"), options)
		if err != nil || updated.Version != `"v2"` || updated.Data != nil {
			t.Fatalf("Write() = %+v, %v", updated, err)
		}
	}
}

func TestWebDAVRejectsUnsafeConditionsBeforeTransport(t *testing.T) {
	cases := []struct {
		name    string
		options WriteOptions
	}{
		{name: "unconditional"},
		{name: "both", options: WriteOptions{ExpectedVersion: `"v1"`, RequireAbsent: true}},
		{name: "wildcard", options: WriteOptions{ExpectedVersion: "*"}},
		{name: "weak", options: WriteOptions{ExpectedVersion: `W/"v1"`}},
		{name: "list", options: WriteOptions{ExpectedVersion: `"v1", "v2"`}},
		{name: "unquoted", options: WriteOptions{ExpectedVersion: "v1"}},
		{name: "header injection", options: WriteOptions{ExpectedVersion: "\"v1\"\r\nX-Header: value"}},
		{name: "oversized", options: WriteOptions{ExpectedVersion: `"` + strings.Repeat("v", 1024) + `"`}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test, "webdav", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				test.Fatal("invalid condition reached transport")
				return nil, nil
			})})
			if _, err := store.Write(test.Context(), []byte("data"), testCase.options); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("Write() = %v", err)
			}
		})
	}
}

func TestWebDAVWriteSendsExactCondition(t *testing.T) {
	for name, options := range map[string]WriteOptions{
		"create": {RequireAbsent: true}, "update": {ExpectedVersion: `"v1"`},
	} {
		t.Run(name, func(test *testing.T) {
			store := newTestStore(test, "webdav", &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Header.Get("If-Match") != options.ExpectedVersion {
					test.Error("exact If-Match condition lost")
				}
				wantNoneMatch := ""
				if options.RequireAbsent {
					wantNoneMatch = "*"
				}
				if request.Header.Get("If-None-Match") != wantNoneMatch {
					test.Error("creation condition lost")
				}
				response := testResponse(http.StatusNoContent, "")
				response.Header.Set("ETag", `"v2"`)
				return response, nil
			})})
			if _, err := store.Write(test.Context(), []byte("opaque"), options); err != nil {
				test.Fatal(err)
			}
		})
	}
}

func TestWebDAVRequiresStrongResponseVersion(t *testing.T) {
	cases := []struct {
		name     string
		versions []string
	}{
		{name: "missing"}, {name: "weak", versions: []string{`W/"v1"`}},
		{name: "duplicate", versions: []string{`"v1"`, `"v2"`}},
		{name: "list", versions: []string{`"v1", "v2"`}},
		{name: "wildcard", versions: []string{"*"}}, {name: "bare", versions: []string{"v1"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test, "webdav", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				response := testResponse(http.StatusOK, "opaque")
				for _, version := range testCase.versions {
					response.Header.Add("ETag", version)
				}
				return response, nil
			})})
			object, err := store.Read(test.Context())
			if !errors.Is(err, ErrResponse) || object.Data != nil || object.Version != "" {
				test.Fatalf("Read() = %+v, %v", object, err)
			}
			if _, err := store.Write(test.Context(), nil, WriteOptions{RequireAbsent: true}); !errors.Is(err, ErrResponse) {
				test.Fatalf("Write() = %v", err)
			}
		})
	}
}

func TestWebDAVReadObjectSizeLimit(test *testing.T) {
	for name, size := range map[string]int{
		"at limit":   MaxWebDAVObjectBytes,
		"over limit": MaxWebDAVObjectBytes + 1,
	} {
		test.Run(name, func(subtest *testing.T) {
			store := newTestStore(subtest, "webdav", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				response := testResponse(http.StatusOK, strings.Repeat("x", size))
				response.Header.Set("ETag", `"v1"`)
				return response, nil
			})})
			object, err := store.Read(subtest.Context())
			if size > MaxWebDAVObjectBytes {
				if !errors.Is(err, ErrTooLarge) || object.Data != nil {
					subtest.Fatalf("oversized Read: %+v, %v", object, err)
				}
				return
			}
			if err != nil || len(object.Data) != size {
				subtest.Fatalf("boundary Read: len=%d, %v", len(object.Data), err)
			}
		})
	}
}
