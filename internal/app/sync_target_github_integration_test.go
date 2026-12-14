//go:build integration

package app

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/githubaccount"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncprofile"
)

const integrationGitHubToken = "gho_nspark-integration-test-token"

// githubIntegrationTransport 把固定 GitHub API 主机映射到本地 TLS 测试服务。
type githubIntegrationTransport struct {
	serverURL *url.URL
	transport http.RoundTripper
}

func (transport githubIntegrationTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	rewritten := request.Clone(request.Context())
	target := *transport.serverURL
	target.Path = request.URL.Path
	target.RawPath = ""
	target.RawQuery = request.URL.RawQuery
	rewritten.URL = &target
	rewritten.Host = target.Host
	return transport.transport.RoundTrip(rewritten)
}

func TestGitHubDeviceFlowConfiguresTargetAndStoresToken(test *testing.T) {
	var deviceRequests, tokenRequests, userRequests, repositoryRequests, createRequests atomic.Int32
	createdPayload := make(chan struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Private     bool   `json:"private"`
		AutoInit    bool   `json:"auto_init"`
	}, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/login/device/code":
			deviceRequests.Add(1)
			if request.Method != http.MethodPost || request.ParseForm() != nil ||
				request.Form.Get("client_id") != "integration-client" || request.Form.Get("scope") != "repo read:user" {
				test.Errorf("unexpected device authorization request: %s %v", request.Method, request.Form)
				http.Error(writer, "invalid device request", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(writer,
				`{"device_code":"integration-device-code","user_code":"ABCD-EFGH",`+
					`"verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`)
		case "/login/oauth/access_token":
			tokenRequests.Add(1)
			if request.Method != http.MethodPost || request.ParseForm() != nil ||
				request.Form.Get("client_id") != "integration-client" ||
				request.Form.Get("device_code") != "integration-device-code" {
				test.Errorf("unexpected access token request: %s %v", request.Method, request.Form)
				http.Error(writer, "invalid token request", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(writer,
				`{"access_token":"`+integrationGitHubToken+`","token_type":"bearer","scope":"repo,read:user"}`)
		case "/user":
			userRequests.Add(1)
			if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer "+integrationGitHubToken {
				test.Errorf("unexpected current-user request: %s, authorization present=%t", request.Method, request.Header.Get("Authorization") != "")
				http.Error(writer, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(writer, `{"login":"alice","id":1}`)
		case "/user/repos":
			if request.Header.Get("Authorization") != "Bearer "+integrationGitHubToken {
				test.Errorf("repository request did not carry the test token")
				http.Error(writer, "unauthorized", http.StatusUnauthorized)
				return
			}
			switch request.Method {
			case http.MethodGet:
				repositoryRequests.Add(1)
				if request.URL.Query().Get("visibility") != "private" || request.URL.Query().Get("affiliation") != "owner" {
					test.Errorf("repository query = %v", request.URL.Query())
					http.Error(writer, "invalid repository query", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(writer,
					`[{"id":42,"name":"existing","full_name":"alice/existing","private":true,`+
						`"default_branch":"main","owner":{"login":"alice"},"permissions":{"push":true}}]`)
			case http.MethodPost:
				createRequests.Add(1)
				var payload struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Private     bool   `json:"private"`
					AutoInit    bool   `json:"auto_init"`
				}
				if err := json.UnmarshalRead(request.Body, &payload); err != nil {
					test.Errorf("decode repository creation request: %v", err)
					http.Error(writer, "invalid repository request", http.StatusBadRequest)
					return
				}
				createdPayload <- payload
				writer.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(writer,
					`{"id":43,"name":"nspark-sync","full_name":"alice/nspark-sync","private":true,`+
						`"default_branch":"main","owner":{"login":"alice"},"permissions":{"push":true}}`)
			default:
				http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
			}
		default:
			http.NotFound(writer, request)
		}
	}))
	test.Cleanup(server.Close)

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		test.Fatal(err)
	}
	client, err := githubaccount.New(githubaccount.Config{
		ClientID: "integration-client",
		HTTPClient: &http.Client{Transport: githubIntegrationTransport{
			serverURL: serverURL, transport: server.Client().Transport,
		}},
	})
	if err != nil {
		test.Fatal(err)
	}
	vault := &syncTestVault{}
	vaultWrites := func() int {
		vault.mu.Lock()
		defer vault.mu.Unlock()
		return vault.writes
	}
	app, host := startSyncTargetHost(test, vault, nil)
	test.Cleanup(func() {
		app.Post(host.Close)
		app.Settle()
		vault.mu.Lock()
		defer vault.mu.Unlock()
		for key, value := range vault.values {
			clear(value)
			delete(vault.values, key)
		}
	})
	waitSyncTargetIdle(app, host)

	loginDone := make(chan error, 1)
	app.Post(func() {
		host.githubClient = client
		host.loginGitHub(test.Context(), func(err error) { loginDone <- err })
	})
	app.WaitUntil(5*time.Second, func() bool { return syncGitHubState(app, host).Prompt != nil })
	if state := syncGitHubState(app, host); state.Prompt.UserCode != "ABCD-EFGH" ||
		state.Prompt.VerificationURL != "https://github.com/login/device" {
		test.Fatalf("device prompt = %+v", state.Prompt)
	}
	if vaultWrites() != 0 {
		test.Fatal("device flow persisted a token before authorization finished")
	}
	app.WaitUntil(10*time.Second, func() bool { return len(loginDone) != 0 })
	if err := <-loginDone; err != nil {
		test.Fatalf("GitHub login: %v", err)
	}
	account := syncGitHubState(app, host)
	if !account.Authenticated || account.Login != "alice" || len(account.Repositories) != 1 ||
		account.Repositories[0].FullName != "alice/existing" {
		test.Fatalf("authenticated account state = %+v", account)
	}
	if vaultWrites() != 0 {
		test.Fatal("login persisted a token before the user selected a sync target")
	}

	existingTarget := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "existing", Path: "nspark-sync.json",
	}
	existingConfigured := make(chan error, 1)
	app.Post(func() {
		host.configureGitHub(test.Context(), existingTarget, func(err error) { existingConfigured <- err })
	})
	app.WaitUntil(5*time.Second, func() bool { return len(existingConfigured) != 0 })
	if err := <-existingConfigured; err != nil {
		test.Fatalf("configure existing GitHub repository: %v", err)
	}
	if state := syncHostState(app, host); !state.Configured || !state.CredentialReady || state.Target != existingTarget {
		test.Fatalf("existing repository target state = %+v", state)
	}
	if account := syncGitHubState(app, host); account.Authenticated {
		test.Fatal("selecting an existing repository did not end the temporary login session")
	}

	loginDone = make(chan error, 1)
	app.Post(func() {
		host.loginGitHub(test.Context(), func(err error) { loginDone <- err })
	})
	app.WaitUntil(5*time.Second, func() bool { return syncGitHubState(app, host).Prompt != nil })
	app.WaitUntil(10*time.Second, func() bool { return len(loginDone) != 0 })
	if err := <-loginDone; err != nil {
		test.Fatalf("re-login for repository creation: %v", err)
	}
	writesBeforeCreation := vaultWrites()
	if writesBeforeCreation != 1 {
		test.Fatalf("re-login changed the credential store: writes = %d", writesBeforeCreation)
	}

	created := make(chan error, 1)
	app.Post(func() {
		host.createGitHubRepository(test.Context(), "nspark-sync", "Encrypted NSpark sync data", func(repository settingsview.GitHubRepository, err error) {
			if err == nil && repository.FullName != "alice/nspark-sync" {
				err = errors.New("created repository was not returned")
			}
			created <- err
		})
	})
	app.WaitUntil(5*time.Second, func() bool { return len(created) != 0 })
	if err := <-created; err != nil {
		test.Fatalf("create GitHub repository: %v", err)
	}
	payload := <-createdPayload
	if payload.Name != "nspark-sync" || payload.Description != "Encrypted NSpark sync data" || !payload.Private || !payload.AutoInit {
		test.Fatalf("repository creation payload = %+v", payload)
	}
	if vaultWrites() != writesBeforeCreation {
		test.Fatal("repository creation persisted the token before a sync target was configured")
	}

	createdTarget := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "nspark-sync", Path: "nspark-sync.json",
	}
	configured := make(chan error, 1)
	app.Post(func() { host.switchGitHub(test.Context(), createdTarget, func(err error) { configured <- err }) })
	app.WaitUntil(5*time.Second, func() bool { return len(configured) != 0 })
	if err := <-configured; err != nil {
		test.Fatalf("switch to created GitHub repository: %v", err)
	}
	state := syncHostState(app, host)
	if !state.Configured || !state.CredentialReady || state.Target != createdTarget || len(host.githubToken) != 0 {
		test.Fatalf("configured target state = %+v", state)
	}
	account = syncGitHubState(app, host)
	if account.Authenticated || !account.Available || account.Login != "" || len(account.Repositories) != 0 {
		test.Fatalf("completed login state was not cleared: %+v", account)
	}
	vault.mu.Lock()
	stored := bytes.Clone(vault.values[host.profile.ID()])
	writes := vault.writes
	vault.mu.Unlock()
	defer clear(stored)
	if writes != 2 || !bytes.Equal(stored, []byte(integrationGitHubToken)) {
		test.Fatal("GitHub token was not persisted under the configured target identity")
	}
	if deviceRequests.Load() != 2 || tokenRequests.Load() != 2 || userRequests.Load() != 4 ||
		repositoryRequests.Load() != 2 || createRequests.Load() != 1 {
		test.Fatalf("unexpected GitHub API request counts: device=%d token=%d user=%d list=%d create=%d",
			deviceRequests.Load(), tokenRequests.Load(), userRequests.Load(), repositoryRequests.Load(), createRequests.Load())
	}
}
