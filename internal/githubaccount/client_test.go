package githubaccount

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testAccessToken = "gho_private-test-token"

func TestAuthorizeDeviceFlowPromptAndCancellation(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/login/device/code" || request.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
		if err := request.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		if request.Form.Get("client_id") != "test-client" || request.Form.Get("scope") != "repo read:user" {
			t.Errorf("device request form = %v", request.Form)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer,
			`{"device_code":"device-secret","user_code":"ABCD-EFGH",`+
				`"verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	ctx, cancel := context.WithCancel(t.Context())
	var prompt DevicePrompt
	token, err := client.Authorize(ctx, func(value DevicePrompt) {
		prompt = value
		cancel()
	})
	if !errors.Is(err, context.Canceled) || len(token.Value) != 0 {
		t.Fatalf("Authorize() = %q, %v", token.Value, err)
	}
	if prompt.UserCode != "ABCD-EFGH" || prompt.VerificationURL != "https://github.com/login/device" {
		t.Fatalf("device prompt = %+v", prompt)
	}
}

func TestAwaitAuthorizationPendingThenSuccess(t *testing.T) {
	var pollCount atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/login/oauth/access_token" || request.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
		if err := request.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		if request.Form.Get("client_id") != "test-client" || request.Form.Get("device_code") != "device-secret" ||
			request.Form.Get("grant_type") != deviceGrantType {
			t.Errorf("token request form = %v", request.Form)
		}
		writer.Header().Set("Content-Type", "application/json")
		if pollCount.Add(1) == 1 {
			_, _ = io.WriteString(writer, `{"error":"authorization_pending"}`)
			return
		}
		_, _ = fmt.Fprintf(writer, `{"access_token":%q,"token_type":"bearer","scope":"repo,read:user"}`, testAccessToken)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	session := deviceSession{
		code: []byte("device-secret"), expiresAt: time.Now().Add(time.Minute), interval: time.Nanosecond,
	}
	token, err := client.awaitAuthorization(t.Context(), &session)
	if err != nil || string(token.Value) != testAccessToken {
		t.Fatalf("awaitAuthorization() = %q, %v", token.Value, err)
	}
	token.Clear()
	if token.Value != nil {
		t.Fatal("cleared token still exposes bytes")
	}
	if pollCount.Load() != 2 || len(session.code) != 0 {
		t.Fatalf("poll count=%d, session code length=%d", pollCount.Load(), len(session.code))
	}
}

func TestAwaitAuthorizationErrorsAreClassified(t *testing.T) {
	for _, testCase := range []struct {
		name string
		body string
		want error
	}{
		{name: "denied", body: `{"error":"access_denied"}`, want: ErrAccessDenied},
		{name: "expired", body: `{"error":"expired_token"}`, want: ErrDeviceExpired},
		{name: "disabled", body: `{"error":"device_flow_disabled"}`, want: ErrDeviceFlowDisabled},
		{
			name: "missing scope", body: `{"access_token":"secret-token",` +
				`"token_type":"bearer","scope":"read:user"}`, want: ErrMissingScope,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, testCase.body)
			}))
			t.Cleanup(server.Close)
			client := newTestClient(t, server, "test-client")
			session := deviceSession{
				code: []byte("device-secret"), expiresAt: time.Now().Add(time.Minute), interval: time.Nanosecond,
			}
			if _, err := client.awaitAuthorization(t.Context(), &session); !errors.Is(err, testCase.want) {
				t.Fatalf("awaitAuthorization() error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestListPrivateRepositoriesPagesAndFilters(t *testing.T) {
	var repositoryRequests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+testAccessToken {
			t.Errorf("authorization header = %q", request.Header.Get("Authorization"))
		}
		switch request.URL.Path {
		case "/user":
			_, _ = io.WriteString(writer, `{"login":"alice","id":1}`)
		case "/user/repos":
			if request.URL.Query().Get("visibility") != "private" || request.URL.Query().Get("affiliation") != "owner" ||
				request.URL.Query().Get("per_page") != "100" {
				t.Errorf("repository query = %v", request.URL.Query())
			}
			page, _ := strconv.Atoi(request.URL.Query().Get("page"))
			repositoryRequests.Add(1)
			if page == 2 {
				_, _ = io.WriteString(writer, `[]`)
				return
			}
			items := make([]repositoryResponse, repositoriesPerPage)
			for index := range items {
				items[index] = repositoryResponse{
					ID: int64(index + 1), Name: fmt.Sprintf("repo-%d", index), FullName: fmt.Sprintf("alice/repo-%d", index),
					IsPrivate: true, Owner: struct {
						Login string `json:"login"`
					}{Login: "alice"},
				}
				items[index].Permissions.CanPush = true
			}
			items[0].IsPrivate = false
			items[1].Owner.Login = "organization"
			items[2].Permissions.CanPush = false
			body, err := json.Marshal(items)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = writer.Write(body)
		default:
			t.Errorf("unexpected path: %s", request.URL.Path)
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	repositories, err := client.ListPrivateRepositories(t.Context(), []byte(testAccessToken))
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != repositoriesPerPage-3 || repositoryRequests.Load() != 2 {
		t.Fatalf("repositories=%d, requests=%d", len(repositories), repositoryRequests.Load())
	}
	if repositories[0].FullName != "alice/repo-3" || repositories[0].Owner != "alice" || !repositories[0].IsPrivate {
		t.Fatalf("first repository = %+v", repositories[0])
	}
}

func TestCreatePrivateRepositoryIsNotRetried(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/user/repos" {
			t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
		}
		requests.Add(1)
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var payload createRepositoryRequest
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
		}
		matchesName := payload.Name == "nspark-sync"
		matchesDescription := payload.Description == "Encrypted NSpark sync data"
		if !matchesName || !matchesDescription || !payload.IsPrivate || !payload.Initialize {
			t.Errorf("create repository payload = %+v", payload)
		}
		writer.Header().Set("X-GitHub-Request-Id", "AB12-CD34")
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(writer, testAccessToken)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	repository, err := client.CreatePrivateRepository(t.Context(), []byte(testAccessToken), RepositoryInput{
		Name: "nspark-sync", Description: "Encrypted NSpark sync data",
	})
	if repository.ID != 0 || !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrCreationUncertain) ||
		strings.Contains(err.Error(), testAccessToken) || !strings.Contains(err.Error(), "HTTP 503") ||
		!strings.Contains(err.Error(), "AB12-CD34") || requests.Load() != 1 {
		t.Fatalf("CreatePrivateRepository() = %+v, %v; requests=%d", repository, err, requests.Load())
	}
}

func TestSafeRequestID(t *testing.T) {
	for _, testCase := range []struct {
		value string
		want  string
	}{
		{value: "AB12-CD34", want: "AB12-CD34"},
		{value: "id\ninjected"},
		{value: strings.Repeat("a", 129)},
	} {
		if actual := safeRequestID(testCase.value); actual != testCase.want {
			t.Errorf("safeRequestID(%q) = %q, want %q", testCase.value, actual, testCase.want)
		}
	}
}

func TestCreatePrivateRepositoryRejectedRequestIsDefinitive(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(status)
			}))
			t.Cleanup(server.Close)
			client := newTestClient(t, server, "test-client")
			_, err := client.CreatePrivateRepository(t.Context(), []byte(testAccessToken), RepositoryInput{Name: "nspark-sync"})
			if !errors.Is(err, ErrRequestRejected) || errors.Is(err, ErrCreationUncertain) {
				t.Fatalf("CreatePrivateRepository() error = %v; definitive rejection expected", err)
			}
		})
	}
}

func TestCreatePrivateRepositoryMalformedSuccessIsUncertain(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, `{}`)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	_, err := client.CreatePrivateRepository(t.Context(), []byte(testAccessToken), RepositoryInput{Name: "nspark-sync"})
	if !errors.Is(err, ErrCreationUncertain) || !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("CreatePrivateRepository() error = %v", err)
	}
}

func TestCreatePrivateRepositoryRequest(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+testAccessToken {
			t.Errorf("authorization header = %q", request.Header.Get("Authorization"))
		}
		var payload createRepositoryRequest
		body, err := io.ReadAll(io.LimitReader(request.Body, 4096))
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
		}
		if payload.Name != "nspark-sync" || !payload.IsPrivate || !payload.Initialize {
			t.Errorf("create repository payload = %+v", payload)
		}
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer,
			`{"id":42,"name":"nspark-sync","full_name":"alice/nspark-sync",`+
				`"private":true,"default_branch":"main","owner":{"login":"alice"},"permissions":{"push":true}}`)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	repository, err := client.CreatePrivateRepository(
		t.Context(), []byte(testAccessToken), RepositoryInput{Name: "nspark-sync"},
	)
	if err != nil || repository.ID != 42 || repository.FullName != "alice/nspark-sync" || !repository.IsPrivate {
		t.Fatalf("CreatePrivateRepository() = %+v, %v", repository, err)
	}
}

func TestCreatePrivateRepositoryAcceptsMissingOptionalPermissions(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer,
			`{"id":42,"name":"nspark-sync","full_name":"alice/nspark-sync",`+
				`"private":true,"default_branch":"main","owner":{"login":"alice"}}`)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	repository, err := client.CreatePrivateRepository(
		t.Context(), []byte(testAccessToken), RepositoryInput{Name: "nspark-sync"},
	)
	if err != nil || repository.ID != 42 || repository.FullName != "alice/nspark-sync" || !repository.IsPrivate {
		t.Fatalf("CreatePrivateRepository() = %+v, %v", repository, err)
	}
}

func TestNewAcceptsDefaultClientID(t *testing.T) {
	client, err := New(Config{ClientID: DefaultClientID})
	if err != nil || client == nil {
		t.Fatalf("New(DefaultClientID) = %v, %v", client, err)
	}
}

func TestErrorsDoNotExposeTokenOrResponseBody(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(writer, "authorization rejected: "+testAccessToken)
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "test-client")
	_, err := client.CurrentUser(t.Context(), []byte(testAccessToken))
	containsToken := strings.Contains(err.Error(), testAccessToken)
	containsBody := strings.Contains(err.Error(), "authorization rejected")
	if !errors.Is(err, ErrForbidden) || containsToken || containsBody {
		t.Fatalf("CurrentUser() error = %v", err)
	}
}

func TestNewRejectsUnsafeBasesAndClientID(t *testing.T) {
	for _, clientID := range []string{"", " client ", "client\nvalue", strings.Repeat("x", 257)} {
		if _, err := New(Config{ClientID: clientID}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("New(clientID=%q) error = %v", clientID, err)
		}
	}
	for _, endpoint := range []string{
		"http://github.com", "https://user:pass@api.github.com", "https://api.github.com?token=secret",
	} {
		if _, err := parseBaseURL(endpoint); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("parseBaseURL(%q) error = %v", endpoint, err)
		}
	}
}

func TestSlowedPollInterval(t *testing.T) {
	for _, testCase := range []struct {
		current time.Duration
		server  int
		want    time.Duration
	}{
		{current: 5 * time.Second, want: 10 * time.Second},
		{current: 5 * time.Second, server: 8, want: 10 * time.Second},
		{current: 10 * time.Second, server: 30, want: 30 * time.Second},
	} {
		if got := slowedPollInterval(testCase.current, testCase.server); got != testCase.want {
			t.Errorf("slowedPollInterval(%s, %d) = %s, want %s", testCase.current, testCase.server, got, testCase.want)
		}
	}
}

func TestRepositoryInputValidation(t *testing.T) {
	for _, name := range []string{
		"", " name", "name ", "owner/name", "name\r\n", string([]byte{0xff}), strings.Repeat("x", 101),
	} {
		if validRepositoryInput(RepositoryInput{Name: name, Description: "description"}) {
			t.Errorf("validRepositoryInput(%q) = true", name)
		}
	}
}

func TestVerificationURLMustBeGitHubDevicePage(t *testing.T) {
	for _, value := range []string{
		"http://github.com/login/device", "https://evil.example/login/device", "https://github.com:8443/login/device",
		"https://github.com/login/device?next=https://evil.example", "https://github.com/login/device#fragment",
	} {
		if validVerificationURL(value) {
			t.Errorf("validVerificationURL(%q) = true", value)
		}
	}
	if !validVerificationURL("https://github.com/login/device") {
		t.Fatal("official device verification URL was rejected")
	}
}

func TestRedirectDoesNotForwardToken(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		reached.Store(true)
		if request.Header.Get("Authorization") != "" {
			t.Errorf("redirect forwarded authorization header")
		}
		_, _ = io.WriteString(writer, `{"login":"alice","id":1}`)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Location", target.URL+"/user")
		writer.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	client := newTestClient(t, redirect, "test-client")
	_, err := client.CurrentUser(t.Context(), []byte(testAccessToken))
	if !errors.Is(err, ErrInvalidResponse) || reached.Load() {
		t.Fatalf("CurrentUser() error=%v, target reached=%v", err, reached.Load())
	}
}

func newTestClient(t *testing.T, server *httptest.Server, clientID string) *Client {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = ""
	client, err := newClient(clientID, parsed.String(), parsed.String(), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}
