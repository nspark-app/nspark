package settings

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncprofile"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

type syncTargetTestRequest struct {
	ctx      context.Context
	target   syncprofile.Target
	secret   []byte
	borrowed []byte
	done     func(error)
}

type syncCredentialDeleteRequest struct {
	ctx  context.Context
	done func(error)
}

type syncTargetTestHarness struct {
	app       *nsgotest.App
	surface   *nsgotest.Surface
	state     *core.Signal[SyncTargetState]
	requests  chan syncTargetTestRequest
	deletions chan syncCredentialDeleteRequest
}

type githubSyncTestHarness struct {
	app              *nsgotest.App
	surface          *nsgotest.Surface
	state            *core.Signal[SyncTargetState]
	account          *core.Signal[*GitHubAccountState]
	login            func(context.Context, func(error))
	openURL          string
	target           syncprofile.Target
	configure        func(context.Context, syncprofile.Target, func(error))
	cancel           func()
	logout           func()
	createRepository func(context.Context, string, string, func(GitHubRepository, error))
}

func startGitHubSyncPage(test *testing.T) *githubSyncTestHarness {
	test.Helper()
	harness := &githubSyncTestHarness{}
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		harness.state = core.NewSignal(scope, SyncTargetState{})
		harness.account = core.NewSignal(scope, &GitHubAccountState{Available: true})
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{
				State: harness.state.Get,
				ConfigureGitHub: func(ctx context.Context, target syncprofile.Target, done func(error)) {
					harness.target = target
					harness.configure(ctx, target, done)
				},
				GitHub: GitHubAccountOptions{
					State: func() GitHubAccountState { return *harness.account.Get() },
					Login: func(ctx context.Context, done func(error)) { harness.login(ctx, done) },
					Cancel: func() {
						if harness.cancel != nil {
							harness.cancel()
						}
					},
					Logout: func() {
						if harness.logout != nil {
							harness.logout()
						}
					},
					OpenURL: func(value string) { harness.openURL = value },
					CreateRepository: func(ctx context.Context, name, description string, done func(GitHubRepository, error)) {
						if harness.createRepository != nil {
							harness.createRepository(ctx, name, description, done)
						}
					},
				},
			},
		}))
	}, testDesktopEnvironment())
	harness.surface = settingsTestSurface(test, harness.app)
	return harness
}

// 页面测试只捕获用户动作，不创建真实目标或读取用户凭据。
func startSyncTargetPage(test *testing.T, initial SyncTargetState) *syncTargetTestHarness {
	test.Helper()
	harness := &syncTargetTestHarness{
		requests: make(chan syncTargetTestRequest, 4), deletions: make(chan syncCredentialDeleteRequest, 4),
	}
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		harness.state = core.NewSignal(scope, initial)
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{
				State: harness.state.Get,
				Configure: func(ctx context.Context, target syncprofile.Target, secret []byte, done func(error)) {
					harness.requests <- syncTargetTestRequest{
						ctx: ctx, target: target, secret: bytes.Clone(secret), borrowed: secret, done: done,
					}
					state := harness.state.GetUntracked()
					state.Busy = true
					harness.state.Set(state)
				},
				RemoveCredential: func(ctx context.Context, done func(error)) {
					harness.deletions <- syncCredentialDeleteRequest{ctx: ctx, done: done}
					state := harness.state.GetUntracked()
					state.Busy = true
					harness.state.Set(state)
				},
			},
		}))
	}, testDesktopEnvironment())
	harness.surface = settingsTestSurface(test, harness.app)
	return harness
}

func (harness *syncTargetTestHarness) publish(state SyncTargetState) {
	harness.app.Post(func() { harness.state.Set(state) })
	harness.app.Settle()
}

func (harness *syncTargetTestHarness) enterSecret(secret string) {
	harness.surface.ScrollIntoView("id:app-settings-sync-credential")
	harness.surface.Type("id:app-settings-sync-credential", secret)
}

func (harness *syncTargetTestHarness) save() {
	harness.surface.ScrollIntoView("id:app-settings-sync-save")
	harness.surface.Press("id:app-settings-sync-save")
}

func (harness *syncTargetTestHarness) request(test *testing.T) syncTargetTestRequest {
	test.Helper()
	select {
	case request := <-harness.requests:
		if !bytes.Equal(request.borrowed, make([]byte, len(request.borrowed))) {
			test.Fatal("页面未清理交付后的凭据字节")
		}
		if harness.surface.Find("id:app-settings-sync-credential").Text != "" {
			test.Fatal("提交后仍保留访问凭据输入")
		}
		return request
	default:
		test.Fatal("未交付目标配置请求")
		return syncTargetTestRequest{}
	}
}

func (harness *syncTargetTestHarness) chooseGitHub() {
	harness.surface.ScrollIntoView("id:app-settings-sync-target-kind")
	harness.surface.Focus("id:app-settings-sync-target-kind")
	harness.surface.Key("down")
	harness.surface.Press("role:option /^GitHub 仓库$/")
}

func TestSyncTargetWebDAVFormMapsAndClearsSecret(test *testing.T) {
	harness := startSyncTargetPage(test, SyncTargetState{})
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc", Username: "test-user"}
	button := harness.surface.Find("id:app-settings-sync-save")
	if button.Style.Background != settingsColorsFor(false).text && button.Style.Background != settingsColorsFor(true).text {
		test.Fatal("主要操作按钮被普通控件底色覆盖，导致浅色文字不可读")
	}
	harness.surface.Type("id:app-settings-sync-endpoint", target.Endpoint)
	harness.surface.Type("id:app-settings-sync-username", target.Username)
	harness.enterSecret("test-only-secret")
	if !harness.surface.Find("id:app-settings-sync-credential").Input.Masked {
		test.Fatal("访问凭据输入未遮蔽")
	}
	harness.save()
	request := harness.request(test)
	defer clear(request.secret)
	if request.target != target || string(request.secret) != "test-only-secret" || request.ctx.Err() != nil {
		test.Fatal("WebDAV 字段或凭据映射错误")
	}
	if !harness.surface.Find("id:app-settings-sync-save").Props.Disabled {
		test.Fatal("保存期间允许重复提交")
	}
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true, CredentialReady: true})
		request.done(nil)
	})
	harness.app.Settle()
	if harness.surface.Exists("id:app-settings-sync-endpoint") || harness.surface.Exists("id:app-settings-sync-target-kind") {
		test.Fatal("固定目标仍允许编辑")
	}
	if !strings.Contains(harness.surface.Find("id:app-settings-sync-status").Text, "不会后台同步或上传") {
		test.Fatal("保存结果混同于同步完成")
	}
	if nsgotest.Target() != "" {
		harness.surface.Screenshot("sync-target/webdav-saved")
	}
	harness.enterSecret("replacement-test-secret")
	harness.save()
	replacement := harness.request(test)
	defer clear(replacement.secret)
	if replacement.target != target || string(replacement.secret) != "replacement-test-secret" {
		test.Fatal("更新凭据改变固定目标")
	}
}

func TestSyncPreviewHidesSecretRecordValues(test *testing.T) {
	for _, testCase := range []struct {
		name     string
		recordID string
		field    string
		want     string
	}{
		{name: "secret value", recordID: "secret:github-token", field: "value", want: "已隐藏"},
		{name: "credential field", recordID: "command:github", field: "credential", want: "已隐藏"},
		{name: "hotkey", recordID: syncPreferencesRecordID, field: hotkeyStorageKey, want: `"wt.exe"`},
		{name: "alias ID mentions key", recordID: "alias:keyboard", field: "alias", want: `"wt.exe"`},
		{name: "ordinary command", recordID: "command:open-terminal", field: "action", want: `"wt.exe"`},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			got := syncPreviewValueText(testCase.recordID, testCase.field, SyncPreviewValue{
				Present: true, Value: `"wt.exe"`,
			})
			if got != testCase.want {
				test.Fatalf("preview text = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestSyncPreviewProjectionDropsSecretsBeforePublishing(test *testing.T) {
	test.Parallel()
	key := syncmerge.ConflictKey{RecordID: "secret:one", Field: "value"}
	value := syncmerge.ValueState{Present: true, Value: []byte(`"private-test-value"`)}
	got := NewSyncPreviewValue(key, value)
	if !got.Present || got.Value != "" || syncPreviewValueText(key.RecordID, key.Field, got) != "已隐藏" {
		test.Fatal("秘密值未在状态发布前移除")
	}
	if string(value.Value) != `"private-test-value"` {
		test.Fatal("脱敏改变了原始冲突决议数据")
	}
	key.Record, key.Field = true, ""
	for _, item := range []struct {
		state syncmerge.ValueState
		want  string
	}{
		{syncmerge.ValueState{}, "无"},
		{syncmerge.ValueState{Present: true, Tombstone: true}, "已删除"},
		{value, "存在"},
	} {
		result := NewSyncPreviewValue(key, item.state)
		if result.Value != "" || syncPreviewValueText(key.RecordID, key.Field, result) != item.want {
			test.Errorf("记录状态显示错误，期望 %q", item.want)
		}
	}
	key = syncmerge.ConflictKey{RecordID: "command:one", Field: "action"}
	value.Value = []byte(`"` + strings.Repeat("例", 300) + `"`)
	text := syncPreviewValueText(key.RecordID, key.Field, NewSyncPreviewValue(key, value))
	if !strings.HasSuffix(text, "…") || !utf8.ValidString(text) || len(text) > 512+len("…") {
		test.Fatal("长文本截断破坏了中文字符或超出长度")
	}
}

func TestSyncPreviewRecordChangeRedaction(test *testing.T) {
	value := syncmerge.ValueState{Present: true, Value: []byte(`"private-test-value"`)}
	conflict := syncmerge.Conflict{
		Key:  syncmerge.ConflictKey{RecordID: "secret:one", Record: true},
		Base: value, Local: syncmerge.ValueState{Present: true, Tombstone: true}, Remote: value,
		Changes: []syncmerge.FieldChange{{Field: "value", Base: value, Remote: value}},
	}
	preview := NewSyncPreviewConflict(conflict)
	if len(preview.Changes) != 0 || preview.Base.Value != "" || preview.Remote.Value != "" {
		test.Fatal("秘密记录的删除冲突暴露了字段明细")
	}
	conflict.Key.RecordID = "command:one"
	conflict.Changes[0].Field = "credential"
	preview = NewSyncPreviewConflict(conflict)
	if len(preview.Changes) != 1 || preview.Changes[0].Base.Value != "" || preview.Changes[0].Remote.Value != "" {
		test.Fatal("敏感字段明细未在发布前脱敏")
	}
}

func TestSyncPreviewRecordChangeHasOneChoice(test *testing.T) {
	conflict := NewSyncPreviewConflict(syncmerge.Conflict{
		Key:  syncmerge.ConflictKey{RecordID: "plugin:dev.example.clock", Record: true},
		Base: syncmerge.ValueState{Present: true}, Local: syncmerge.ValueState{Present: true, Tombstone: true},
		Remote: syncmerge.ValueState{Present: true},
		Changes: []syncmerge.FieldChange{{
			Field: "enabled", Base: syncmerge.ValueState{Present: true, Value: []byte("true")},
			Remote: syncmerge.ValueState{Present: true, Value: []byte("false")},
		}},
	})
	conflicts := &SyncPreviewConflicts{Items: []SyncPreviewConflict{conflict}}
	harness := startSyncTargetPage(test, SyncTargetState{
		Configured: true, Enabled: true, CredentialReady: true, Target: syncprofile.Target{Kind: syncprofile.WebDAV},
		PreviewReady: true, PreviewConflicts: conflicts,
	})
	for _, selector := range []string{"text:已删除", "text:启用状态", "text:已启用", "text:已禁用", "id:app-settings-sync-conflict-choice-0"} {
		if !harness.surface.Exists(selector) {
			test.Errorf("删除冲突缺少 %s", selector)
		}
	}
	if harness.surface.Exists("id:app-settings-sync-conflict-choice-1") || syncPreviewChoicesComplete(conflicts) {
		test.Fatal("整条记录出现额外选择或预先选中了来源")
	}
}

func TestSyncPreviewShowsLocalChangeCounts(test *testing.T) {
	changes := SyncLocalChanges{
		Preferences: []string{appearanceStorageKey, hotkeyStorageKey},
		Commands:    SyncChangeCounts{Added: 2, Updated: 1},
		Secrets:     SyncChangeCounts{Removed: 3},
	}
	state := SyncTargetState{
		Configured: true, Enabled: true, CredentialReady: true, Target: syncprofile.Target{Kind: syncprofile.WebDAV},
		PreviewReady: true, PreviewConflicts: &SyncPreviewConflicts{LocalChanges: changes},
	}
	harness := startSyncTargetPage(test, state)
	for id, expected := range map[string]string{
		"preferences": "外观、呼出快捷键", "commands": "新增 2 项，修改 1 项，删除 0 项", "secrets": "删除 3 项",
	} {
		if text := harness.surface.Find("id:app-settings-sync-local-" + id).Text; !strings.Contains(text, expected) {
			test.Fatalf("本机变化摘要 %q 缺少 %q", text, expected)
		}
	}
	if harness.surface.Exists("id:app-settings-sync-local-aliases") {
		test.Fatal("未变化的别名不应出现")
	}
	state.PreviewConflicts = &SyncPreviewConflicts{LocalChanges: changes, Checking: true}
	harness.publish(state)
	if harness.surface.Exists("id:app-settings-sync-local-secrets") {
		test.Fatal("核对期间仍显示上次选择的摘要")
	}
}

func TestSyncPreviewPluginIntentAndApplyGate(test *testing.T) {
	conflicts := &SyncPreviewConflicts{PluginChanges: []SyncPluginChange{
		{ID: "dev.remote", CandidateVersion: "1.1.0"},
		{ID: "dev.enable", LocalVersion: "1.0.0", CandidateVersion: "1.0.0", Enabled: true},
		{ID: "dev.disable", LocalVersion: "2.0.0", CandidateVersion: "2.0.0"},
		{ID: "dev.removed", LocalVersion: "1.0.0"},
		{ID: "dev.version", LocalVersion: "1.0.0", CandidateVersion: "1.2.0"},
	}}
	harness := startSyncTargetPage(test, SyncTargetState{
		Configured: true, Enabled: true, CredentialReady: true, Target: syncprofile.Target{Kind: syncprofile.WebDAV},
		PreviewReady: true, PreviewConflicts: conflicts,
	})
	for index, want := range []string{"不会自动安装", "将启用本机", "将禁用本机", "不会自动卸载", "本机 v1.0.0，同步清单 v1.2.0"} {
		change := conflicts.PluginChanges[index]
		if text := harness.surface.Find("id:app-settings-sync-plugin-" + change.ID).Text; !strings.Contains(text, want) {
			test.Fatalf("插件预览缺少 %q：%q", want, text)
		}
	}
	if !harness.surface.Exists("id:app-settings-sync-plugin-blocked") || syncPreviewCanApply(conflicts) {
		test.Fatal("本机安装与候选不匹配时应停止提交")
	}
	if !syncPreviewCanApply(&SyncPreviewConflicts{PluginChanges: conflicts.PluginChanges[:3]}) ||
		syncPreviewCanApply(&SyncPreviewConflicts{Checking: true}) || syncPreviewCanApply(&SyncPreviewConflicts{Problem: "无效候选"}) {
		test.Fatal("仅同步清单和启用状态可继续，尚未完成核对或候选无效应阻止提交")
	}
}

func TestSyncPreviewKeepsPassphraseUntilConfirmedCommit(test *testing.T) {
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}
	var state *core.Signal[SyncTargetState]
	var previewPassphrase, commitPassphrase []byte
	var commitCalls int
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		state = core.NewSignal(scope, SyncTargetState{
			Target: target, Configured: true, Enabled: true, CredentialReady: true,
		})
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{
				State: state.Get,
				Preview: func(_ context.Context, passphrase []byte, done func(error)) {
					previewPassphrase = bytes.Clone(passphrase)
					current := state.GetUntracked()
					current.PreviewReady = true
					current.PreviewConflicts = &SyncPreviewConflicts{}
					state.Set(current)
					done(nil)
				},
				CommitPreview: func(_ context.Context, passphrase []byte, _ []SyncPreviewChoice, done func(error)) {
					commitCalls++
					commitPassphrase = bytes.Clone(passphrase)
					if commitCalls == 1 {
						done(errors.New("temporary commit failure"))
						return
					}
					current := state.GetUntracked()
					current.PreviewReady = false
					current.PreviewConflicts = nil
					state.Set(current)
					done(nil)
				},
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	surface.Type("id:app-settings-sync-passphrase", "test-sync-passphrase")
	surface.Press("id:app-settings-sync-preview")
	if string(previewPassphrase) != "test-sync-passphrase" {
		test.Fatal("preview did not receive the entered sync passphrase")
	}
	if got := surface.Find("id:app-settings-sync-passphrase").Text; got != "test-sync-passphrase" {
		test.Fatalf("passphrase input after preview = %q, want preserved input", got)
	}
	apply := surface.Find("id:app-settings-sync-apply")
	if apply.Props.Disabled || apply.Props.Label != "确认并同步" {
		test.Fatalf("confirmed-sync button disabled=%v label=%q", apply.Props.Disabled, apply.Props.Label)
	}
	surface.Press("id:app-settings-sync-apply")
	if commitCalls != 1 || string(commitPassphrase) != "test-sync-passphrase" {
		test.Fatal("confirmed sync did not receive the passphrase entered before preview")
	}
	if got := surface.Find("id:app-settings-sync-passphrase").Text; got != "test-sync-passphrase" {
		test.Fatalf("passphrase input after failed commit = %q, want preserved input", got)
	}
	surface.Press("id:app-settings-sync-apply")
	if commitCalls != 2 || string(commitPassphrase) != "test-sync-passphrase" {
		test.Fatal("retry did not reuse the passphrase entered before preview")
	}
	if got := surface.Find("id:app-settings-sync-passphrase").Text; got != "" {
		test.Fatalf("passphrase input after commit = %q, want cleared", got)
	}
	if !strings.Contains(surface.Find("id:app-settings-sync-status").Text, "同步结果已应用") {
		test.Fatal("successful synchronization result was not reported")
	}
	clear(previewPassphrase)
	clear(commitPassphrase)
}

func TestSyncTargetGitHubFormOmitsWebDAVFields(test *testing.T) {
	harness := startSyncTargetPage(test, SyncTargetState{})
	harness.surface.Type("id:app-settings-sync-endpoint", "https://dav.example.test/unused.enc")
	harness.surface.Type("id:app-settings-sync-username", "unused-user")
	harness.enterSecret("discarded-test-secret")
	harness.chooseGitHub()
	if harness.surface.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("切换目标后复用旧凭据输入")
	}
	harness.surface.Type("id:app-settings-sync-owner", "test-owner")
	harness.surface.Type("id:app-settings-sync-repository", "test-repository")
	harness.enterSecret("test-only-token")
	if nsgotest.Target() != "" {
		harness.surface.Screenshot("sync-target/github-form")
	}
	harness.save()
	request := harness.request(test)
	defer clear(request.secret)
	want := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "test-owner",
		Repository: "test-repository", Path: "nspark-sync.json",
	}
	if request.target != want || string(request.secret) != "test-only-token" {
		test.Fatal("GitHub 字段包含 WebDAV 旧值或默认地址错误")
	}
}

func TestSyncTargetGitHubDeviceLoginSelectsPrivateRepository(test *testing.T) {
	harness := startGitHubSyncPage(test)
	loginRequest := make(chan struct {
		ctx  context.Context
		done func(error)
	}, 1)
	harness.login = func(ctx context.Context, done func(error)) {
		loginRequest <- struct {
			ctx  context.Context
			done func(error)
		}{ctx: ctx, done: done}
	}
	configured := make(chan syncTargetTestRequest, 1)
	harness.configure = func(ctx context.Context, target syncprofile.Target, done func(error)) {
		configured <- syncTargetTestRequest{ctx: ctx, target: target, done: done}
	}
	harness.surface.Focus("id:app-settings-sync-target-kind")
	harness.surface.Key("down")
	harness.surface.Press("role:option /^GitHub 仓库$/")
	harness.surface.Press("id:app-settings-sync-github-login")
	request := <-loginRequest
	if request.ctx.Err() != nil {
		test.Fatal("GitHub login received an expired page context")
	}
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{
			Available: true, Busy: true,
			Prompt: &GitHubDevicePrompt{UserCode: "ABCD-EFGH", VerificationURL: "https://github.com/login/device"},
		})
	})
	harness.app.Settle()
	harness.surface.ScrollIntoView("id:app-settings-sync-github-code")
	if harness.surface.Find("id:app-settings-sync-github-code").Text != "请在浏览器中输入验证码：ABCD-EFGH" {
		test.Fatal("Device Flow code was not shown")
	}
	harness.surface.Press("id:app-settings-sync-github-open")
	if harness.openURL != "https://github.com/login/device" {
		test.Fatal("verification page was not opened")
	}
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{
			Available: true, Authenticated: true, Login: "alice",
			Repositories: []GitHubRepository{
				{Owner: "alice", Name: "first", FullName: "alice/first"},
				{Owner: "alice", Name: "sync", FullName: "alice/sync"},
			},
		})
	})
	harness.app.Settle()
	if harness.surface.Exists("id:app-settings-sync-owner") || !harness.surface.Exists("id:app-settings-sync-github-repository") {
		test.Fatal("GitHub login did not replace manual repository fields")
	}
	harness.surface.Focus("id:app-settings-sync-github-repository")
	harness.surface.Key("down")
	harness.surface.Press(`role:option /^alice\/sync$/`)
	harness.surface.Press("id:app-settings-sync-save")
	selectRequest := <-configured
	if selectRequest.target != (syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice", Repository: "sync", Path: "nspark-sync.json",
	}) {
		test.Fatalf("GitHub target = %+v", selectRequest.target)
	}
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: selectRequest.target, Configured: true, CredentialReady: true})
		selectRequest.done(nil)
	})
	harness.app.Settle()
	if !strings.Contains(harness.surface.Find("id:app-settings-sync-status").Text, "凭据存储中") {
		test.Fatal("saved GitHub token boundary was not communicated")
	}
}

func TestSyncTargetGitHubReauthShowsDeviceCodeAndCanCancel(test *testing.T) {
	target := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "sync", Path: "nspark-sync.json",
	}
	harness := startGitHubSyncPage(test)
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true, CredentialReady: true})
	})
	loginDone := make(chan func(error), 1)
	harness.login = func(_ context.Context, done func(error)) {
		loginDone <- done
		harness.account.Set(&GitHubAccountState{Available: true, Busy: true})
	}
	cancelCalls := 0
	harness.cancel = func() {
		cancelCalls++
		harness.account.Set(&GitHubAccountState{Available: true})
	}
	harness.app.Settle()
	harness.surface.Press("id:app-settings-sync-github-reauth")
	harness.app.Settle()
	if !harness.surface.Exists("id:app-settings-sync-github-cancel") {
		test.Fatal("cancellation was unavailable while requesting the device code")
	}
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{
			Available: true, Busy: true,
			Prompt: &GitHubDevicePrompt{UserCode: "WXYZ-1234", VerificationURL: "https://github.com/login/device"},
		})
	})
	harness.app.Settle()
	if got := harness.surface.Find("id:app-settings-sync-github-code").Text; got != "请在浏览器中输入验证码：WXYZ-1234" {
		test.Fatalf("reauthentication device code = %q", got)
	}
	harness.surface.Press("id:app-settings-sync-github-cancel")
	if cancelCalls != 1 {
		test.Fatalf("GitHub cancel calls = %d, want 1", cancelCalls)
	}
	select {
	case done := <-loginDone:
		harness.app.Post(func() { done(context.Canceled) })
		harness.app.Settle()
	default:
		test.Fatal("reauthentication did not start")
	}
}

func TestSyncTargetGitHubLogoutClearsAuthenticatedAccount(test *testing.T) {
	harness := startGitHubSyncPage(test)
	logoutCalls := 0
	harness.logout = func() {
		logoutCalls++
		harness.account.Set(&GitHubAccountState{Available: true})
	}
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{
			Available: true, Authenticated: true, Login: "alice",
			Repositories: []GitHubRepository{{Owner: "alice", Name: "sync", FullName: "alice/sync"}},
		})
	})
	harness.surface.Focus("id:app-settings-sync-target-kind")
	harness.surface.Key("down")
	harness.surface.Press("role:option /^GitHub 仓库$/")
	harness.app.Settle()
	harness.surface.Press("id:app-settings-sync-github-logout")
	harness.app.Settle()
	if logoutCalls != 1 {
		test.Fatalf("GitHub logout calls = %d, want 1", logoutCalls)
	}
	if harness.surface.Exists("id:app-settings-sync-github-user") {
		test.Fatal("GitHub account remains visible after logout")
	}
}

func TestSyncTargetGitHubReauthUpdatesConfiguredCredential(test *testing.T) {
	target := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "sync", Path: "nspark-sync.json",
	}
	harness := startGitHubSyncPage(test)
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true, CredentialReady: true})
	})
	loginCalls := 0
	harness.login = func(ctx context.Context, done func(error)) {
		loginCalls++
		if ctx.Err() != nil {
			test.Error("GitHub reauthentication received an expired page context")
		}
		done(nil)
	}
	configured := make(chan syncprofile.Target, 1)
	harness.configure = func(_ context.Context, configuredTarget syncprofile.Target, done func(error)) {
		configured <- configuredTarget
		done(nil)
	}
	harness.app.Settle()
	harness.surface.Press("id:app-settings-sync-github-reauth")
	if got := <-configured; got != target {
		test.Fatalf("reauthentication target = %+v, want %+v", got, target)
	}
	harness.app.Settle()
	if loginCalls != 1 {
		test.Fatalf("GitHub login calls = %d, want 1", loginCalls)
	}
	if !strings.Contains(harness.surface.Find("id:app-settings-sync-status").Text, "访问令牌已更新") {
		test.Fatal("GitHub reauthentication did not report the updated credential")
	}
}

func TestSyncTargetGitHubCreateFailureDoesNotClaimUncertain(test *testing.T) {
	harness := startGitHubSyncPage(test)
	harness.createRepository = func(_ context.Context, _, _ string, done func(GitHubRepository, error)) {
		done(GitHubRepository{}, errors.New("GitHub rejected repository request"))
	}
	harness.surface.Focus("id:app-settings-sync-target-kind")
	harness.surface.Key("down")
	harness.surface.Press("role:option /^GitHub 仓库$/")
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{Available: true, Authenticated: true, Login: "alice"})
	})
	harness.app.Settle()
	harness.surface.ScrollIntoView("id:app-settings-sync-github-create")
	harness.surface.Press("id:app-settings-sync-github-create")
	status := harness.surface.Find("id:app-settings-sync-status").Text
	if strings.Contains(status, "无法确认") || !strings.Contains(status, "创建失败") {
		test.Fatalf("GitHub 仓库创建错误状态 = %q", status)
	}
}

func TestSyncTargetGitHubCreateSurvivesBusyStateUpdate(test *testing.T) {
	harness := startGitHubSyncPage(test)
	cancelCalls := 0
	harness.cancel = func() { cancelCalls++ }
	harness.createRepository = func(_ context.Context, _, _ string, done func(GitHubRepository, error)) {
		harness.app.Post(func() {
			existing := GitHubRepository{Owner: "alice", Name: "existing", FullName: "alice/existing"}
			created := GitHubRepository{Owner: "alice", Name: "new-sync", FullName: "alice/new-sync"}
			harness.account.Set(&GitHubAccountState{
				Available: true, Authenticated: true, Login: "alice", Busy: true, Repositories: []GitHubRepository{existing},
			})
			harness.account.Set(&GitHubAccountState{
				Available: true, Authenticated: true, Login: "alice", Repositories: []GitHubRepository{created, existing},
			})
			done(created, nil)
		})
	}
	harness.surface.Focus("id:app-settings-sync-target-kind")
	harness.surface.Key("down")
	harness.surface.Press("role:option /^GitHub 仓库$/")
	harness.app.Post(func() {
		harness.account.Set(&GitHubAccountState{
			Available: true, Authenticated: true, Login: "alice",
			Repositories: []GitHubRepository{{Owner: "alice", Name: "existing", FullName: "alice/existing"}},
		})
	})
	harness.app.Settle()
	harness.surface.ScrollIntoView("id:app-settings-sync-github-create")
	harness.surface.Press("id:app-settings-sync-github-create")
	harness.app.Settle()
	if cancelCalls != 0 {
		test.Fatalf("GitHub state update invoked page cleanup %d times", cancelCalls)
	}
	if status := harness.surface.Find("id:app-settings-sync-status").Text; !strings.Contains(status, "私有仓库已创建并选中") {
		test.Fatalf("repository creation status = %q", status)
	}
	if repository := harness.surface.Find("id:app-settings-sync-github-repository-value").Text; repository != "alice/new-sync" {
		test.Fatalf("selected repository = %q", repository)
	}
}

func TestSyncTargetStateUpdatesPreserveEditingNodes(test *testing.T) {
	harness := startSyncTargetPage(test, SyncTargetState{})
	harness.surface.Type("id:app-settings-sync-endpoint", "https://dav.example.test/in-progress")
	endpointID := harness.surface.Find("id:app-settings-sync-endpoint").ID
	harness.enterSecret("editing-test-secret")
	credentialID := harness.surface.Find("id:app-settings-sync-credential").ID
	rootID := harness.surface.Find("id:app-settings-sync").ID
	harness.publish(SyncTargetState{Problem: "本机状态已刷新"})
	field := harness.surface.Find("id:app-settings-sync-credential")
	if field.ID != credentialID || !field.Focused || field.Text != "editing-test-secret" ||
		harness.surface.Find("id:app-settings-sync-endpoint").ID != endpointID ||
		harness.surface.Find("id:app-settings-sync").ID != rootID {
		test.Fatal("后台状态更新重建输入或丢失编辑焦点")
	}
	harness.publish(SyncTargetState{Busy: true})
	if !harness.surface.Find("id:app-settings-sync-credential").Props.Disabled ||
		!harness.surface.Find("id:app-settings-sync-save").Props.Disabled {
		test.Fatal("忙碌期间仍允许输入或保存")
	}
	harness.publish(SyncTargetState{Unavailable: true, Problem: "目标不可用"})
	if harness.surface.Exists("id:app-settings-sync-endpoint") ||
		!harness.surface.Find("id:app-settings-sync-save").Props.Disabled {
		test.Fatal("不可用目标仍允许修改")
	}
}

func TestSyncTargetValidationAndFailureNeverExposeSecret(test *testing.T) {
	harness := startSyncTargetPage(test, SyncTargetState{})
	harness.save()
	if harness.surface.Find("id:app-settings-sync-status").Text != "请输入访问密码或令牌" {
		test.Fatal("缺少凭据未提示")
	}
	harness.surface.Type("id:app-settings-sync-endpoint", "http://dav.example.test/invalid")
	harness.enterSecret("invalid-target-test-secret")
	harness.save()
	if len(harness.requests) != 0 || harness.surface.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("无效目标已提交或仍保留秘密")
	}
	harness.surface.ScrollIntoView("id:app-settings-sync-endpoint")
	harness.surface.Clear("id:app-settings-sync-endpoint")
	harness.surface.Type("id:app-settings-sync-endpoint", "https://dav.example.test/sync.enc")
	harness.enterSecret(strings.Repeat("密", 900))
	harness.save()
	if len(harness.requests) != 0 || !strings.Contains(harness.surface.Find("id:app-settings-sync-status").Text, "2560") {
		test.Fatal("未按字节限制 Unicode 凭据")
	}
	harness.enterSecret("private-test-secret")
	harness.save()
	request := harness.request(test)
	defer clear(request.secret)
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{})
		request.done(errors.New("private-test-secret backend details"))
	})
	harness.app.Settle()
	message := harness.surface.Find("id:app-settings-sync-status")
	if message.Props.Role != core.RoleAlert || strings.Contains(message.Text, "private-test-secret") ||
		!strings.Contains(message.Text, "操作未完成") {
		test.Fatal("保存失败泄露原始错误或未标记失败")
	}
}

func (harness *syncTargetTestHarness) openDelete() {
	harness.surface.ScrollIntoView("id:app-settings-sync-delete")
	harness.surface.Press("id:app-settings-sync-delete")
	harness.surface.WaitFor("id:app-settings-sync-delete-dialog", time.Second)
}

func (harness *syncTargetTestHarness) deleteRequest(test *testing.T) syncCredentialDeleteRequest {
	test.Helper()
	select {
	case request := <-harness.deletions:
		return request
	default:
		test.Fatal("未交付删除请求")
		return syncCredentialDeleteRequest{}
	}
}

func TestSyncTargetCredentialDeletionRequiresConfirmation(test *testing.T) {
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}
	initial := SyncTargetState{Target: target, Configured: true, CredentialReady: true}
	harness := startSyncTargetPage(test, initial)
	harness.enterSecret("discarded-test-input")
	harness.openDelete()
	if len(harness.deletions) != 0 {
		test.Fatal("未确认就删除凭据")
	}
	if !harness.surface.Find("id:app-settings-sync-delete-cancel").Focused {
		test.Fatal("删除确认默认焦点不在取消按钮")
	}
	harness.surface.Press("id:app-settings-sync-delete-cancel")
	harness.surface.WaitForGone("id:app-settings-sync-delete-dialog", time.Second)
	if harness.surface.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("删除确认保留了未提交的凭据输入")
	}
	harness.openDelete()
	harness.surface.Key("escape")
	harness.surface.WaitForGone("id:app-settings-sync-delete-dialog", time.Second)
	if len(harness.deletions) != 0 {
		test.Fatal("取消确认触发凭据删除")
	}
	harness.openDelete()
	if nsgotest.Target() != "" {
		harness.surface.Screenshot("sync-target/delete-confirm")
	}
	harness.surface.Press("id:app-settings-sync-delete-confirm")
	request := harness.deleteRequest(test)
	if request.ctx.Err() != nil || !harness.surface.Find("id:app-settings-sync-delete").Props.Disabled ||
		!harness.surface.Find("id:app-settings-sync-save").Props.Disabled {
		test.Fatal("删除任务上下文或并发操作门禁错误")
	}
	if harness.surface.Find("id:app-settings-sync-credential-status").Text != "本机访问凭据已保存" {
		test.Fatal("后台确认前乐观报告删除成功")
	}
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true})
		request.done(nil)
	})
	harness.app.Settle()
	if message := harness.surface.Find("id:app-settings-sync-status").Text; !strings.Contains(message, "已删除") || !strings.Contains(message, "恢复记录和远端数据保留") {
		test.Fatal("删除结果未说明保留的数据边界")
	}
	if harness.surface.Exists("id:app-settings-sync-endpoint") ||
		harness.surface.Find("id:app-settings-sync-save").Props.Disabled {
		test.Fatal("删除凭据解锁了固定目标或阻止重新输入凭据")
	}
}

func TestSyncTargetGitHubLogoutRemovesLocalCredentialOnlyAfterConfirmation(test *testing.T) {
	target := syncprofile.Target{
		Kind: syncprofile.GitHub, Endpoint: "https://api.github.com", Owner: "alice",
		Repository: "sync", Path: "nspark-sync.json",
	}
	harness := startSyncTargetPage(test, SyncTargetState{Target: target, Configured: true, CredentialReady: true})
	harness.surface.ScrollIntoView("id:app-settings-sync-delete")
	if got := harness.surface.Find("id:app-settings-sync-delete").Props.Label; got != "退出 GitHub 登录" {
		test.Fatalf("GitHub credential action = %q", got)
	}
	harness.openDelete()
	if len(harness.deletions) != 0 {
		test.Fatal("GitHub token was removed before confirmation")
	}
	harness.surface.Press("id:app-settings-sync-delete-confirm")
	request := harness.deleteRequest(test)
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true})
		request.done(nil)
	})
	harness.app.Settle()
	message := harness.surface.Find("id:app-settings-sync-status").Text
	if !strings.Contains(message, "已退出 GitHub 登录") || !strings.Contains(message, "GitHub 设置中撤销") ||
		!strings.Contains(message, "远端数据保留") {
		test.Fatalf("GitHub logout status = %q", message)
	}
}

func TestSyncTargetPassphraseRotationDialog(test *testing.T) {
	initial := SyncTargetState{Configured: true, Enabled: true, CredentialReady: true,
		Target: syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}}
	var state *core.Signal[SyncTargetState]
	var current, next []byte
	var operation context.Context
	var finish func(error)
	calls := 0
	const oldValue, newValue = "old-passphrase", "  new-passphrase  "
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		state = core.NewSignal(scope, initial)
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{State: state.Get, RotatePassphrase: func(ctx context.Context, oldBytes, newBytes []byte, done func(error)) {
				if string(oldBytes) != oldValue || string(newBytes) != newValue {
					test.Error("页面改写了原始口令")
				}
				calls++
				current, next, operation, finish = oldBytes, newBytes, ctx, done
				busy := initial
				busy.Busy = true
				state.Set(busy)
			}},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	const button = "id:app-settings-sync-rotate"
	const dialog = button + "-dialog"
	const submit = button + "-confirm-button"
	open := func() {
		surface.ScrollIntoView(button)
		surface.Press(button)
		surface.WaitFor(dialog, time.Second)
		for _, field := range []string{"-current", "-next", "-confirm"} {
			if surface.Find(button+field).Text != "" {
				test.Fatal("重新打开弹窗后保留了口令")
			}
		}
	}
	for _, blocked := range []SyncTargetState{
		{Configured: true, Enabled: true}, {Configured: true, CredentialReady: true},
		{Configured: true, CredentialReady: true, Enabled: true, RecoveryRequired: true},
		{Configured: true, CredentialReady: true, Enabled: true, PreviewReady: true},
	} {
		blocked.Target = initial.Target
		app.Post(func() { state.Set(blocked) })
		app.Settle()
		if !surface.Find(button).Props.Disabled {
			test.Fatal("不可操作的目标允许更换口令")
		}
	}
	app.Post(func() { state.Set(initial) })
	app.Settle()
	surface.ScrollIntoView("id:app-settings-sync-passphrase")
	surface.Type("id:app-settings-sync-passphrase", oldValue)
	open()
	surface.Type(button+"-current", oldValue)
	surface.Press(button + "-cancel")
	surface.WaitForGone(dialog, time.Second)
	open()
	surface.Type(button+"-next", newValue)
	surface.Key("escape")
	surface.WaitForGone(dialog, time.Second)
	open()
	surface.Press(submit)
	if message := surface.Find(button + "-error"); message.Props.Role != core.RoleAlert || !strings.Contains(message.Text, "8 个字符") {
		test.Fatal("弹窗未提示口令长度要求")
	}
	surface.Type(button+"-current", oldValue)
	surface.Type(button+"-next", newValue)
	surface.Press(submit)
	if calls != 0 || !strings.Contains(surface.Find(button+"-error").Text, "不一致") {
		test.Fatal("新口令未确认就执行换钥")
	}
	surface.Type(button+"-confirm", newValue)
	surface.Press(submit)
	surface.WaitForGone(dialog, time.Second)
	if calls != 1 || !surface.Find(button).Props.Disabled || surface.Find("id:app-settings-sync-passphrase").Text != "" ||
		!bytes.Equal(current, make([]byte, len(oldValue))) || !bytes.Equal(next, make([]byte, len(newValue))) {
		test.Fatal("提交后允许重复操作或未清理口令")
	}
	app.Post(func() { state.Set(initial); finish(nil) })
	app.Settle()
	if !strings.Contains(surface.Find("id:app-settings-sync-status").Text, "已更换") {
		test.Fatal("未显示换钥结果")
	}
	open()
	surface.Type(button+"-current", oldValue)
	surface.Type(button+"-next", newValue)
	surface.Type(button+"-confirm", newValue)
	surface.Press(submit)
	surface.Press("id:app-settings-nav-general")
	if calls != 2 || !errors.Is(operation.Err(), context.Canceled) {
		test.Fatal("离页没有取消换钥任务")
	}
	surface.Press("id:app-settings-nav-sync")
	app.Post(func() { state.Set(initial); finish(syncflow.ErrRotationUncertain) })
	app.Settle()
	if surface.Exists("id:app-settings-sync-status") {
		test.Fatal("旧页面的回调覆盖了新页面")
	}
}

func TestSyncTargetCredentialDeletionFailureAndLateResult(test *testing.T) {
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}
	initial := SyncTargetState{Target: target, Configured: true, CredentialReady: true}
	harness := startSyncTargetPage(test, initial)
	harness.openDelete()
	harness.surface.Press("id:app-settings-sync-delete-confirm")
	request := harness.deleteRequest(test)
	harness.app.Post(func() {
		harness.state.Set(initial)
		request.done(errors.New("private-delete-details"))
	})
	harness.app.Settle()
	message := harness.surface.Find("id:app-settings-sync-status")
	if message.Props.Role != core.RoleAlert || strings.Contains(message.Text, "private-delete-details") {
		test.Fatal("删除失败泄露细节或未显示失败")
	}
	harness.openDelete()
	harness.publish(SyncTargetState{Target: target, Configured: true, Unavailable: true})
	if !harness.surface.Find("id:app-settings-sync-delete-confirm").Props.Disabled {
		test.Fatal("目标不可用后仍允许确认删除")
	}
	harness.surface.Press("id:app-settings-sync-delete-cancel")
	harness.publish(initial)
	harness.openDelete()
	harness.surface.Press("id:app-settings-sync-delete-confirm")
	late := harness.deleteRequest(test)
	harness.surface.Press("id:app-settings-nav-general")
	if !errors.Is(late.ctx.Err(), context.Canceled) {
		test.Fatal("离页未取消删除请求")
	}
	harness.surface.Press("id:app-settings-nav-sync")
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true})
		late.done(nil)
	})
	harness.app.Settle()
	if harness.surface.Exists("id:app-settings-sync-status") {
		test.Fatal("旧页删除回调污染新页面")
	}
}

func TestSyncTargetLeavingPageCancelsAndIgnoresLateResult(test *testing.T) {
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}
	harness := startSyncTargetPage(test, SyncTargetState{Target: target, Configured: true})
	harness.enterSecret("page-test-secret")
	harness.save()
	request := harness.request(test)
	defer clear(request.secret)
	harness.surface.Press("id:app-settings-nav-general")
	if !errors.Is(request.ctx.Err(), context.Canceled) {
		test.Fatal("离页未取消请求")
	}
	harness.surface.Press("id:app-settings-nav-sync")
	harness.app.Post(func() {
		harness.state.Set(SyncTargetState{Target: target, Configured: true, CredentialReady: true})
		request.done(errors.New("late private details"))
	})
	harness.app.Settle()
	if harness.surface.Exists("id:app-settings-sync-status") ||
		harness.surface.Find("id:app-settings-sync-credential").Text != "" {
		test.Fatal("旧页回调污染新页面或恢复秘密输入")
	}
	if harness.surface.Find("id:app-settings-sync-credential-status").Text != "本机访问凭据已保存" {
		test.Fatal("未显示宿主实际确认的凭据状态")
	}
}

func TestSyncRecoveryObservationTextKeepsRecoveryBoundary(test *testing.T) {
	for _, testCase := range []struct {
		name        string
		observation SyncRecoveryObservation
		want        string
	}{
		{name: "uninspected", observation: SyncRecoveryUninspected, want: "存在未完成的同步恢复"},
		{name: "missing", observation: SyncRecoveryRemoteMissing, want: "远端对象缺失"},
		{name: "different", observation: SyncRecoveryRemoteDifferent, want: "远端内容与候选不同"},
		{name: "candidate", observation: SyncRecoveryRemoteCandidate, want: "远端仍等于待应用候选"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			text := syncRecoveryObservationText(testCase.observation)
			if !strings.Contains(text, testCase.want) || strings.Contains(text, "已应用") {
				test.Fatalf("recovery text = %q", text)
			}
		})
	}
}

func TestSyncTargetErrorPrioritizesRecovery(test *testing.T) {
	for _, scenario := range []struct {
		err  error
		want string
	}{
		{errors.Join(syncflow.ErrRecoveryRequired, context.Canceled), "恢复核对"},
		{errors.Join(syncflow.ErrCommitUncertain, syncremote.ErrUnavailable), "恢复核对"},
		{errors.Join(syncflow.ErrRotationUncertain, syncflow.ErrCommitUncertain, context.Canceled), "重试更换"},
		{errors.Join(syncflow.ErrRecoveryRequired, ErrSyncPluginApply), "恢复核对"},
		{errors.Join(syncflow.ErrStageNotSaved, context.Canceled), "重新预览"},
		{syncproto.ErrInvalidPassphrase, "1024 字节"},
		{syncproto.ErrAuthentication, "口令不正确或加密数据已损坏"},
		{syncremote.ErrUnauthorized, "账户权限"},
		{syncremote.ErrRateLimited, "限流"},
		{syncremote.ErrUnavailable, "网络"},
		{syncflow.ErrRemoteMissing, "远端文件已丢失"},
		{syncflow.ErrUnresolved, "每个同步冲突"},
		{syncflow.ErrInvalidResolution, "有效的同步配置"},
		{syncdata.ErrDataUnavailable, "本机自定义数据"},
		{ErrSyncPluginApply, "插件"},
		{context.DeadlineExceeded, "超时"},
	} {
		message := SyncTargetError(errors.Join(scenario.err, errors.New("private backend details")))
		if !strings.Contains(message, scenario.want) || strings.Contains(message, "private") {
			test.Errorf("%v 显示 %q，期望包含 %q", scenario.err, message, scenario.want)
		}
	}
}

func TestSyncTargetErrorIdentifiesRateLimit(test *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-GitHub-Request-Id", "AB12:CD34-56")
		writer.Header().Set("X-RateLimit-Remaining", "0")
		writer.WriteHeader(http.StatusForbidden)
	}))
	test.Cleanup(server.Close)

	remote, err := syncremote.NewGitHubFile(server.URL, "owner", "repo", "sync.json", "test-token-do-not-log", server.Client())
	if err != nil {
		test.Fatal(err)
	}
	_, err = remote.Read(test.Context())
	message := SyncTargetError(err)
	if !strings.Contains(message, "限流") || !strings.Contains(message, "HTTP 403") ||
		!strings.Contains(message, "AB12:CD34-56") {
		test.Fatalf("rate limit message = %q", message)
	}
}

func TestSyncTargetErrorShowsSafeGitHubDiagnostics(test *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-GitHub-Request-Id", "AB12:CD34-56")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(writer, "private response body")
	}))
	test.Cleanup(server.Close)

	remote, err := syncremote.NewGitHubFile(server.URL, "owner", "repo", "sync.json", "test-token-do-not-log", server.Client())
	if err != nil {
		test.Fatal(err)
	}
	_, err = remote.Read(test.Context())
	message := SyncTargetError(err)
	if !strings.Contains(message, "HTTP 403") || !strings.Contains(message, "AB12:CD34-56") ||
		strings.Contains(message, "private response body") || strings.Contains(message, "test-token-do-not-log") {
		test.Fatalf("sync target message = %q", message)
	}
}

func TestSyncRecoveryInspectionIsReadOnlyAndBlocksPreview(test *testing.T) {
	target := syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"}
	var state *core.Signal[SyncTargetState]
	var received []byte
	previews := 0
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		state = core.NewSignal(scope, SyncTargetState{
			Target: target, Configured: true, Enabled: true, CredentialReady: true, RecoveryRequired: true,
		})
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{
				State:   state.Get,
				Preview: func(context.Context, []byte, func(error)) { previews++ },
				InspectRecovery: func(_ context.Context, passphrase, remote []byte, done func(SyncRecoveryObservation, error)) {
					if string(remote) != "remote-passphrase" {
						test.Error("核对未收到独立的远端口令")
					}
					received = bytes.Clone(passphrase)
					current := state.GetUntracked()
					current.RecoveryObserved = SyncRecoveryRemoteCandidate
					state.Set(current)
					done(SyncRecoveryRemoteCandidate, nil)
				},
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	if surface.Find("id:app-settings-sync-recovery-status").Text != syncRecoveryObservationText(SyncRecoveryUninspected) {
		test.Fatal("recovery status did not explain that inspection is pending")
	}
	surface.ScrollIntoView("id:app-settings-sync-passphrase")
	surface.Type("id:app-settings-sync-passphrase", "sync-test-passphrase")
	if !surface.Find("id:app-settings-sync-preview").Props.Disabled ||
		surface.Find("id:app-settings-sync-recovery-inspect").Props.Disabled {
		passphrase := surface.Find("id:app-settings-sync-passphrase")
		test.Fatalf("recovery buttons have wrong disabled state: preview=%v inspect=%v input_disabled=%v input_focused=%v input_text=%q",
			surface.Find("id:app-settings-sync-preview").Props.Disabled,
			surface.Find("id:app-settings-sync-recovery-inspect").Props.Disabled,
			passphrase.Props.Disabled, passphrase.Focused, passphrase.Text)
	}
	surface.Type("id:app-settings-sync-recovery-remote", "remote-passphrase")
	surface.Press("id:app-settings-sync-recovery-inspect")
	if string(received) != "sync-test-passphrase" || surface.Find("id:app-settings-sync-passphrase").Text != "" {
		test.Fatal("inspection did not receive a transient passphrase or clear the input")
	}
	clear(received)
	surface.WaitUntil(time.Second, func() bool {
		return surface.Find("id:app-settings-sync-recovery-status").Text == syncRecoveryObservationText(SyncRecoveryRemoteCandidate)
	})
	if previews != 0 {
		test.Fatal("read-only recovery inspection started a sync preview")
	}
}

func TestSyncRecoveryDiscardRequiresInspectionAndConfirmation(test *testing.T) {
	initial := SyncTargetState{Configured: true, Enabled: true, CredentialReady: true, RecoveryRequired: true,
		Target:           syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"},
		RecoveryObserved: SyncRecoveryRemoteDifferent}
	var state *core.Signal[SyncTargetState]
	var borrowed, remoteBorrowed []byte
	requests := 0
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		state = core.NewSignal(scope, initial)
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{State: state.Get, DiscardRecovery: func(_ context.Context, value, remote []byte, done func(error)) {
				requests++
				borrowed, remoteBorrowed = value, remote
				if string(value) != "test-passphrase" || string(remote) != "remote-passphrase" {
					test.Error("未传递核对口令")
				}
				current := initial
				current.RecoveryRequired = false
				state.Set(current)
				done(nil)
			}},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	const discard = "id:app-settings-sync-recovery-discard"
	const input = "id:app-settings-sync-passphrase"
	if surface.Exists(discard) {
		test.Fatal("仅凭远端不同就允许放弃已确认的候选")
	}
	app.Post(func() {
		current := initial
		current.CanDiscardRecovery = true
		state.Set(current)
	})
	app.Settle()
	if !surface.Find(discard).Props.Disabled {
		test.Fatal("没有重新输入口令就可放弃候选")
	}
	surface.ScrollIntoView(input)
	surface.Type(input, "test-passphrase")
	surface.Type("id:app-settings-sync-recovery-remote", "remote-passphrase")
	surface.Press(discard)
	surface.WaitFor(discard+"-dialog", time.Second)
	surface.Key("escape")
	surface.WaitForGone(discard+"-dialog", time.Second)
	if requests != 0 {
		test.Fatal("取消触发了放弃操作")
	}
	surface.Press(discard)
	surface.Press(discard + "-confirm")
	if requests != 1 || surface.Exists(discard) || surface.Find(input).Text != "" || !bytes.Equal(borrowed, make([]byte, len("test-passphrase"))) ||
		!bytes.Equal(remoteBorrowed, make([]byte, len("remote-passphrase"))) {
		test.Fatal("放弃未确认候选后操作状态或口令清理异常")
	}
}

func TestSyncRecoveryApplyRequiresCandidateAndUsesTransientPassphrase(test *testing.T) {
	t := test
	stateValue := SyncTargetState{
		Target:     syncprofile.Target{Kind: syncprofile.WebDAV, Endpoint: "https://dav.example.test/sync.enc"},
		Configured: true, Enabled: true, CredentialReady: true, RecoveryRequired: true,
		RecoveryObserved: SyncRecoveryRemoteCandidate,
	}
	var state *core.Signal[SyncTargetState]
	var received []byte
	applications := 0
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		state = core.NewSignal(scope, stateValue)
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionSync),
			SyncTarget: SyncTargetOptions{
				State: state.Get,
				ApplyRecovery: func(_ context.Context, passphrase []byte, done func(error)) {
					applications++
					received = bytes.Clone(passphrase)
					current := state.GetUntracked()
					current.RecoveryRequired = false
					state.Set(current)
					done(nil)
				},
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	surface.ScrollIntoView("id:app-settings-sync-passphrase")
	surface.Type("id:app-settings-sync-passphrase", "sync-test-passphrase")
	if surface.Find("id:app-settings-sync-recovery-apply").Props.Disabled {
		t.Fatal("confirmed recovery candidate should be actionable")
	}
	surface.Press("id:app-settings-sync-recovery-apply")
	defer clear(received)
	if applications != 1 || string(received) != "sync-test-passphrase" ||
		surface.Find("id:app-settings-sync-passphrase").Text != "" {
		t.Fatal("recovery did not use and clear the transient passphrase")
	}
	if surface.Find("id:app-settings-sync-status").Text != "已提交配置已恢复到本机；恢复基线已确认" {
		t.Fatal("successful recovery did not report completion")
	}
}
