package syncremote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
)

type testStore interface {
	Read(context.Context) (Object, error)
	Write(context.Context, []byte, WriteOptions) (Object, error)
}

func newTestStore(test *testing.T, provider string, client *http.Client) testStore {
	test.Helper()
	if provider == "webdav" {
		store, err := NewWebDAV("https://remote.test/private-object", "user", "test-credential", client)
		if err != nil {
			test.Fatal(err)
		}
		return store
	}
	store, err := NewGitHubFile("https://remote.test", "owner", "repo", "private-object", "test-credential", client)
	if err != nil {
		test.Fatal(err)
	}
	return store
}

func TestEndpointRequiresHTTPSWithoutCredentialsOrQuery(t *testing.T) {
	for _, endpoint := range []string{
		"", ":", "http://remote.test/object", "http://127.0.0.1/object", "file:///object",
		"https://:443/object", "https://user:test-credential@remote.test/object", "https://remote.test/object?",
		"https://remote.test/object?token=test-credential", "https://remote.test/object#", "https://remote.test/a%00b",
	} {
		t.Run(endpoint, func(test *testing.T) {
			if _, err := NewWebDAV(endpoint, "", "", nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("NewWebDAV() = %v", err)
			}
			if _, err := NewGitHubFile(endpoint, "owner", "repo", "object", "", nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("NewGitHubFile() = %v", err)
			}
		})
	}
}

func TestRemoteRefusesRedirectsWithoutMutatingClient(t *testing.T) {
	for _, provider := range []string{"webdav", "github"} {
		for _, status := range []int{301, 302, 303, 307, 308} {
			for _, target := range []string{"https://other.test/object", "http://remote.test/object", "/moved"} {
				t.Run(fmt.Sprintf("%s/%d/%s", provider, status, target), func(test *testing.T) {
					calls := 0
					originalPolicy := errors.New("original policy")
					client := &http.Client{
						CheckRedirect: func(*http.Request, []*http.Request) error { return originalPolicy },
						Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
							calls++
							response := testResponse(status, "")
							response.Header.Set("Location", target)
							return response, nil
						}),
					}
					store := newTestStore(test, provider, client)
					if _, err := store.Read(test.Context()); !errors.Is(err, ErrResponse) {
						test.Fatalf("Read redirect = %v", err)
					}
					if _, err := store.Write(test.Context(), []byte("opaque"), WriteOptions{RequireAbsent: true}); !errors.Is(err, ErrResponse) {
						test.Fatalf("Write redirect = %v", err)
					}
					if calls != 2 || !errors.Is(client.CheckRedirect(nil, nil), originalPolicy) {
						test.Fatalf("redirect followed or caller policy modified: calls=%d", calls)
					}
				})
			}
		}
	}
}

func TestRemoteStatusErrorsDoNotRetryOrExposeBody(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{status: 404, want: ErrNotFound}, {status: 401, want: ErrUnauthorized},
		{status: 403, want: ErrUnauthorized}, {status: 409, want: ErrConflict},
		{status: 412, want: ErrConflict}, {status: 422, want: ErrResponse},
		{status: 429, want: ErrRateLimited}, {status: 408, want: ErrUnavailable},
		{status: 503, want: ErrUnavailable}, {status: 202, want: ErrResponse},
		{status: 206, want: ErrResponse},
	}
	for _, provider := range []string{"webdav", "github"} {
		for _, testCase := range cases {
			t.Run(fmt.Sprintf("%s/%d", provider, testCase.status), func(test *testing.T) {
				calls := 0
				body := &observedBody{Reader: strings.NewReader("test-credential private-object")}
				client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: testCase.status, Body: body}, nil
				})}
				store := newTestStore(test, provider, client)
				object, err := store.Write(test.Context(), []byte("opaque"), WriteOptions{RequireAbsent: true})
				if !errors.Is(err, testCase.want) || strings.Contains(err.Error(), "test-credential") {
					test.Fatalf("Write() = %v, want %v", err, testCase.want)
				}
				if object.Version != "" || object.Data != nil || calls != 1 || !body.closed {
					test.Fatalf("partial result/retry/leak: %+v calls=%d closed=%v", object, calls, body.closed)
				}
			})
		}
	}
}

func TestGitHubForbiddenRateLimitIsNotAuthorizationFailure(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		response := testResponse(http.StatusForbidden, "rate limited")
		response.Header.Set("X-RateLimit-Remaining", "0")
		return response, nil
	})}
	store, err := NewGitHubFile("https://api.github.com", "owner", "repo", "sync.json", "test-token-do-not-log", client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Read(t.Context())
	if !errors.Is(err, ErrRateLimited) || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("rate-limited GitHub response = %v", err)
	}
}

func TestGitHubStatusErrorRetainsSafeDiagnostics(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		response := testResponse(http.StatusForbidden, "private response body")
		response.Header.Set("X-GitHub-Request-Id", "AB12:CD34-56")
		return response, nil
	})}
	store, err := NewGitHubFile("https://api.github.com", "owner", "repo", "sync.json", "test-token-do-not-log", client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Read(t.Context())
	var statusError *HTTPStatusError
	if !errors.Is(err, ErrUnauthorized) || !errors.As(err, &statusError) ||
		statusError.StatusCode != http.StatusForbidden || statusError.RequestID != "AB12:CD34-56" {
		t.Fatalf("GitHub response diagnostic = %#v, %v", statusError, err)
	}
	if strings.Contains(err.Error(), "private response body") || strings.Contains(err.Error(), "test-token-do-not-log") {
		t.Fatalf("remote response leaked into error: %v", err)
	}
}

func TestRemoteCancellationAndTimeoutAreSanitized(t *testing.T) {
	for _, provider := range []string{"webdav", "github"} {
		for _, stage := range []string{"transport", "body"} {
			for _, mode := range []string{"cancel", "timeout"} {
				t.Run(provider+"/"+stage+"/"+mode, func(test *testing.T) {
					synctest.Test(test, func(test *testing.T) {
						ctx, cancel := context.WithCancel(test.Context())
						defer cancel()
						var body *observedBody
						client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
							failure := func() error {
								if mode == "cancel" {
									cancel()
								}
								<-request.Context().Done()
								return &url.Error{Op: "Get", URL: "https://test-credential@host/private-object", Err: request.Context().Err()}
							}
							if stage == "transport" {
								return nil, failure()
							}
							body = &observedBody{Reader: readerFunc(func([]byte) (int, error) { return 0, failure() })}
							return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
						})}
						store := newTestStore(test, provider, client)
						_, err := store.Read(ctx)
						want := context.Canceled
						if mode == "timeout" {
							want = context.DeadlineExceeded
							if !errors.Is(err, ErrUnavailable) {
								test.Errorf("timeout not classified as unavailable: %v", err)
							}
						}
						if !errors.Is(err, want) || strings.Contains(err.Error(), "test-credential") || strings.Contains(err.Error(), "private-object") {
							test.Fatalf("Read() = %v, want sanitized %v", err, want)
						}
						if body != nil && !body.closed {
							test.Fatal("response body not closed")
						}
					})
				})
			}
		}
	}
}

func TestExecuteBoundsAndClosesResponses(t *testing.T) {
	cases := []struct {
		name   string
		length int64
		reader io.Reader
		want   error
	}{
		{name: "at limit", length: 8, reader: strings.NewReader("12345678")},
		{name: "declared over limit", length: 9, reader: strings.NewReader(""), want: ErrTooLarge},
		{name: "stream over limit", length: -1, reader: strings.NewReader("123456789"), want: ErrTooLarge},
		{name: "body failure", reader: readerFunc(func([]byte) (int, error) {
			return 0, errors.New("private-object test-credential")
		}), want: ErrUnavailable},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(test *testing.T) {
			body := &observedBody{Reader: testCase.reader}
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: testCase.length}, nil
			})}
			request, err := http.NewRequestWithContext(test.Context(), http.MethodGet, "https://remote.test/object", nil)
			if err != nil {
				test.Fatal(err)
			}
			data, _, err := execute(client, request, 8, http.StatusOK)
			if !errors.Is(err, testCase.want) || !body.closed {
				test.Fatalf("execute = %v, closed=%v", err, body.closed)
			}
			if err != nil && (data != nil || strings.Contains(err.Error(), "test-credential")) {
				test.Fatalf("error exposed data: %q %v", data, err)
			}
		})
	}
}

func TestRemoteZeroValuesAndNilContext(t *testing.T) {
	stores := map[string]testStore{
		"nil webdav": (*WebDAV)(nil), "zero webdav": &WebDAV{},
		"nil github": (*GitHubFile)(nil), "zero github": &GitHubFile{},
	}
	for name, store := range stores {
		t.Run(name, func(test *testing.T) {
			if _, err := store.Read(test.Context()); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("Read() = %v", err)
			}
			if _, err := store.Write(test.Context(), nil, WriteOptions{RequireAbsent: true}); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("Write() = %v", err)
			}
		})
	}
	for _, provider := range []string{"webdav", "github"} {
		t.Run(provider+" nil context", func(test *testing.T) {
			store := newTestStore(test, provider, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				test.Fatal("nil context reached transport")
				return nil, nil
			})})
			if _, err := store.Read(nil); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("Read(nil) = %v", err)
			}
			if _, err := store.Write(nil, nil, WriteOptions{RequireAbsent: true}); !errors.Is(err, ErrInvalidRequest) {
				test.Fatalf("Write(nil) = %v", err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

type observedBody struct {
	io.Reader
	closed bool
}

func (body *observedBody) Close() error {
	body.closed = true
	return nil
}

type readerFunc func([]byte) (int, error)

func (function readerFunc) Read(data []byte) (int, error) {
	return function(data)
}
