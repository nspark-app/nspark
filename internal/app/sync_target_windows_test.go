package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/githubaccount"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncprofile"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

type syncTestGitHubClient struct {
	token            []byte
	deviceCode       chan struct{}
	authorizeRelease <-chan struct{}
	createStarted    chan struct{}
	createRelease    chan struct{}
	createdName      string
}

func (client *syncTestGitHubClient) Authorize(ctx context.Context, onDevice func(githubaccount.DevicePrompt)) (githubaccount.AccessToken, error) {
	onDevice(githubaccount.DevicePrompt{UserCode: "ABCD-EFGH", VerificationURL: "https://github.com/login/device"})
	if client.deviceCode != nil {
		select {
		case client.deviceCode <- struct{}{}:
		default:
		}
	}
	if client.authorizeRelease != nil {
		select {
		case <-client.authorizeRelease:
		case <-ctx.Done():
			return githubaccount.AccessToken{}, ctx.Err()
		}
	}
	select {
	case <-ctx.Done():
		return githubaccount.AccessToken{}, ctx.Err()
	default:
		return githubaccount.AccessToken{Value: bytes.Clone(client.token)}, nil
	}
}

func (client *syncTestGitHubClient) CurrentUser(_ context.Context, token []byte) (githubaccount.User, error) {
	if !bytes.Equal(token, client.token) {
		return githubaccount.User{}, githubaccount.ErrUnauthorized
	}
	return githubaccount.User{Login: "alice"}, nil
}

func (client *syncTestGitHubClient) ListPrivateRepositories(_ context.Context, token []byte) ([]githubaccount.Repository, error) {
	if !bytes.Equal(token, client.token) {
		return nil, githubaccount.ErrUnauthorized
	}
	return []githubaccount.Repository{{ID: 42, Owner: "alice", Name: "sync", FullName: "alice/sync", IsPrivate: true}}, nil
}

func (client *syncTestGitHubClient) CreatePrivateRepository(
	ctx context.Context,
	token []byte,
	input githubaccount.RepositoryInput,
) (githubaccount.Repository, error) {
	if !bytes.Equal(token, client.token) {
		return githubaccount.Repository{}, githubaccount.ErrUnauthorized
	}
	if client.createStarted != nil {
		close(client.createStarted)
	}
	if client.createRelease != nil {
		select {
		case <-ctx.Done():
			return githubaccount.Repository{}, ctx.Err()
		case <-client.createRelease:
		}
	}
	client.createdName = input.Name
	return githubaccount.Repository{
		ID: 43, Owner: "alice", Name: input.Name, FullName: "alice/" + input.Name, IsPrivate: true,
	}, nil
}

// 所有目标 UI/宿主测试注入隔离的凭据存储，不写入当前用户的 Windows 凭据管理器。
type syncTestVault struct {
	mu                sync.Mutex
	values            map[string][]byte
	writes            int
	reads             int
	writeErr          error
	writeBeforeError  bool
	getErr            error
	onSet             func()
	onGet             func()
	deletes           int
	deleteErr         error
	deleteBeforeError bool
	keepAfterDelete   bool
	onDelete          func()
}

func (vault *syncTestVault) Get(id string) ([]byte, error) {
	vault.mu.Lock()
	vault.reads++
	callback := vault.onGet
	vault.mu.Unlock()
	if callback != nil {
		callback()
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.getErr != nil {
		return nil, vault.getErr
	}
	value, exists := vault.values[id]
	if !exists {
		return nil, synccredential.ErrNotFound
	}
	return bytes.Clone(value), nil
}

func (vault *syncTestVault) Set(id string, secret []byte) error {
	vault.mu.Lock()
	vault.writes++
	callback := vault.onSet
	vault.mu.Unlock()
	if callback != nil {
		callback()
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writeErr != nil && !vault.writeBeforeError {
		return vault.writeErr
	}
	if vault.values == nil {
		vault.values = make(map[string][]byte)
	}
	vault.values[id] = bytes.Clone(secret)
	return vault.writeErr
}

func (vault *syncTestVault) Delete(id string) error {
	vault.mu.Lock()
	vault.deletes++
	callback := vault.onDelete
	vault.mu.Unlock()
	if callback != nil {
		callback()
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.deleteErr != nil && !vault.deleteBeforeError || vault.keepAfterDelete {
		return vault.deleteErr
	}
	clear(vault.values[id])
	delete(vault.values, id)
	return vault.deleteErr
}

func syncHostState(app *nsgotest.App, host *syncTargetHost) settingsview.SyncTargetState {
	var state settingsview.SyncTargetState
	app.Post(func() { state = host.state.GetUntracked() })
	app.Settle()
	return state
}

func startSyncTargetHost(test *testing.T, vault *syncTestVault, setup func(*core.Scope)) (*nsgotest.App, *syncTargetHost) {
	test.Helper()
	var host *syncTargetHost
	app := nsgotest.StartApp(test, func(owner *core.Scope) {
		if setup != nil {
			setup(owner)
		}
		host = newSyncTargetHost(owner, vault)
	}, testDesktopEnvironment())
	return app, host
}

func waitSyncTargetIdle(app *nsgotest.App, host *syncTargetHost) {
	app.WaitUntil(5*time.Second, func() bool { return !syncHostState(app, host).Busy })
}

func waitCustomDataIdle(app *nsgotest.App, host *syncTargetHost) settingsview.CustomDataState {
	var state settingsview.CustomDataState
	app.WaitUntil(5*time.Second, func() bool {
		app.Post(func() { state = host.customDataSnapshot() })
		app.Settle()
		return !state.Busy
	})
	return state
}

func fixtureSyncTarget() syncprofile.Target {
	return syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/nspark.enc", Username: "test-user"}
}

func saveSyncTarget(app *nsgotest.App, host *syncTargetHost, ctx context.Context, target syncprofile.Target, secret []byte) error {
	result := make(chan error, 1)
	app.Post(func() {
		host.configure(ctx, target, secret, func(err error) { result <- err })
		clear(secret)
	})
	var savedErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case savedErr = <-result:
			return true
		default:
			return false
		}
	})
	return savedErr
}

func deleteSyncCredential(app *nsgotest.App, host *syncTargetHost, ctx context.Context) error {
	result := make(chan error, 1)
	app.Post(func() { host.removeCredential(ctx, func(err error) { result <- err }) })
	var removedErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case removedErr = <-result:
			return true
		default:
			return false
		}
	})
	return removedErr
}

func TestSyncTargetCredentialChangesInvalidateRecoveryInspection(test *testing.T) {
	app, host := startSyncTargetHost(test, &syncTestVault{}, nil)
	waitSyncTargetIdle(app, host)
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-access")); err != nil {
		test.Fatal(err)
	}
	for _, action := range []string{"replace", "delete"} {
		app.Post(func() {
			state := host.state.GetUntracked()
			state.RecoveryRequired, state.RecoveryObserved = true, settingsview.SyncRecoveryRemoteCandidate
			host.recoveryRevision = rand.Text()
			host.state.Set(state)
		})
		var err error
		if action == "replace" {
			err = saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("different-test-access"))
		} else {
			err = deleteSyncCredential(app, host, test.Context())
		}
		state := syncHostState(app, host)
		if err != nil || !state.RecoveryRequired || state.RecoveryObserved != settingsview.SyncRecoveryUninspected || host.recoveryRevision != "" {
			test.Fatalf("%s 后仍可使用旧核对结果或丢失恢复入口: %v", action, err)
		}
	}
}

func TestSyncTargetRecoveryInspectionRechecksPendingState(test *testing.T) {
	for _, damaged := range []bool{false, true} {
		name := "empty"
		if damaged {
			name = "damaged"
		}
		test.Run(name, func(test *testing.T) {
			app, host := startSyncTargetHost(test, &syncTestVault{}, nil)
			waitSyncTargetIdle(app, host)
			if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-access")); err != nil {
				test.Fatal(err)
			}
			result := make(chan error, 1)
			app.Post(func() { host.setSyncEnabled(test.Context(), true, func(err error) { result <- err }) })
			app.WaitUntil(5*time.Second, func() bool { return len(result) != 0 })
			if err := <-result; err != nil {
				test.Fatal(err)
			}
			if damaged {
				path := filepath.Join(host.dataDir, "sync", "state.json")
				if err := os.WriteFile(path, []byte("invalid"), 0o600); err != nil {
					test.Fatal(err)
				}
			}
			app.Post(func() {
				// 上次提交后日志暂时不可读，宿主只能先保留恢复入口。
				state := host.state.GetUntracked()
				state.RecoveryRequired = true
				host.state.Set(state)
				host.inspectRecovery(test.Context(), []byte("test-passphrase"), nil, func(_ settingsview.SyncRecoveryObservation, err error) {
					result <- err
				})
			})
			app.WaitUntil(5*time.Second, func() bool { return len(result) != 0 })
			err := <-result
			state := syncHostState(app, host)
			if state.Busy || state.RecoveryRequired != damaged || state.CanDiscardRecovery || state.RecoveryObserved != settingsview.SyncRecoveryUninspected {
				test.Fatalf("复查后恢复状态错误，需恢复 %v，错误 %v", state.RecoveryRequired, err)
			}
			if damaged {
				if !errors.Is(err, syncjournal.ErrInvalidState) {
					test.Fatalf("损坏日志返回 %v", err)
				}
			} else if !errors.Is(err, syncflow.ErrNoRecovery) || !strings.Contains(state.Problem, "重新预览") {
				test.Fatalf("没有候选时未提示重新预览: %v, %q", err, state.Problem)
			}
		})
	}
}

func TestSyncTargetDeletePreservesProfileAndRecoveryEvidence(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("删除故障矩阵在无头模式验证")
	}
	for _, testCase := range []struct {
		name        string
		deleteErr   error
		deleteFirst bool
		keep        bool
		getErr      error
		wantReady   bool
		wantFailure bool
	}{
		{name: "confirmed absent"},
		{name: "failure before delete", deleteErr: errors.New("private backend details"), wantReady: true, wantFailure: true},
		{name: "failure after delete", deleteErr: errors.New("private backend details"), deleteFirst: true, wantFailure: true},
		{name: "silent nondeletion", keep: true, wantReady: true, wantFailure: true},
		{name: "readback failure", getErr: errors.New("private read details"), wantFailure: true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			vault := &syncTestVault{}
			app, host := startSyncTargetHost(test, vault, nil)
			waitSyncTargetIdle(app, host)
			if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-only-secret")); err != nil {
				test.Fatal(err)
			}
			profilePath := filepath.Join(host.dataDir, "sync", "profile.json")
			profileData, err := os.ReadFile(profilePath)
			if err != nil {
				test.Fatal(err)
			}
			journalPath := filepath.Join(host.dataDir, "sync", "state.json")
			evidence := []byte("opaque-test-recovery-evidence")
			if err := os.WriteFile(journalPath, evidence, 0o600); err != nil {
				test.Fatal(err)
			}
			vault.mu.Lock()
			vault.values["unrelated-test-entry"] = []byte("unrelated-test-secret")
			vault.deleteErr, vault.deleteBeforeError = testCase.deleteErr, testCase.deleteFirst
			vault.keepAfterDelete, vault.getErr = testCase.keep, testCase.getErr
			vault.mu.Unlock()
			err = deleteSyncCredential(app, host, test.Context())
			if testCase.wantFailure && !errors.Is(err, syncprofile.ErrCredential) || !testCase.wantFailure && err != nil {
				test.Fatalf("delete result = %v", err)
			}
			state := syncHostState(app, host)
			if !state.Configured || state.Unavailable || state.Target != fixtureSyncTarget() || state.CredentialReady != testCase.wantReady {
				test.Fatal("delete lost target or invented credential status")
			}
			if testCase.wantFailure && state.Problem == "" {
				test.Fatal("delete failure was not reported")
			}
			if current, err := os.ReadFile(profilePath); err != nil || !bytes.Equal(current, profileData) {
				test.Fatal("delete changed profile")
			}
			if current, err := os.ReadFile(journalPath); err != nil || !bytes.Equal(current, evidence) {
				test.Fatal("delete changed recovery evidence")
			}
			vault.mu.Lock()
			unrelated := string(vault.values["unrelated-test-entry"])
			vault.deleteErr, vault.getErr = nil, nil
			vault.keepAfterDelete = false
			vault.mu.Unlock()
			if unrelated != "unrelated-test-secret" {
				test.Fatal("delete touched unrelated credential")
			}
			if err := deleteSyncCredential(app, host, test.Context()); err != nil {
				test.Fatalf("retry or idempotent delete failed: %v", err)
			}
			if state := syncHostState(app, host); state.CredentialReady || state.Problem != "" {
				test.Fatal("retry did not clear credential and prior error")
			}
			if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("replacement-test-secret")); err != nil {
				test.Fatal(err)
			}
		})
	}
}

func TestGitHubLoginStoresTokenOnlyAfterTargetConfiguration(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	authorizeRelease := make(chan struct{})
	client := &syncTestGitHubClient{
		token: []byte("github-test-token"), deviceCode: make(chan struct{}, 1), authorizeRelease: authorizeRelease,
	}
	loginDone := make(chan error, 1)
	app.Post(func() {
		host.githubClient = client
		host.loginGitHub(test.Context(), func(err error) { loginDone <- err })
	})
	app.WaitUntil(5*time.Second, func() bool {
		return syncGitHubState(app, host).Prompt != nil
	})
	if state := syncGitHubState(app, host); state.Prompt.UserCode != "ABCD-EFGH" {
		test.Fatal("device code was not published to the settings state")
	}
	close(authorizeRelease)
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case <-loginDone:
			return true
		default:
			return false
		}
	})
	if state := syncGitHubState(app, host); !state.Authenticated || state.Login != "alice" || len(state.Repositories) != 1 {
		test.Fatalf("GitHub account state = %+v", state)
	}
	vault.mu.Lock()
	storedCredentials := len(vault.values)
	vault.mu.Unlock()
	if storedCredentials != 0 {
		test.Fatal("GitHub access token persisted before a sync target was selected")
	}
	created := make(chan error, 1)
	app.Post(func() {
		host.createGitHubRepository(test.Context(), "new-sync", "", func(repository settingsview.GitHubRepository, err error) {
			if err == nil && repository.FullName != "alice/new-sync" {
				err = errors.New("created repository was not returned")
			}
			created <- err
		})
	})
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case <-created:
			return true
		default:
			return false
		}
	})
	if client.createdName != "new-sync" {
		test.Fatalf("created repository name = %q", client.createdName)
	}
	target := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "sync", Path: "nspark-sync.json",
	}
	configured := make(chan error, 1)
	for _, invalid := range []syncprofile.Target{
		fixtureSyncTarget(),
		{Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice", Repository: "unlisted", Path: "sync.json"},
	} {
		app.Post(func() { host.configureGitHub(test.Context(), invalid, func(err error) { configured <- err }) })
		app.WaitUntil(5*time.Second, func() bool { return len(configured) > 0 })
		if err := <-configured; err == nil || syncHostState(app, host).Configured {
			test.Fatal("设备登录被用于非 GitHub 目标或未列出的仓库")
		}
	}
	app.Post(func() { host.configureGitHub(test.Context(), target, func(err error) { configured <- err }) })
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case err := <-configured:
			if err != nil {
				test.Errorf("configure GitHub target: %v", err)
			}
			return true
		default:
			return false
		}
	})
	state := syncHostState(app, host)
	if !state.Configured || !state.CredentialReady || state.Target != target || len(host.githubToken) != 0 {
		test.Fatal("GitHub target or Windows credential state was not confirmed")
	}
	if account := syncGitHubState(app, host); account.Authenticated || !account.Available || account.Login != "" || len(account.Repositories) != 0 {
		test.Fatal("保存后仍显示已结束的临时登录状态")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if len(vault.values) != 1 || !bytes.Equal(vault.values[host.profile.ID()], client.token) {
		test.Fatal("GitHub token was not saved under the profile credential ID")
	}
}

func TestGitHubRepositoryCreationSurvivesViewContextCancellation(test *testing.T) {
	app, host := startSyncTargetHost(test, &syncTestVault{}, nil)
	waitSyncTargetIdle(app, host)
	client := &syncTestGitHubClient{
		token: []byte("github-test-token"), createStarted: make(chan struct{}), createRelease: make(chan struct{}),
	}
	app.Post(func() {
		host.githubClient = client
		host.githubToken = bytes.Clone(client.token)
		host.githubState.Set(&settingsview.GitHubAccountState{
			Available: true, Authenticated: true, Login: "alice",
			Repositories: []settingsview.GitHubRepository{{Owner: "alice", Name: "existing", FullName: "alice/existing"}},
		})
	})
	app.Settle()

	viewContext, cancelView := context.WithCancel(test.Context())
	defer cancelView()
	created := make(chan error, 1)
	app.Post(func() {
		host.createGitHubRepository(viewContext, "new-sync", "", func(_ settingsview.GitHubRepository, err error) {
			created <- err
		})
	})
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case <-client.createStarted:
			return syncGitHubState(app, host).Busy
		default:
			return false
		}
	})
	cancelView()
	close(client.createRelease)
	app.WaitUntil(5*time.Second, func() bool { return len(created) != 0 })
	if err := <-created; err != nil {
		test.Fatalf("repository creation inherited the disposed view context: %v", err)
	}
	if client.createdName != "new-sync" {
		test.Fatalf("created repository name = %q", client.createdName)
	}
	if state := syncGitHubState(app, host); len(state.Repositories) != 2 || state.Repositories[0].FullName != "alice/new-sync" {
		test.Fatalf("new repository was not selected first: %+v", state.Repositories)
	}
}

func TestGitHubLoginOpensVerificationPageAndSurvivesSettingsBlur(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	openedURLs := make(chan string, 1)
	app.OpenURL = func(value string) bool {
		openedURLs <- value
		return true
	}
	authorizeRelease := make(chan struct{})
	client := &syncTestGitHubClient{
		token: []byte("github-test-token"), deviceCode: make(chan struct{}, 1), authorizeRelease: authorizeRelease,
	}
	pageContext, cancelPage := context.WithCancel(test.Context())
	loginDone := make(chan error, 1)
	app.Post(func() {
		host.githubClient = client
		host.loginGitHub(pageContext, func(err error) { loginDone <- err })
	})
	app.WaitUntil(5*time.Second, func() bool {
		return syncGitHubState(app, host).Prompt != nil
	})
	cancelPage()
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case value := <-openedURLs:
			if value != "https://github.com/login/device" {
				test.Errorf("automatically opened URL = %q", value)
			}
			return true
		default:
			return false
		}
	})
	close(authorizeRelease)
	app.WaitUntil(5*time.Second, func() bool { return len(loginDone) != 0 })
	if err := <-loginDone; err != nil {
		test.Fatalf("settings page blur canceled GitHub authorization: %v", err)
	}
	if state := syncGitHubState(app, host); !state.Authenticated || state.Login != "alice" {
		test.Fatalf("GitHub account state after settings blur = %+v", state)
	}
}

func TestGitHubAccountProblemClassifiesRequestFailures(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		want string
	}{
		{name: "network unavailable", err: githubaccount.ErrUnavailable, want: "检查网络和代理"},
		{name: "invalid response", err: githubaccount.ErrInvalidResponse, want: "无法识别的响应"},
		{name: "request rejected", err: githubaccount.ErrRequestRejected, want: "拒绝了请求"},
		{name: "missing scope", err: githubaccount.ErrMissingScope, want: "权限不足"},
		{name: "device flow disabled", err: githubaccount.ErrDeviceFlowDisabled, want: "启用 Device Flow"},
		{name: "uncertain create", err: errors.Join(githubaccount.ErrCreationUncertain,
			&githubaccount.ResponseError{StatusCode: http.StatusServiceUnavailable, RequestID: "AB12-CD34"}),
			want: "HTTP 503，请求 ID AB12-CD34"},
		{name: "uncertain network create", err: errors.Join(githubaccount.ErrCreationUncertain, githubaccount.ErrUnavailable),
			want: "GitHub 服务或网络中断"},
		{name: "unknown", err: errors.New("private detail"), want: "GitHub 请求失败，请稍后重试"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			problem := githubAccountProblem(testCase.err)
			if !strings.Contains(problem, testCase.want) || strings.Contains(problem, "访问凭据和远端数据未显示") || strings.Contains(problem, "private detail") {
				t.Fatalf("githubAccountProblem() = %q, want safe message containing %q", problem, testCase.want)
			}
		})
	}
}

func TestConfigureGitHubRejectsNilContext(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	app.Post(func() { host.githubToken = []byte("github-test-token") })
	app.Settle()

	result := make(chan error, 1)
	app.Post(func() {
		host.configureGitHub(nil, fixtureSyncTarget(), func(err error) { result <- err })
	})
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case err := <-result:
			if !errors.Is(err, githubaccount.ErrInvalidRequest) {
				test.Errorf("configureGitHub(nil) error = %v", err)
			}
			return true
		default:
			return false
		}
	})
	if state := syncHostState(app, host); state.Busy {
		test.Fatal("nil context started a configuration task")
	}
}

func syncGitHubState(app *nsgotest.App, host *syncTargetHost) settingsview.GitHubAccountState {
	var state settingsview.GitHubAccountState
	app.Post(func() { state = host.githubAccountState() })
	app.Settle()
	return state
}

func TestSyncTargetDeleteChecksReadinessAndIdentity(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if err := deleteSyncCredential(app, host, test.Context()); !errors.Is(err, syncprofile.ErrNotConfigured) {
		test.Fatal(err)
	}
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("retained-test-secret")); err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if err := deleteSyncCredential(app, host, ctx); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host.dataDir, "sync", "profile.json"), []byte("damaged"), 0o600); err != nil {
		test.Fatal(err)
	}
	if err := deleteSyncCredential(app, host, test.Context()); !errors.Is(err, syncprofile.ErrInvalidProfile) {
		test.Fatal(err)
	}
	if err := deleteSyncCredential(app, host, test.Context()); !errors.Is(err, syncprofile.ErrInvalidProfile) {
		test.Fatal(err)
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.deletes != 0 || len(vault.values) != 1 {
		test.Fatal("invalid delete request touched credential store")
	}
}

func TestSyncTargetDeleteSerializesAndConfirmsLateCancellation(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("阻塞删除的并发和取消顺序在无头模式验证")
	}
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-only-secret")); err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	vault.mu.Lock()
	vault.onDelete = func() { close(entered); <-release; cancel() }
	vault.mu.Unlock()
	result := make(chan error, 1)
	app.Post(func() { host.removeCredential(ctx, func(err error) { result <- err }) })
	app.Settle()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		test.Fatal("delete did not start")
	}
	if err := deleteSyncCredential(app, host, test.Context()); !errors.Is(err, settingsview.ErrPreferenceBusy) {
		test.Fatal(err)
	}
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("unused-test-secret")); !errors.Is(err, settingsview.ErrPreferenceBusy) {
		test.Fatal(err)
	}
	unblock()
	var removedErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case removedErr = <-result:
			return true
		default:
			return false
		}
	})
	if removedErr != nil || syncHostState(app, host).CredentialReady {
		test.Fatal("late cancellation denied confirmed deletion")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 1 || vault.deletes != 1 {
		test.Fatal("overlapping request reached credential store")
	}
}

func TestSyncTargetHostPersistsAndKeepsApplicationLifetime(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if state := syncHostState(app, host); state.Configured || state.Unavailable {
		test.Fatal("new target was not idle")
	}
	ctx, cancel := context.WithCancel(test.Context())
	if err := saveSyncTarget(app, host, ctx, fixtureSyncTarget(), []byte("test-only-access-secret")); err != nil {
		test.Fatal(err)
	}
	cancel()
	state := syncHostState(app, host)
	if !state.Configured || !state.CredentialReady || state.Target != fixtureSyncTarget() || state.Problem != "" {
		test.Fatal("save did not publish confirmed state")
	}
	app.Post(func() {
		if err := host.profile.Check(test.Context()); err != nil {
			test.Errorf("save cancellation killed profile: %v", err)
		}
	})
	app.Settle()
	data, err := os.ReadFile(filepath.Join(host.dataDir, "sync", "profile.json"))
	if err != nil || bytes.Contains(data, []byte("test-only-access-secret")) {
		test.Fatal("missing profile or plaintext access secret")
	}
	if _, err := os.Stat(filepath.Join(host.dataDir, "sync", "state.json")); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("configuring target created a synchronization transaction")
	}
	var id string
	app.Post(func() { id = host.profile.ID(); host.Close() })
	app.Settle()
	reopened, err := syncprofile.Open(test.Context(), filepath.Join(host.dataDir, "sync"))
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	secret, err := vault.Get(reopened.ID())
	defer clear(secret)
	if err != nil || string(secret) != "test-only-access-secret" || reopened.ID() != id {
		test.Fatal("target or credential binding did not survive reopen")
	}
}

func TestSyncTargetSwitchKeepsCredentialsAndLocalDataSeparate(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	ctx := test.Context()
	first := fixtureSyncTarget()
	second := syncprofile.Target{Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "example", Repository: "sync", Path: "data.enc"}
	if err := saveSyncTarget(app, host, ctx, first, []byte("first-test-access")); err != nil {
		test.Fatal(err)
	}
	firstID := host.profile.ID()
	if err := host.ensureCustomDataStore(ctx); err != nil {
		test.Fatal(err)
	}
	local := host.customDataStore
	data, err := local.Replace(ctx, "", syncdata.Records{Aliases: []syncdata.Alias{{ID: "local", Alias: "设置", Target: appAppearanceID, Enabled: true}}})
	if err != nil {
		test.Fatal(err)
	}
	change := func(operation context.Context, target syncprofile.Target, secret string) error {
		test.Helper()
		result := make(chan error, 1)
		app.Post(func() {
			input := []byte(secret)
			host.options().SwitchTarget(operation, target, input, func(err error) { result <- err })
			clear(input)
		})
		app.WaitUntil(5*time.Second, func() bool { return len(result) > 0 })
		return <-result
	}
	operation, cancel := context.WithCancel(ctx)
	cancel()
	if err := change(operation, second, "ignored"); !errors.Is(err, context.Canceled) || host.profile.ID() != firstID {
		test.Fatalf("取消后更改了目标: %v", err)
	}
	if err := change(ctx, second, "second-test-access"); err != nil {
		test.Fatal(err)
	}
	secondID := host.profile.ID()
	state := syncHostState(app, host)
	if secondID == firstID || state.Target != second || !state.CredentialReady || state.Saved == nil || len(state.Saved.Items) != 2 {
		test.Fatal("未发布两个独立的同步目标")
	}
	if err := change(ctx, first, "must-not-replace"); !errors.Is(err, syncprofile.ErrExists) || host.profile.ID() != secondID {
		test.Fatalf("新增操作覆盖了已有目标: %v", err)
	}
	if err := change(ctx, first, ""); err != nil || host.profile.ID() != firstID || !syncHostState(app, host).CredentialReady {
		test.Fatalf("无法恢复原目标与本机凭据: %v", err)
	}
	if err := deleteSyncCredential(app, host, ctx); err != nil {
		test.Fatal(err)
	}
	if err := change(ctx, second, ""); err != nil || !syncHostState(app, host).CredentialReady {
		test.Fatalf("删除首个目标凭据影响了另一目标: %v", err)
	}
	secret, err := vault.Get(secondID)
	defer clear(secret)
	if err != nil || string(secret) != "second-test-access" {
		test.Fatal("已保存的第二个目标凭据被错误地更新")
	}
	stored, err := host.customDataStore.VerifiedSnapshot(ctx)
	if err != nil || local != host.customDataStore || data.Revision != stored.Revision || !syncdata.Equal(data.Records, stored.Records) {
		test.Fatal("切换目标破坏了本机自定义数据")
	}
	if err := change(ctx, first, ""); err != nil || syncHostState(app, host).CredentialReady {
		test.Fatal("切回缺少凭据的目标后错误地沿用了另一目标的凭据")
	}
}

func TestSyncTargetCustomDataStoreUsesIndependentCredential(test *testing.T) {
	t := test
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("custom-data-test-secret")); err != nil {
		test.Fatal(err)
	}

	result := make(chan error, 1)
	app.Post(func() {
		result <- host.ensureCustomDataStore(test.Context())
	})
	var ensureErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case ensureErr = <-result:
			return true
		default:
			return false
		}
	})
	if ensureErr != nil {
		test.Fatalf("ensureCustomDataStore() = %v", ensureErr)
	}
	want := syncdata.Records{Secrets: []syncdata.Secret{{ID: "migrated-token", Kind: "token", Value: "stored-secret-value"}}}
	app.Post(func() {
		state, err := host.customDataStore.Snapshot()
		if err == nil {
			_, err = host.customDataStore.Replace(test.Context(), state.Revision, want)
		}
		if err == nil {
			err = host.customDataStore.Close()
		}
		host.customDataStore = nil
		result <- err
	})
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case ensureErr = <-result:
			return true
		default:
			return false
		}
	})
	if ensureErr != nil {
		t.Fatalf("seed custom data = %v", ensureErr)
	}

	customID := customDataCredentialID()
	legacyID := legacyCustomDataCredentialID(host.profile.ID())
	vault.mu.Lock()
	legacyKey := bytes.Clone(vault.values[customID])
	clear(vault.values[customID])
	delete(vault.values, customID)
	vault.values[legacyID] = bytes.Clone(legacyKey)
	vault.mu.Unlock()
	app.Post(func() {
		err := host.ensureCustomDataStore(test.Context())
		if err != nil {
			test.Errorf("custom data migration = %v", err)
			return
		}
		state, err := host.customDataStore.Snapshot()
		if err != nil || !syncdata.Equal(state.Records, want) {
			test.Errorf("migrated custom data = %+v, %v", state, err)
		}
	})
	app.Settle()

	vault.mu.Lock()
	defer vault.mu.Unlock()
	if !bytes.Equal(vault.values[customID], legacyKey) || len(vault.values[customID]) != 32 {
		test.Fatal("custom data key was not stored under an independent credential")
	}
}

func TestCustomDataManagementWorksWithoutSyncProfile(test *testing.T) {
	t := test
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if state := waitCustomDataIdle(app, host); !state.Ready || vault.reads != 0 || vault.writes != 0 {
		t.Fatal("新设备启动时不应创建空数据密钥或要求手动刷新")
	}
	options := host.customDataOptions()
	loaded := make(chan error, 1)
	app.Post(func() { options.Load(test.Context(), func(err error) { loaded <- err }) })
	waitCustomDataIdle(app, host)
	if err := <-loaded; err != nil {
		t.Fatalf("Load() without sync profile = %v", err)
	}
	if host.profile != nil {
		t.Fatal("opening custom data unexpectedly created a sync profile")
	}
	state := waitCustomDataIdle(app, host)
	if !state.Ready || state.View.Revision != "" {
		t.Fatalf("initial custom data state = %+v", state)
	}

	command := syncdata.Command{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}
	created := make(chan error, 1)
	app.Post(func() {
		options.CreateCommand(test.Context(), state.View.Revision, command, func(err error) { created <- err })
	})
	waitCustomDataIdle(app, host)
	if err := <-created; err != nil {
		t.Fatalf("CreateCommand() = %v", err)
	}

	secret := syncdata.Secret{ID: "api-token", Kind: "token", Value: "local-secret-value"}
	createdSecret := make(chan error, 1)
	current := waitCustomDataIdle(app, host)
	app.Post(func() {
		options.CreateSecret(test.Context(), current.View.Revision, secret, func(err error) { createdSecret <- err })
	})
	waitCustomDataIdle(app, host)
	if err := <-createdSecret; err != nil {
		t.Fatalf("CreateSecret() = %v", err)
	}

	state = waitCustomDataIdle(app, host)
	if !state.Ready || len(state.View.Commands) != 1 || len(state.View.Secrets) != 1 {
		t.Fatalf("custom data state = %+v", state)
	}
	if strings.Contains(strings.Join([]string{state.View.Secrets[0].ID, state.View.Secrets[0].Kind}, " "), secret.Value) {
		t.Fatal("custom data state exposed secret value")
	}
	app.Post(host.Close)
	app.Settle()
}

func TestLauncherRestoresAliasesFromLocalStore(test *testing.T) {
	vault := &syncTestVault{}
	application := New(nil, noApplications, nil, nil, nil)
	application.EnableSyncTargetSettings()
	application.syncCredentials = vault
	app := nsgotest.StartApp(test, func(owner *core.Scope) {
		directory, err := syncprofile.EnsureDirectory(owner.Context(), owner.DataDir(), "sync")
		if err != nil {
			test.Fatal(err)
		}
		key, err := syncdata.NewKey()
		if err != nil {
			test.Fatal(err)
		}
		defer clear(key)
		if err := vault.Set(customDataCredentialID(), key); err != nil {
			test.Fatal(err)
		}
		store, err := syncdata.OpenStore(owner.Context(), directory, key)
		if err != nil {
			test.Fatal(err)
		}
		_, err = store.Replace(owner.Context(), "", syncdata.Records{Aliases: []syncdata.Alias{
			{ID: "theme", Alias: "夜间模式", Target: appAppearanceID, Enabled: true},
		}})
		if err := errors.Join(err, store.Close()); err != nil {
			test.Fatal(err)
		}
		application.start(test.Context(), owner)
	}, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.Type("id:launcher-query", "yejianmoshi")
	settleLauncherSearch(app)
	panel.WaitFor(`role:option "外观设置"`, 5*time.Second)
	panel.Key("Enter")
	panel.Find("id:app-settings-theme")
}

func TestAliasIndexFollowsLocalEditsAndPluginSnapshots(test *testing.T) {
	app, host := startSyncTargetHost(test, &syncTestVault{}, nil)
	waitSyncTargetIdle(app, host)
	const pluginID = "plugin:dev.test.tools#clock"
	entries := []search.Entry{
		{ID: "setting:screen", Title: "Screen", Kind: search.Setting},
		{ID: "app:local", Title: "Local", Kind: search.Application},
		{ID: pluginID, Title: "Clock", Kind: search.Plugin},
	}
	var base *core.Signal[*search.Index]
	var index func() *search.Index
	app.Post(func() {
		base = core.NewSignal(host.owner, search.NewIndex(entries[:2]))
		index = host.indexWithAliases(base.Get)
	})
	app.Settle()
	check := func(query, want string) {
		test.Helper()
		var got []search.Entry
		app.Post(func() { got = index().Match(query) })
		app.Settle()
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0].ID != want) {
			test.Fatalf("查询 %q 得到 %+v，期望 ID %q", query, got, want)
		}
	}
	options := host.customDataOptions()
	edit := func(alias syncdata.Alias, action func(context.Context, string, syncdata.Alias, func(error))) {
		test.Helper()
		result := make(chan error, 1)
		app.Post(func() {
			action(test.Context(), options.State().View.Revision, alias, func(err error) { result <- err })
		})
		waitCustomDataIdle(app, host)
		if err := <-result; err != nil {
			test.Fatal(err)
		}
	}
	alias := syncdata.Alias{ID: "clock", Alias: "闹钟", Target: pluginID, Enabled: true}
	edit(alias, options.CreateAlias)
	check("闹钟", "")
	app.Post(func() { base.Set(search.NewIndex(entries)) })
	check("闹钟", pluginID)
	app.Post(func() { base.Set(search.NewIndex(entries[:2])) })
	check("闹钟", "")
	alias.Alias, alias.Target = "屏幕", entries[0].ID
	edit(alias, options.UpdateAlias)
	check("pingmu", entries[0].ID)
	alias.Enabled = false
	edit(alias, options.UpdateAlias)
	check("屏幕", "")
	alias.Enabled, alias.Target = true, entries[1].ID
	edit(alias, options.UpdateAlias)
	check("屏幕", "")
	alias.Target = entries[0].ID
	edit(alias, options.UpdateAlias)
	check("屏幕", entries[0].ID)
	app.Post(func() {
		options.DeleteAlias(test.Context(), options.State().View.Revision, alias.ID, func(err error) {
			if err != nil {
				test.Error(err)
			}
		})
	})
	waitCustomDataIdle(app, host)
	check("屏幕", "")
}

func TestSyncPreviewExpiryReleasesEditingAndRejectsCommit(test *testing.T) {
	app, host := startSyncTargetHost(test, &syncTestVault{}, func(owner *core.Scope) {
		if err := settingsview.BindLocalPreferences(owner); err != nil {
			test.Fatal(err)
		}
	})
	waitSyncTargetIdle(app, host)
	for _, commitImmediately := range []bool{false, true} {
		app.Post(func() {
			lifetime, cancel := context.WithCancel(host.ctx)
			guard, err := settingsview.BeginPreferenceGuard(lifetime, host.owner)
			if err != nil {
				cancel()
				test.Error(err)
				return
			}
			preparation, stop := context.WithTimeout(lifetime, syncPreviewTimeout)
			job := &syncPreviewJob{ctx: lifetime, cancel: cancel, guard: guard, operation: preparation, operationCancel: stop}
			host.previewJob = job
			host.busy = true
			host.applyPreferences = func(context.Context, settingsview.PreferenceChange, func(error)) {
				test.Error("过期预览仍应用了偏好")
			}
			host.finishPreview(job, nil, syncflow.Preview{Generation: "expired", Conflicts: []syncmerge.Conflict{{}}})
		})
		app.WaitUntil(5*time.Second, func() bool { return syncHostState(app, host).PreviewReady })
		app.Post(func() {
			job := host.previewJob
			initial := job.operation
			host.setPreviewChoice(0, settingsview.SyncPreviewChoiceLocal)
			if initial.Err() == nil || job.operation.Err() != nil || job.ctx.Err() != nil {
				test.Error("冲突选择未更新独立闲置期限")
			}
			if _, err := settingsview.ReadPreferenceState(host.owner); !errors.Is(err, settingsview.ErrPreferenceBusy) {
				test.Error("预览期间偏好编辑未锁定")
			}
			job.operationCancel()
			if commitImmediately {
				host.commitPreview(test.Context(), nil, nil, func(err error) {
					if !errors.Is(err, context.Canceled) {
						test.Errorf("旧预览提交返回 %v", err)
					}
				})
			}
		})
		app.WaitUntil(5*time.Second, func() bool { return !syncHostState(app, host).PreviewReady })
		app.Post(func() {
			state := host.state.GetUntracked()
			if host.previewJob != nil || state.PreviewConflicts != nil || state.PreviewGeneration != "" || state.Problem == "" {
				test.Error("过期预览未清理或没有失效提示")
			}
			if _, err := settingsview.ReadPreferenceState(host.owner); err != nil {
				test.Errorf("偏好编辑未恢复: %v", err)
			}
		})
		app.Settle()
	}
}

func TestSyncTargetFirstSyncImportsRemoteCustomData(test *testing.T) {
	testSyncTargetFirstSync(test, false)
}

func TestSyncTargetPreviewRechecksPluginVersionChoice(test *testing.T) {
	testSyncTargetFirstSync(test, true)
}

func testSyncTargetFirstSync(test *testing.T, versionConflict bool) {
	test.Helper()
	ctx := test.Context()
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	preferences, err := settingsview.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	defaults, err := preferences.Snapshot(map[string]string{})
	if err != nil {
		test.Fatal(err)
	}
	want := syncdata.Records{
		Aliases: []syncdata.Alias{{ID: "remote", Alias: "夜间模式", Target: appAppearanceID, Enabled: true}},
		Secrets: []syncdata.Secret{{ID: "remote-credential", Kind: "token", Value: "remote-test-value"}},
	}
	remotePlugin := pluginSearchRecord(test, "dev.example.remote", true)
	snapshot, err := settingsview.BuildSyncConfigurationSnapshotWithData(defaults, []catalog.Record{remotePlugin}, &want, nil, nil)
	if err != nil {
		test.Fatal(err)
	}
	plain, err := codec.Encode(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain)
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		test.Fatal(err)
	}
	passphrase := []byte("local-test-passphrase")
	defer clear(passphrase)
	remote, err := cipher.Seal(ctx, passphrase, syncproto.Plaintext{Generation: rand.Text(), Data: plain})
	if err != nil {
		test.Fatal(err)
	}
	var remoteMu sync.Mutex
	var writes int
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		remoteMu.Lock()
		defer remoteMu.Unlock()
		response.Header().Set("ETag", `"existing"`)
		switch request.Method {
		case http.MethodGet:
			_, _ = response.Write(remote)
		case http.MethodPut:
			body, readErr := io.ReadAll(request.Body)
			if readErr != nil || request.Header.Get("If-Match") != `"existing"` ||
				bytes.Contains(body, []byte(want.Secrets[0].Value)) {
				test.Error("提交未保留远端条件或泄露明文")
				response.WriteHeader(http.StatusBadRequest)
				return
			}
			remote = body
			writes++
			response.WriteHeader(http.StatusNoContent)
		default:
			response.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	vault := &syncTestVault{}
	var installer *installflow.Installer
	app, host := startSyncTargetHost(test, vault, func(owner *core.Scope) {
		if err := settingsview.BindLocalPreferences(owner); err != nil {
			test.Fatal(err)
		}
		if versionConflict {
			local := remotePlugin.Clone()
			local.Manifest.Version = "2.0.0"
			local.Directory, err = catalog.VersionDirectory(local.Manifest.ID, local.Manifest.Version, local.TransactionID)
			if err != nil {
				test.Fatal(err)
			}
			writeSearchInstallation(test, filepath.Join(owner.DataDir(), "plugins"), local)
		}
		installer = installflow.New(owner.Context(), owner.DataDir(), installflow.Options{
			Policy: installflow.DefaultPolicy(), OpenStore: installflow.OpenLocalStore,
		}, nil)
		owner.Cleanup(func() { _ = installer.Close() })
		if err := installer.Refresh(); err != nil {
			test.Fatal(err)
		}
	})
	waitSyncTargetIdle(app, host)
	app.WaitUntil(5*time.Second, func() bool { return !installer.Snapshot().Busy() })
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: server.URL + "/sync.enc"}
	if err := saveSyncTarget(app, host, ctx, target, []byte("local-test-access")); err != nil {
		test.Fatal(err)
	}
	var index func() *search.Index
	app.Post(func() {
		host.installer = installer
		host.httpClient = server.Client()
		host.applyPreferences = func(operation context.Context, change settingsview.PreferenceChange, done func(error)) {
			update, updateErr := settingsview.BeginPreferenceUpdate(operation, host.owner, change)
			if updateErr == nil {
				_, updateErr = update.Commit(operation)
			}
			done(updateErr)
		}
		base := search.NewIndex(New(nil, noApplications, nil, nil, nil).settings)
		index = host.indexWithAliases(func() *search.Index { return base })
	})
	perform := func(action func(func(error))) error {
		test.Helper()
		result := make(chan error, 1)
		app.Post(func() { action(func(err error) { result <- err }) })
		var operationErr error
		app.WaitUntil(15*time.Second, func() bool {
			select {
			case operationErr = <-result:
				return true
			default:
				return false
			}
		})
		return operationErr
	}
	preview := func(done func(error)) { host.preview(ctx, passphrase, done) }
	rotate := func(done func(error)) {
		current, next := bytes.Clone(passphrase), []byte("changed-test-passphrase")
		host.options().RotatePassphrase(ctx, current, next, done)
		clear(current)
		clear(next)
	}
	if err := perform(rotate); !errors.Is(err, syncflow.ErrDisabled) {
		test.Fatalf("未启用的目标允许更换口令: %v", err)
	}
	if err := perform(preview); !errors.Is(err, syncflow.ErrDisabled) {
		test.Fatalf("未启用的目标允许生成预览: %v", err)
	}
	if err := perform(func(done func(error)) { host.setSyncEnabled(ctx, true, done) }); err != nil {
		test.Fatal(err)
	}
	if err := perform(preview); err != nil {
		test.Fatalf("新设备预览失败: %v", err)
	}
	conflicts := syncHostState(app, host).PreviewConflicts
	if conflicts == nil {
		test.Fatal("预览没有返回核对结果")
	}
	if versionConflict {
		if len(conflicts.Items) != 1 || conflicts.Items[0].Field != "version" || len(conflicts.PluginChanges) != 0 {
			test.Fatalf("未选择版本前不应使用占位值：%+v", conflicts)
		}
		choose := func(choice settingsview.SyncPreviewChoice) *settingsview.SyncPreviewConflicts {
			test.Helper()
			app.Post(func() { host.setPreviewChoice(0, choice) })
			app.WaitUntil(5*time.Second, func() bool {
				result := syncHostState(app, host).PreviewConflicts
				return result != nil && !result.Checking && result.Items[0].Choice == choice
			})
			return syncHostState(app, host).PreviewConflicts
		}
		blocked := choose(settingsview.SyncPreviewChoiceRemote)
		if blocked.LocalChanges.Aliases.Added != 1 || blocked.LocalChanges.Secrets.Added != 1 {
			test.Fatal("冲突选择完成后未显示本机数据变化")
		}
		if blocked.Problem != "" || len(blocked.PluginChanges) != 1 || !blocked.PluginChanges[0].Blocked() ||
			blocked.PluginChanges[0].LocalVersion != "2.0.0" || blocked.PluginChanges[0].CandidateVersion != "1.0.0" {
			test.Fatalf("未标出版本不一致：%+v", blocked)
		}
		commit := func(choice settingsview.SyncPreviewChoice) error {
			return perform(func(done func(error)) {
				host.commitPreview(ctx, passphrase, []settingsview.SyncPreviewChoice{choice}, done)
			})
		}
		if err := commit(settingsview.SyncPreviewChoiceRemote); !errors.Is(err, settingsview.ErrSyncPluginApply) {
			test.Fatalf("本机版本不符时提交返回 %v", err)
		}
		if err := commit(settingsview.SyncPreviewChoiceLocal); !errors.Is(err, syncflow.ErrUnresolved) {
			test.Fatalf("未核对的选择提交返回 %v", err)
		}
		// 首次同步没有共同基线，选它会删除必填的版本字段，不能误报本机版本不符。
		invalid := choose(settingsview.SyncPreviewChoiceBase)
		if invalid.LocalChanges.Aliases.Added != 0 || invalid.LocalChanges.Secrets.Added != 0 {
			test.Fatal("无效候选仍显示上次选择的数据变化")
		}
		if invalid.Problem != settingsview.SyncTargetError(syncflow.ErrInvalidResolution) || len(invalid.PluginChanges) != 0 {
			test.Fatalf("无效配置仍显示旧的插件差异：%+v", invalid)
		}
		if err := commit(settingsview.SyncPreviewChoiceBase); !errors.Is(err, syncflow.ErrInvalidResolution) {
			test.Fatalf("无效配置提交返回 %v", err)
		}
		app.Post(func() {
			host.setPreviewChoice(0, settingsview.SyncPreviewChoiceLocal)
			host.setPreviewChoice(0, settingsview.SyncPreviewChoiceRemote)
		})
		if result := choose(settingsview.SyncPreviewChoiceLocal); result.Problem != "" || len(result.PluginChanges) != 0 {
			test.Fatalf("改选本机后仍阻止提交：%+v", result)
		}
		remoteMu.Lock()
		before := writes
		remoteMu.Unlock()
		if before != 0 {
			test.Fatal("预览或被拒的提交修改了远端")
		}
		if err := commit(settingsview.SyncPreviewChoiceLocal); err != nil {
			test.Fatalf("改选本机后提交失败：%v", err)
		}
		return
	}
	if conflicts.LocalChanges.Aliases.Added != 1 || conflicts.LocalChanges.Secrets.Added != 1 {
		test.Fatal("自动合并未提示本机新增的别名和密钥数量")
	}
	if len(conflicts.PluginChanges) != 1 || conflicts.PluginChanges[0].ID != remotePlugin.Manifest.ID ||
		conflicts.PluginChanges[0].LocalVersion != "" || conflicts.PluginChanges[0].Blocked() {
		test.Fatalf("未正确提示仅同步远端插件清单：%+v", conflicts)
	}
	if err := perform(rotate); !errors.Is(err, settingsview.ErrPreferenceBusy) {
		test.Fatalf("预览期间允许更换口令: %v", err)
	}
	remoteMu.Lock()
	previewWrites := writes
	remoteMu.Unlock()
	if previewWrites != 0 || waitCustomDataIdle(app, host).View.Revision != "" {
		test.Fatal("预览提前提交了数据")
	}
	if err := perform(func(done func(error)) { host.commitPreview(ctx, passphrase, nil, done) }); err != nil {
		test.Fatalf("新设备提交失败: %v", err)
	}
	state := waitCustomDataIdle(app, host)
	if !state.Ready || state.View.Revision == "" || len(state.View.Aliases) != 1 || len(state.View.Secrets) != 1 {
		test.Fatal("未发布已确认的本机快照")
	}
	app.Post(func() {
		if got := index().Match("夜间模式"); len(got) != 1 || got[0].ID != appAppearanceID {
			test.Error("提交后搜索索引未更新")
		}
	})
	app.Settle()
	stored, err := host.customDataStore.Snapshot()
	if err != nil || !syncdata.Equal(stored.Records, want) {
		test.Fatal("远端记录未完整落盘")
	}
	if err := perform(func(done func(error)) {
		host.rotatePassphrase(ctx, []byte("wrong-test-passphrase"), []byte("changed-test-passphrase"), done)
	}); !errors.Is(err, syncproto.ErrAuthentication) || syncHostState(app, host).Problem == "" {
		test.Fatalf("错误口令未报告失败: %v", err)
	}
	if err := perform(rotate); err != nil {
		test.Fatalf("已应用同步后无法换钥: %v", err)
	}
	if actual := syncHostState(app, host); actual.Busy || actual.RecoveryRequired || actual.Problem != "" || !actual.CredentialReady {
		test.Fatal("换钥后未刷新同步状态")
	}
	passphrase = []byte("changed-test-passphrase")
	defer clear(passphrase)
	if err := perform(preview); err != nil {
		test.Fatalf("第二轮预览失败: %v", err)
	}
	if state := syncHostState(app, host); !state.PreviewReady || state.PreviewConflicts == nil || len(state.PreviewConflicts.Items) != 0 {
		test.Fatal("第二轮预览未正确复用基线")
	} else if changes := state.PreviewConflicts.LocalChanges; changes.Aliases != (settingsview.SyncChangeCounts{}) || changes.Secrets != (settingsview.SyncChangeCounts{}) {
		test.Fatal("第二轮预览重复提示已经应用的别名和密钥")
	}
	app.Post(func() {
		resolved, err := host.previewJob.plan.Resolve(nil)
		if err != nil {
			test.Error(err)
			return
		}
		defer clearSyncSnapshot(resolved)
		plugins, err := codec.Plugins(resolved)
		if err != nil || len(plugins) != 1 || plugins[0].ID != remotePlugin.Manifest.ID || !plugins[0].Enabled || len(host.previewJob.records) != 0 {
			test.Error("远端插件意图丢失或被误记为本机安装")
		}
	})
	app.Settle()
	// 应用仍在运行时文件发生变化，提交必须在创建待恢复日志和上传之前停止。
	if err := os.WriteFile(filepath.Join(host.dataDir, "sync", "data.json"), []byte("invalid"), 0o600); err != nil {
		test.Fatal(err)
	}
	if err := perform(func(done func(error)) { host.commitPreview(ctx, passphrase, nil, done) }); !errors.Is(err, syncdata.ErrStoreUncertain) {
		test.Fatalf("本机文件变化后提交返回 %v", err)
	}
	if state := syncHostState(app, host); state.PreviewReady || state.RecoveryRequired || state.Busy || state.Problem == "" {
		test.Fatal("上传前失败未清除预览或误报需要恢复")
	}
	if pending, err := host.profile.HasPendingRecovery(ctx); pending || err != nil {
		test.Fatalf("上传前失败不应写入待恢复日志: %v", err)
	}
	if state := waitCustomDataIdle(app, host); state.Ready || len(state.View.Aliases) != 0 {
		test.Fatal("文件失效后仍发布旧的自定义数据")
	}
	if err := perform(preview); !errors.Is(err, syncdata.ErrStoreUncertain) {
		test.Fatalf("失效缓存仍可生成预览: %v", err)
	}

	// 保留已认证的检查点，换用空目录模拟本机数据文件丢失。
	key, err := syncdata.NewKey()
	if err != nil {
		test.Fatal(err)
	}
	empty, err := syncdata.OpenStore(ctx, test.TempDir(), key)
	clear(key)
	if err != nil {
		test.Fatal(err)
	}
	// Store 借给应用后先于 TempDir 清理关闭，避免 Windows 删除仍打开的目录。
	defer func() {
		if err := empty.Close(); err != nil {
			test.Errorf("关闭空同步数据存储：%v", err)
		}
	}()
	app.Post(func() {
		if err := host.customDataStore.Close(); err != nil {
			test.Error(err)
		}
		host.customDataStore = empty
		host.customDataRepo = syncdata.NewRepository(empty)
	})
	if err := perform(preview); !errors.Is(err, syncdata.ErrDataUnavailable) {
		test.Fatalf("本机文件丢失时预览应失败，实际为 %v", err)
	}
	remoteMu.Lock()
	defer remoteMu.Unlock()
	if writes != 2 {
		test.Fatalf("上传次数 = %d", writes)
	}
}

func TestSyncTargetApplyRecoveryReplaysCommittedSnapshot(test *testing.T) {
	for _, scenario := range []string{"confirmed", "lost acknowledgement", "edited preferences", "edited records", "stale inspection"} {
		test.Run(scenario, func(test *testing.T) { runSyncTargetRecovery(test, scenario) })
	}
}

func TestSyncTargetDiscardRecoveryAfterConflict(test *testing.T) {
	for _, scenario := range []string{"write conflict", "rotated remote"} {
		test.Run(scenario, func(test *testing.T) { runSyncTargetRecovery(test, scenario) })
	}
}

func runSyncTargetRecovery(test *testing.T, scenario string) {
	test.Helper()
	lostAck := scenario == "lost acknowledgement"
	conflict := scenario == "write conflict" || scenario == "rotated remote"
	var remotePassphrase []byte
	if scenario == "rotated remote" {
		remotePassphrase = []byte("other-device-passphrase")
		defer clear(remotePassphrase)
	}
	t := test
	var remoteMu sync.Mutex
	var remoteData []byte
	remoteVersion := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		remoteMu.Lock()
		defer remoteMu.Unlock()
		if request.URL.Path != "/sync.enc" {
			http.NotFound(response, request)
			return
		}
		switch request.Method {
		case http.MethodGet:
			if len(remoteData) == 0 {
				response.WriteHeader(http.StatusNotFound)
				return
			}
			response.Header().Set("ETag", `"sync-1"`)
			_, _ = response.Write(remoteData)
		case http.MethodPut:
			if conflict || len(remoteData) == 0 && request.Header.Get("If-None-Match") != "*" ||
				len(remoteData) > 0 && request.Header.Get("If-Match") != `"sync-1"` {
				response.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			data, err := io.ReadAll(request.Body)
			if err != nil {
				http.Error(response, "read failed", http.StatusInternalServerError)
				return
			}
			remoteData = data
			remoteVersion++
			if lostAck {
				response.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			response.Header().Set("ETag", `"sync-1"`)
			response.WriteHeader(http.StatusCreated)
		default:
			response.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	vault := &syncTestVault{}
	passphrase := []byte("recovery-passphrase")
	customData := syncdata.Records{Secrets: []syncdata.Secret{{ID: "api-token", Kind: "token", Value: "recovery-secret-value"}}}
	var installer *installflow.Installer
	preferencesApplied := make(chan map[string]string, 1)
	app, host := startSyncTargetHost(test, vault, func(owner *core.Scope) {
		if err := settingsview.BindLocalPreferences(owner); err != nil {
			t.Fatal(err)
		}
		directory, err := syncprofile.EnsureDirectory(owner.Context(), owner.DataDir(), "sync")
		if err != nil {
			t.Fatal(err)
		}
		target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: server.URL + "/sync.enc"}
		profile, err := syncprofile.Create(owner.Context(), directory, target)
		if err != nil {
			t.Fatal(err)
		}
		if err := vault.Set(profile.ID(), []byte("recovery-access-secret")); err != nil {
			t.Fatal(err)
		}
		codec, err := settingsview.NewSyncConfigurationCodec()
		if err != nil {
			t.Fatal(err)
		}
		connection, err := profile.Connect(owner.Context(), syncprofile.ConnectOptions{
			Enabled: true, Credentials: vault, Codec: codec, HTTPClient: server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		applied, err := connection.ReadApplied(owner.Context(), passphrase)
		if err != nil {
			t.Fatal(err)
		}
		preferenceCodec, err := settingsview.NewSyncPreferencesCodec()
		if err != nil {
			t.Fatal(err)
		}
		preferences, err := preferenceCodec.Snapshot(map[string]string{"appearance": "dark"})
		if err != nil {
			t.Fatal(err)
		}
		plugins := []catalog.Record{pluginSearchRecord(test, "dev.example.remote", true)}
		candidate, err := settingsview.BuildSyncConfigurationSnapshotWithData(preferences, plugins, &customData, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := codec.Encode(candidate)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(plain)
		cipher, err := syncproto.NewCipher(codec.Version())
		if err != nil {
			t.Fatal(err)
		}
		remoteMu.Lock()
		generation := rand.Text()
		remoteData, err = cipher.Seal(owner.Context(), passphrase, syncproto.Plaintext{Generation: generation, Data: plain})
		remoteMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		defaults, err := preferenceCodec.Snapshot(nil)
		if err != nil {
			t.Fatal(err)
		}
		before, err := settingsview.BuildSyncConfigurationSnapshotWithData(defaults, nil, &customData, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := connection.Prepare(owner.Context(), passphrase, syncflow.RecordedRequest{
			Enabled: true, Local: before, AppliedRevision: applied.JournalRevision,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(remotePassphrase) != 0 {
			remoteMu.Lock()
			remoteData, err = cipher.Seal(owner.Context(), remotePassphrase, syncproto.Plaintext{Generation: generation, Data: plain})
			remoteMu.Unlock()
			if err != nil {
				test.Fatal(err)
			}
		}
		_, err = plan.Commit(owner.Context(), passphrase, nil)
		if (lostAck || conflict) && !errors.Is(err, syncflow.ErrCommitUncertain) || !lostAck && !conflict && err != nil {
			t.Fatal(err)
		}
		if err := profile.SetEnabled(owner.Context(), true); err != nil {
			t.Fatal(err)
		}
		if err := profile.Close(); err != nil {
			t.Fatal(err)
		}
		key, err := syncdata.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := vault.Set(customDataCredentialID(), key); err != nil {
			clear(key)
			t.Fatal(err)
		}
		store, err := syncdata.OpenStore(owner.Context(), directory, key)
		clear(key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Replace(owner.Context(), "", customData); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		installer = installflow.New(owner.Context(), owner.DataDir(), installflow.Options{
			Policy: installflow.DefaultPolicy(), OpenStore: installflow.OpenLocalStore,
		}, nil)
		owner.Cleanup(func() { _ = installer.Close() })
		if err := installer.Refresh(); err != nil {
			t.Fatal(err)
		}
	})
	defer clear(passphrase)
	app.Post(func() {
		host.installer = installer
		host.httpClient = server.Client()
		host.applyPreferences = func(ctx context.Context, change settingsview.PreferenceChange, done func(error)) {
			preferencesApplied <- maps.Clone(change.Values)
			update, err := settingsview.BeginPreferenceUpdate(ctx, host.owner, change)
			if err == nil {
				_, err = update.Commit(ctx)
			}
			done(err)
		}
	})
	waitSyncTargetIdle(app, host)
	app.WaitUntil(5*time.Second, func() bool {
		state := installer.Snapshot()
		return !state.Busy() && (state.Phase == installflow.Idle || state.Phase == installflow.Complete)
	})
	if state := syncHostState(app, host); !state.RecoveryRequired {
		t.Fatal("pending remote commit was not detected")
	}

	inspected := make(chan error, 1)
	app.Post(func() {
		host.inspectRecovery(test.Context(), passphrase, remotePassphrase, func(_ settingsview.SyncRecoveryObservation, err error) {
			inspected <- err
		})
	})
	var inspectErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case inspectErr = <-inspected:
			return true
		default:
			return false
		}
	})
	if conflict {
		state := syncHostState(app, host)
		if inspectErr != nil || !state.CanDiscardRecovery || state.RecoveryObserved != settingsview.SyncRecoveryRemoteDifferent {
			test.Fatalf("未识别冲突后的待处理候选: %v", inspectErr)
		}
		result := make(chan error, 1)
		app.Post(func() {
			input := bytes.Clone(passphrase)
			host.options().DiscardRecovery(test.Context(), input, remotePassphrase, func(err error) { result <- err })
			clear(input)
		})
		app.WaitUntil(5*time.Second, func() bool { return len(result) > 0 })
		state = syncHostState(app, host)
		if err := <-result; err != nil || state.RecoveryRequired || state.CanDiscardRecovery || state.Busy || len(preferencesApplied) != 0 {
			test.Fatalf("放弃候选后状态异常: %v", err)
		}
		previewPassphrase := passphrase
		if len(remotePassphrase) != 0 {
			previewPassphrase = remotePassphrase
		}
		app.Post(func() { host.preview(test.Context(), previewPassphrase, func(err error) { result <- err }) })
		app.WaitUntil(5*time.Second, func() bool { return len(result) > 0 })
		if err := <-result; err != nil || !syncHostState(app, host).PreviewReady {
			test.Fatalf("放弃后未解锁预览: %v", err)
		}
		app.Post(host.cancelPreview)
		app.Settle()
		remoteMu.Lock()
		defer remoteMu.Unlock()
		if remoteVersion != 0 {
			test.Fatal("放弃候选修改了远端")
		}
		return
	}
	if inspectErr != nil || syncHostState(app, host).RecoveryObserved != settingsview.SyncRecoveryRemoteCandidate {
		t.Fatalf("recovery inspection = %v", inspectErr)
	}

	switch scenario {
	case "stale inspection":
		app.Post(func() { host.recoveryRevision = rand.Text() })
	case "edited preferences":
		app.Post(func() {
			current, err := settingsview.ReadPreferenceState(host.owner)
			if err != nil {
				test.Error(err)
				return
			}
			update, err := settingsview.BeginPreferenceUpdate(test.Context(), host.owner, settingsview.PreferenceChange{
				Revision: current.Revision, Values: map[string]string{"appearance": "light"},
			})
			if err == nil {
				_, err = update.Commit(test.Context())
			}
			if err != nil {
				test.Error(err)
			}
		})
	case "edited records":
		current, err := host.customDataStore.Snapshot()
		if err != nil {
			test.Fatal(err)
		}
		if _, err := host.customDataStore.Replace(test.Context(), current.Revision, syncdata.Records{}); err != nil {
			test.Fatal(err)
		}
	}
	recovered := make(chan error, 1)
	app.Post(func() { host.applyRecovery(test.Context(), passphrase, func(err error) { recovered <- err }) })
	var recoveryErr error
	app.WaitUntil(5*time.Second, func() bool {
		select {
		case recoveryErr = <-recovered:
			return true
		default:
			return false
		}
	})
	if scenario != "confirmed" && !lostAck {
		state := syncHostState(app, host)
		if !errors.Is(recoveryErr, syncflow.ErrRecoveryStateChanged) || !state.RecoveryRequired || state.Busy ||
			state.RecoveryObserved != settingsview.SyncRecoveryUninspected || len(preferencesApplied) != 0 {
			test.Fatalf("现场已变化时仍允许应用偏好或复用核对结果: %v", recoveryErr)
		}
		if pending, err := host.profile.HasPendingRecovery(test.Context()); !pending || err != nil {
			test.Fatalf("恢复失败未保留日志: %v", err)
		}
		app.Post(func() {
			current, err := settingsview.ReadPreferenceState(host.owner)
			if err != nil || scenario == "edited preferences" && current.Values["appearance"] != "light" {
				test.Error("恢复失败未释放编辑权限或覆盖了本机修改")
			}
		})
		app.Settle()
		return
	}
	if recoveryErr != nil || syncHostState(app, host).RecoveryRequired {
		t.Fatalf("recovery apply = %v", recoveryErr)
	}
	if values := <-preferencesApplied; values["appearance"] != "dark" {
		t.Fatalf("recovered preferences = %v", values)
	}
	var stored syncdata.StoreState
	app.Post(func() {
		var err error
		stored, err = host.customDataStore.Snapshot()
		if err != nil {
			t.Errorf("custom data snapshot: %v", err)
		}
	})
	app.Settle()
	if len(stored.Records.Secrets) != 1 || stored.Records.Secrets[0] != customData.Secrets[0] {
		t.Fatal("recovery did not preserve the committed local secret")
	}
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	connection, err := host.profile.Connect(test.Context(), syncprofile.ConnectOptions{
		Enabled: true, Credentials: vault, Codec: codec, HTTPClient: server.Client(),
	})
	if err != nil {
		test.Fatal(err)
	}
	applied, err := connection.ReadApplied(test.Context(), passphrase)
	if err != nil || applied.Baseline == nil || len(applied.Checkpoint) == 0 {
		test.Fatalf("恢复后未发布基线与检查点: %v", err)
	}
	defer clear(applied.Checkpoint)
	defer clearSyncSnapshot(applied.Baseline.Snapshot)
	plugins, err := codec.Plugins(applied.Baseline.Snapshot)
	if err != nil || len(plugins) != 1 || plugins[0].ID != "dev.example.remote" || len(installer.Snapshot().Records) != 0 {
		test.Fatal("恢复后未保留远端独有插件意图或发生了自动安装")
	}
	remoteMu.Lock()
	defer remoteMu.Unlock()
	if remoteVersion != 1 {
		t.Fatalf("recovery unexpectedly rewrote remote data %d times", remoteVersion)
	}
}

func TestCustomDataCredentialIDIsStableAndIndependent(test *testing.T) {
	first := customDataCredentialID()
	if first == "" || first != customDataCredentialID() {
		test.Fatalf("customDataCredentialID() is not stable: %q", first)
	}
	if strings.Contains(first, "profile") || len(first) != 52 {
		test.Fatalf("customDataCredentialID() exposed profile state: %q", first)
	}
}

func TestSyncTargetCredentialFailuresPreserveTargetAndAllowRetry(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("故障注入在无头模式验证")
	}
	for _, afterWrite := range []bool{false, true} {
		name := "before write"
		if afterWrite {
			name = "after write"
		}
		test.Run(name, func(test *testing.T) {
			vault := &syncTestVault{writeErr: errors.New("private backend details"), writeBeforeError: afterWrite}
			app, host := startSyncTargetHost(test, vault, nil)
			waitSyncTargetIdle(app, host)
			if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-only-first-secret")); !errors.Is(err, syncprofile.ErrCredential) {
				test.Fatal(err)
			}
			state := syncHostState(app, host)
			if !state.Configured || state.CredentialReady != afterWrite || state.Unavailable {
				test.Fatal("credential failure lost target or reported an invented state")
			}
			vault.mu.Lock()
			vault.writeErr = nil
			vault.mu.Unlock()
			if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("test-only-second-secret")); err != nil {
				test.Fatal(err)
			}
			if state := syncHostState(app, host); !state.CredentialReady || state.Problem != "" {
				test.Fatal("retry did not clear failure")
			}
			changed := fixtureSyncTarget()
			changed.Endpoint = "https://other.example.test/nspark.enc"
			if err := saveSyncTarget(app, host, test.Context(), changed, []byte("wrong-target-secret")); !errors.Is(err, syncprofile.ErrChanged) {
				test.Fatal(err)
			}
			vault.mu.Lock()
			defer vault.mu.Unlock()
			if vault.writes != 2 || len(vault.values) != 1 {
				test.Fatal("retarget request changed credentials")
			}
		})
	}
}

func TestSyncTargetSaveRejectsCanceledAndPreservesConfirmedLateWrite(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if err := saveSyncTarget(app, host, ctx, fixtureSyncTarget(), []byte("unused-test-secret")); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	ctx, cancel = context.WithCancel(test.Context())
	defer cancel()
	vault.mu.Lock()
	vault.onSet = cancel
	vault.mu.Unlock()
	if err := saveSyncTarget(app, host, ctx, fixtureSyncTarget(), []byte("confirmed-test-secret")); err != nil {
		test.Fatalf("late cancellation denied confirmed write: %v", err)
	}
	if state := syncHostState(app, host); !state.CredentialReady {
		test.Fatal("late write missing")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 1 {
		test.Fatal("pre-canceled request wrote credentials")
	}
}

func TestSyncTargetInitializationBlocksConcurrentSave(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("初始化并发控制在无头模式验证")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	vault := &syncTestVault{onGet: func() { once.Do(func() { close(entered); <-release }) }}
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	app, host := startSyncTargetHost(test, vault, func(owner *core.Scope) {
		directory, err := syncprofile.EnsureDirectory(test.Context(), owner.DataDir(), "sync")
		if err != nil {
			test.Fatal(err)
		}
		profile, err := syncprofile.Create(test.Context(), directory, fixtureSyncTarget())
		if err != nil {
			test.Fatal(err)
		}
		if err := profile.Close(); err != nil {
			test.Fatal(err)
		}
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		test.Fatal("credential read did not start")
	}
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("unused-test-secret")); !errors.Is(err, settingsview.ErrPreferenceBusy) {
		test.Fatal(err)
	}
	unblock.Do(func() { close(release) })
	waitSyncTargetIdle(app, host)
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 0 {
		test.Fatal("save raced initialization")
	}
}

func TestSyncTargetHostDoesNotRecreateDamagedIdentity(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, func(owner *core.Scope) {
		directory, err := syncprofile.EnsureDirectory(test.Context(), owner.DataDir(), "sync")
		if err != nil {
			test.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "state.json"), []byte(`{"retained":"evidence"}`), 0o600); err != nil {
			test.Fatal(err)
		}
	})
	waitSyncTargetIdle(app, host)
	if state := syncHostState(app, host); !state.Unavailable || state.Configured {
		test.Fatal("orphan journal treated as unconfigured target")
	}
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("unused-test-secret")); !errors.Is(err, syncprofile.ErrInvalidProfile) {
		test.Fatal(err)
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 0 || vault.reads != 0 {
		test.Fatal("damaged identity touched credential store")
	}
}

func TestSyncTargetHostRejectsChangedProfileBeforeCredentialWrite(test *testing.T) {
	vault := &syncTestVault{}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("original-test-secret")); err != nil {
		test.Fatal(err)
	}
	filename := filepath.Join(host.dataDir, "sync", "profile.json")
	if err := os.WriteFile(filename, []byte(`{"damaged":"identity"}`), 0o600); err != nil {
		test.Fatal(err)
	}
	if err := saveSyncTarget(app, host, test.Context(), fixtureSyncTarget(), []byte("unused-test-secret")); !errors.Is(err, syncprofile.ErrInvalidProfile) {
		test.Fatal(err)
	}
	if state := syncHostState(app, host); !state.Configured || !state.Unavailable {
		test.Fatal("changed profile did not stop further modifications")
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 1 {
		test.Fatal("changed profile accepted credential replacement")
	}
	for _, secret := range vault.values {
		if string(secret) != "original-test-secret" {
			test.Fatal("changed profile lost original credential")
		}
	}
}

func TestValidateSyncPluginIntentProjectsInstalledVersions(test *testing.T) {
	current := []catalog.Record{
		{Manifest: manifest.Manifest{ID: "dev.example.first", Version: "1.0.0"}, Enabled: true},
		{Manifest: manifest.Manifest{ID: "dev.example.second", Version: "2.0.0"}, Enabled: false},
	}
	for _, testCase := range []struct {
		name    string
		plugins []syncinventory.Plugin
		wantErr bool
	}{
		{
			name: "exact set",
			plugins: []syncinventory.Plugin{
				{ID: "dev.example.first", Version: "1.0.0", Enabled: false},
				{ID: "dev.example.second", Version: "2.0.0", Enabled: true},
			},
		},
		{
			name:    "remote missing local plugin",
			plugins: []syncinventory.Plugin{{ID: "dev.example.first", Version: "1.0.0"}},
			wantErr: true,
		},
		{
			name: "remote adds unavailable plugin",
			plugins: []syncinventory.Plugin{
				{ID: "dev.example.first", Version: "1.0.0"},
				{ID: "dev.example.second", Version: "2.0.0", Enabled: true},
				{ID: "dev.example.third", Version: "3.0.0"},
			},
		},
		{
			name: "remote changes installed version",
			plugins: []syncinventory.Plugin{
				{ID: "dev.example.first", Version: "1.1.0"},
				{ID: "dev.example.second", Version: "2.0.0"},
			},
			wantErr: true,
		},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			got, err := validateSyncPluginIntent(current, testCase.plugins)
			if (err != nil) != testCase.wantErr || testCase.wantErr && !errors.Is(err, settingsview.ErrSyncPluginApply) {
				test.Fatalf("validateSyncPluginIntent() error = %v, want error %v", err, testCase.wantErr)
			}
			if err == nil && !maps.Equal(got, map[string]bool{"dev.example.first": false, "dev.example.second": true}) {
				test.Fatalf("本机插件启用状态 = %v", got)
			}
		})
	}
}

func TestSyncTargetHostCloseWaitsAndSuppressesLateCallback(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("阻塞系统调用与关闭顺序在无头模式验证")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	vault := &syncTestVault{onSet: func() { close(entered); <-release }}
	app, host := startSyncTargetHost(test, vault, nil)
	waitSyncTargetIdle(app, host)
	callbacks := 0
	app.Post(func() {
		host.configure(test.Context(), fixtureSyncTarget(), []byte("retained-test-secret"), func(error) { callbacks++ })
	})
	app.Settle()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		test.Fatal("credential write did not start")
	}
	checked := make(chan error, 1)
	go func() {
		defer unblock()
		select {
		case <-host.ctx.Done():
			opened, err := syncprofile.Open(test.Context(), filepath.Join(host.dataDir, "sync"))
			if opened != nil {
				_ = opened.Close()
			}
			checked <- err
		case <-test.Context().Done():
			checked <- test.Context().Err()
		}
	}()
	app.Post(host.Close)
	app.Settle()
	if err := <-checked; !errors.Is(err, syncjournal.ErrLocked) {
		test.Fatal("profile lock released before blocked credential write completed")
	}
	app.Settle()
	if callbacks != 0 || host.profile != nil {
		test.Fatal("closed host delivered a stale result or retained its profile")
	}
	reopened, err := syncprofile.Open(test.Context(), filepath.Join(host.dataDir, "sync"))
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	secret, err := vault.Get(reopened.ID())
	defer clear(secret)
	if err != nil || string(secret) != "retained-test-secret" {
		test.Fatal("close deleted a late confirmed credential")
	}
}

func TestApplicationSyncTargetSwitchesFromSettings(test *testing.T) {
	vault := &syncTestVault{}
	host := New(nil, noApplications, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	host.EnablePreferencePersistence()
	host.EnableSyncTargetSettings()
	host.syncCredentials = vault
	app := nsgotest.StartApp(test, func(owner *core.Scope) { host.start(test.Context(), owner) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.Type("id:launcher-query", "同步设置")
	panel.Key("enter")
	panel.WaitFor("id:app-settings-sync", 3*time.Second)
	panel.WaitUntil(5*time.Second, func() bool { return !panel.Find("id:app-settings-sync-save").Props.Disabled })
	press := func(id string) {
		test.Helper()
		panel.ScrollIntoView(id)
		panel.Press(id)
	}
	save := func(address, secret string) {
		test.Helper()
		panel.ScrollIntoView("id:app-settings-sync-endpoint")
		panel.Type("id:app-settings-sync-endpoint", address)
		panel.ScrollIntoView("id:app-settings-sync-credential")
		panel.Type("id:app-settings-sync-credential", secret)
		press("id:app-settings-sync-save")
		panel.WaitFor("id:app-settings-sync-credential-status", 5*time.Second)
	}
	save(fixtureSyncTarget().Endpoint, "first-test-secret")
	if !panel.Find("id:app-settings-sync-preview").Props.Disabled || !panel.Find("id:app-settings-sync-passphrase").Props.Disabled {
		test.Fatal("保存目标后自动启用了同步")
	}
	press("id:app-settings-sync-enabled")
	panel.WaitUntil(5*time.Second, func() bool { return !panel.Find("id:app-settings-sync-preview").Props.Disabled })
	panel.ScrollIntoView("id:app-settings-sync-passphrase")
	panel.Type("id:app-settings-sync-passphrase", "unused-test-passphrase")
	press("id:app-settings-sync-add")
	if panel.Exists("id:app-settings-sync-passphrase") || panel.Exists("id:app-settings-sync-delete") ||
		panel.Find("id:app-settings-sync-endpoint").Text != "" || panel.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("新增目标时仍可操作原目标或复用了原输入")
	}
	press("id:app-settings-sync-add-cancel")
	if panel.Find("id:app-settings-sync-passphrase").Text != "" {
		test.Fatal("取消新增后保留了同步口令")
	}
	press("id:app-settings-sync-add")
	save("https://other.example.test/data.enc", "second-test-secret")
	panel.WaitFor("id:app-settings-sync-switch-0", 5*time.Second)
	if !panel.Find("id:app-settings-sync-preview").Props.Disabled {
		test.Fatal("新增目标复用了首个目标的启用状态")
	}
	panel.ScrollIntoView("id:app-settings-sync-credential")
	panel.Type("id:app-settings-sync-credential", "unsaved-test-secret")
	press("id:app-settings-sync-switch-0")
	panel.WaitFor("id:app-settings-sync-switch-1", 5*time.Second)
	if panel.Find("id:app-settings-sync-preview").Props.Disabled {
		test.Fatal("切回后丢失了原目标的启用状态")
	}
	if panel.Find("id:app-settings-sync-credential").Text != "" || panel.Find("id:app-settings-sync-passphrase").Text != "" {
		test.Fatal("切回原目标时残留了另一目标的输入")
	}
	press("id:app-settings-sync-enabled")
	panel.WaitUntil(5*time.Second, func() bool {
		return !panel.Find("id:app-settings-sync-enabled").Props.Disabled && panel.Find("id:app-settings-sync-passphrase").Props.Disabled
	})
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 2 || vault.deletes != 0 || len(vault.values) != 2 {
		test.Fatal("切换目标时重复写入或删除了凭据")
	}
}

func TestApplicationSyncTargetSettingsUsesIsolatedCredentialVault(test *testing.T) {
	vault := &syncTestVault{}
	host := New(nil, noApplications, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	host.EnablePreferencePersistence()
	host.EnableSyncTargetSettings()
	host.syncCredentials = vault
	app := nsgotest.StartApp(test, func(owner *core.Scope) { host.start(test.Context(), owner) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.Type("id:launcher-query", "同步设置")
	panel.Key("enter")
	panel.WaitFor("id:app-settings-sync", 3*time.Second)
	panel.WaitUntil(5*time.Second, func() bool { return !panel.Find("id:app-settings-sync-save").Props.Disabled })
	panel.Type("id:app-settings-sync-endpoint", fixtureSyncTarget().Endpoint)
	panel.Type("id:app-settings-sync-username", fixtureSyncTarget().Username)
	panel.ScrollIntoView("id:app-settings-sync-credential")
	panel.Type("id:app-settings-sync-credential", "ui-test-access-secret")
	panel.ScrollIntoView("id:app-settings-sync-save")
	panel.Press("id:app-settings-sync-save")
	panel.WaitFor("id:app-settings-sync-credential-status", 5*time.Second)
	if panel.Find("id:app-settings-sync-credential-status").Text != "本机访问凭据已保存" {
		test.Fatal("formal target UI did not confirm local credential")
	}
	if panel.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("access secret left in UI")
	}
	panel.Press("id:app-settings-nav-general")
	panel.Press("id:app-settings-nav-sync")
	panel.WaitFor("id:app-settings-sync-credential-status", 2*time.Second)
	panel.ScrollIntoView("id:app-settings-sync-delete")
	panel.Press("id:app-settings-sync-delete")
	panel.WaitFor("id:app-settings-sync-delete-dialog", time.Second)
	panel.Press("id:app-settings-sync-delete-cancel")
	panel.Press("id:app-settings-sync-delete")
	panel.Press("id:app-settings-sync-delete-confirm")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:app-settings-sync-credential-status").Text == "目标已保存，但本机访问凭据不可用；请重新输入"
	})
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.writes != 1 || vault.deletes != 1 || len(vault.values) != 0 {
		test.Fatal("formal target UI did not save and explicitly delete from injected vault exactly once")
	}
}
