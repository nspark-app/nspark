package app

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const runnerTestID = "dev.fixture.runner"

// fakePluginSession 只提供正文挂载与生命周期信号，不执行任何脚本。
type fakePluginSession struct {
	node         core.Node
	done         chan struct{}
	once         sync.Once
	mu           sync.Mutex
	err          error
	entryUpdates []fakePluginEntryUpdate
}

type fakePluginEntryUpdate struct {
	code   string
	params map[string]string
	input  *pluginruntime.EntryInput
}

func newFakePluginSession(text string) *fakePluginSession {
	return newFakePluginSessionNode(core.Text{TestID: "fake-plugin", Content: text})
}

// newFakePluginSessionNode 允许用例注入可聚焦正文，验证宿主焦点交接与 Escape 路由。
func newFakePluginSessionNode(node core.Node) *fakePluginSession {
	return &fakePluginSession{node: node, done: make(chan struct{})}
}

func (f *fakePluginSession) Mount(*core.Scope) (core.Node, error) { return f.node, nil }
func (f *fakePluginSession) Close()                               { f.once.Do(func() { close(f.done) }) }
func (f *fakePluginSession) Done() <-chan struct{}                { return f.done }

func (f *fakePluginSession) State() pluginruntime.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return pluginruntime.State{Phase: pluginruntime.PhaseRunning, Err: f.err}
}

// UpdateEntry 记录宿主传入的单例入口更新，供窗口编排用例检查。
func (f *fakePluginSession) UpdateEntry(code string, params map[string]string, input *pluginruntime.EntryInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entryUpdates = append(f.entryUpdates, fakePluginEntryUpdate{
		code: code, params: maps.Clone(params), input: input,
	})
	return nil
}

// crash 模拟插件内部结束；关闭信号表示会话已不可用。
func (f *fakePluginSession) crash(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
	f.Close()
}

type runnerHarness struct {
	app       *nsgotest.App
	surface   *nsgotest.Surface
	panel     *mainPanel
	mode      *core.Signal[string]
	visible   *core.Signal[bool]
	runner    *pluginRunner
	sessions  chan pluginSession
	errors    chan error
	lastError *core.Signal[string]
}

// startRunnerHarness 复用生产主面板与正文切换，只把会话创建替换为假实现。
func startRunnerHarness(t *testing.T, recovery time.Duration, open pluginSessionOpener) *runnerHarness {
	t.Helper()
	return startRunnerHarnessWith(t, func() time.Duration { return recovery }, open)
}

// startRunnerHarnessWith 允许用例模拟设置页在运行期间更新恢复期。
func startRunnerHarnessWith(t *testing.T, recovery func() time.Duration, open pluginSessionOpener) *runnerHarness {
	t.Helper()
	return startRunnerHarnessMode(t, recovery, open, false)
}

// startNativeRunnerHarness 不注入可见信号，由真实主面板窗口驱动隐藏与恢复。
func startNativeRunnerHarness(t *testing.T, recovery time.Duration) *runnerHarness {
	t.Helper()
	return startRunnerHarnessMode(t, func() time.Duration { return recovery }, nil, true)
}

// startRunnerHarnessMode 组装生产主面板；nativeVisible 为真时使用真实窗口状态。
func startRunnerHarnessMode(
	t *testing.T, recovery func() time.Duration, open pluginSessionOpener, nativeVisible bool,
) *runnerHarness {
	t.Helper()
	h := &runnerHarness{sessions: make(chan pluginSession, 4), errors: make(chan error, 4)}
	if open == nil {
		open = func(ctx context.Context, _, _ string) (pluginSession, error) {
			select {
			case session := <-h.sessions:
				return session, nil
			case err := <-h.errors:
				return nil, err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.mode = core.NewSignal(cx, panelModeLauncher)
		h.visible = core.NewSignal(cx, true)
		h.lastError = core.NewSignal(cx, "")
		brand := core.MustParseSVG(brandSVG)
		var panel *mainPanel
		showSettings := func() { showPanelMode(panel, h.mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(panel, h.mode, panelModeLauncher) }
		index := search.NewIndex(nil)
		options := pluginRunnerOptions{
			Open: open,
			Lookup: func(id string) (catalog.Record, bool) {
				if id != runnerTestID {
					return catalog.Record{}, false
				}
				return pluginSearchRecord(t, runnerTestID, true), true
			},
			Mode: h.mode, Brand: brand, Recovery: recovery,
			OnError: func(message string) { h.lastError.Set(message) },
		}
		if !nativeVisible {
			options.Visible = func() bool { return h.visible.Get() }
		}
		h.runner = newPluginRunner(cx, options)
		panel = openLauncherPanel(cx, New(nil, noApplications, nil, nil, nil).panelContent(
			func() *search.Index { return index }, brand, h.mode, settingsview.Options{}, h.runner,
			showSettings, showLauncher, func() *mainPanel { return panel }, nil,
		))
		h.panel = panel
		if !nativeVisible {
			// 此分支显式模拟可见性与恢复时钟；推进时钟不能让真实前台轮询
			// 同时隐藏测试窗口。原生隐藏/恢复用例仍保留实际前台判断。
			panel.foreground = func() bool { return true }
		}
		h.runner.Bind(panel.view)
		panel.Focus()
	}, testDesktopEnvironment())
	h.surface = launcherPanel(t, h.app)
	return h
}

// open 在图线程发起真实正文切换入口，不等待后台会话创建。
func (h *runnerHarness) open(t *testing.T) {
	t.Helper()
	result := make(chan error, 1)
	h.app.Post(func() {
		result <- h.runner.Open(search.Entry{ID: "plugin:" + runnerTestID, Kind: search.Plugin})
	})
	h.app.Settle()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("pluginRunner.Open() error = %v", err)
		}
	default:
		t.Fatal("pluginRunner.Open() did not run")
	}
}

func (h *runnerHarness) openAndWait(t *testing.T) *fakePluginSession {
	t.Helper()
	session := newFakePluginSession("插件正文")
	h.sessions <- session
	h.open(t)
	h.surface.WaitFor("id:fake-plugin", 3*time.Second)
	return session
}

func TestPluginRunnerOpenRejectsNoUIEntry(t *testing.T) {
	h := startRunnerHarness(t, time.Minute, nil)
	record := pluginSearchRecord(t, runnerTestID, true)
	record.Manifest.Entries = []manifest.Entry{{
		Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone,
	}}
	entry := search.Entry{
		ID: pluginEntryID(runnerTestID, "quick"), Kind: search.Plugin, RunWithoutUI: true,
	}
	var err error
	h.app.Post(func() {
		h.runner.lookup = func(string) (catalog.Record, bool) { return record, true }
		err = h.runner.Open(entry)
	})
	h.app.Settle()
	if !errors.Is(err, errPluginNoUIUnavailable) {
		t.Fatalf("pluginRunner.Open(no-ui entry) error = %v", err)
	}
}

func TestPluginEntryDataRejectsMigrationEntry(t *testing.T) {
	t.Parallel()

	record := pluginSearchRecord(t, runnerTestID, true)
	record.Manifest.DataSchemaVersion = 1
	record.Manifest.DataMigrationEntry = "migrate"
	record.Manifest.Entries = []manifest.Entry{{Code: "migrate", Title: "数据迁移", Mode: manifest.EntryModeNone}}
	entry := search.Entry{ID: pluginEntryID(runnerTestID, "migrate"), Kind: search.Plugin, RunWithoutUI: true}
	if _, err := pluginEntryData(record, entry); !errors.Is(err, errPluginNotRunnable) {
		t.Fatalf("pluginEntryData(migration entry) error = %v, want %v", err, errPluginNotRunnable)
	}
}

func (h *runnerHarness) setVisible(t *testing.T, visible bool) {
	t.Helper()
	h.app.Post(func() { h.visible.Set(visible) })
	h.app.Settle()
}

// hide 关闭真实主面板并等待原生可见状态生效。
func (h *runnerHarness) hide(t *testing.T) {
	t.Helper()
	h.app.Post(h.panel.Hide)
	h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })
}

// show 重新显示主面板，与快捷键/托盘恢复共用 Focus 路径。
func (h *runnerHarness) show(t *testing.T) {
	t.Helper()
	h.app.Post(h.panel.Focus)
	h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
}

func requireSessionClosed(t *testing.T, session *fakePluginSession) {
	t.Helper()
	select {
	case <-session.Done():
	default:
		t.Fatal("plugin session was not closed")
	}
}

func TestPluginRunnerOpensEmbeddedAndEscapeExits(t *testing.T) {
	h := startRunnerHarness(t, 5*time.Minute, nil)
	session := h.openAndWait(t)
	if title := h.surface.Find("id:panel-content-title").Text; title != "时间工具" {
		t.Fatalf("content title = %q", title)
	}
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
	requireSessionClosed(t, session)
	if h.surface.Exists("id:fake-plugin") {
		t.Fatal("plugin body survived Escape")
	}
}

// TestPluginRunnerEscapeFromFocusedBody 验证焦点交给插件控件后，Esc 仍由宿主退出。
// TestPluginRunnerCloseIDClosesOnlyMatchingPlugin 验证卸载前只关闭目标插件会话。
func TestPluginRunnerCloseIDClosesOnlyMatchingPlugin(t *testing.T) {
	t.Parallel()
	h := startRunnerHarness(t, 0, nil)
	session := h.openAndWait(t)

	h.app.Post(func() { h.runner.CloseID("dev.fixture.other") })
	h.app.Settle()
	if !h.surface.Exists("id:fake-plugin") || h.mode.Get() != panelModePlugin {
		t.Fatal("CloseID for another plugin consumed the running session")
	}

	h.app.Post(func() { h.runner.CloseID(runnerTestID) })
	h.app.Settle()
	requireSessionClosed(t, session)
	h.surface.WaitForGone("id:fake-plugin", time.Second)
	h.surface.WaitFor("id:launcher-query", time.Second)
	if h.mode.Get() != panelModeLauncher {
		t.Fatalf("mode after CloseID = %q, want launcher", h.mode.Get())
	}
}

func TestPluginRunnerEscapeFromFocusedBody(t *testing.T) {
	h := startRunnerHarness(t, 5*time.Minute, nil)
	session := newFakePluginSessionNode(core.Input{TestID: "fake-plugin", Label: "插件输入", AutoFocus: true})
	h.sessions <- session
	h.open(t)
	h.surface.WaitFor("id:fake-plugin", 3*time.Second)
	h.app.WaitUntil(3*time.Second, func() bool { return h.surface.Find("id:fake-plugin").Focused })

	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
	requireSessionClosed(t, session)
}

func TestPluginRunnerOpenFailureStaysInContent(t *testing.T) {
	h := startRunnerHarness(t, 5*time.Minute, nil)
	h.errors <- errors.New("secret/path must not be shown")
	h.open(t)
	h.surface.WaitFor("id:plugin-runtime-error", 3*time.Second)
	visible := strings.Join(h.surface.Texts(), "\n")
	if !strings.Contains(visible, "插件启动失败") || !strings.Contains(visible, "NSP-PLUGIN-001") ||
		strings.Contains(visible, "secret/path") {
		t.Fatalf("failure content = %q", visible)
	}
	if got := h.lastError.Get(); !strings.Contains(got, "NSP-PLUGIN-001") {
		t.Fatalf("最近插件错误 = %q", got)
	}
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

func TestPluginRunnerCrashShowsFixedMessage(t *testing.T) {
	h := startRunnerHarness(t, 5*time.Minute, nil)
	session := h.openAndWait(t)
	session.crash(errors.New("script boom"))
	h.surface.WaitFor("id:plugin-runtime-error", 3*time.Second)
	visible := strings.Join(h.surface.Texts(), "\n")
	if !strings.Contains(visible, "插件运行出错") || !strings.Contains(visible, "NSP-PLUGIN-003") ||
		strings.Contains(visible, "script boom") {
		t.Fatalf("crash content = %q", visible)
	}
	if got := h.lastError.Get(); !strings.Contains(got, "NSP-PLUGIN-003") {
		t.Fatalf("最近插件错误 = %q", got)
	}
	// 普通脚本错误不终止宿主；用户仍可返回搜索。
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

func TestPluginRunnerOpenTimeout(t *testing.T) {
	h := startRunnerHarness(t, 5*time.Minute, nil)
	h.open(t)
	h.surface.WaitFor("id:plugin-runtime-loading", time.Second)
	h.app.Advance(pluginOpenTimeout + time.Second)
	h.surface.WaitFor("id:plugin-runtime-error", 3*time.Second)
	if visible := strings.Join(h.surface.Texts(), "\n"); !strings.Contains(visible, "插件启动超时") ||
		!strings.Contains(visible, "NSP-PLUGIN-002") {
		t.Fatalf("timeout content = %q", visible)
	}
	if !h.surface.WindowState().Visible {
		t.Fatal("合成加载超时时钟不应触发原生前台轮询隐藏窗口")
	}
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

func TestPluginRunnerStaleOpenCompletionIsClosed(t *testing.T) {
	// 该实现故意忽略取消，模拟读取晚于用户退出才返回的会话。
	late := make(chan pluginSession, 1)
	h := startRunnerHarness(t, 5*time.Minute, func(context.Context, string, string) (pluginSession, error) {
		return <-late, nil
	})
	h.open(t)
	h.surface.WaitFor("id:plugin-runtime-loading", time.Second)
	h.app.Post(h.runner.Exit)
	h.app.Settle()
	h.surface.WaitFor("id:launcher-query", time.Second)

	stale := newFakePluginSession("晚到正文")
	late <- stale
	h.app.WaitUntil(3*time.Second, func() bool {
		select {
		case <-stale.Done():
			return true
		default:
			return false
		}
	})
	if h.surface.Exists("id:fake-plugin") {
		t.Fatal("stale session reached the panel")
	}
}

func TestPluginRunnerRecoveryWindowKeepsAndExpires(t *testing.T) {
	const recovery = 2 * time.Minute
	h := startRunnerHarness(t, recovery, nil)
	session := h.openAndWait(t)

	h.setVisible(t, false)
	h.app.Advance(recovery / 2)
	h.surface.Find("id:fake-plugin")
	requireNotClosed(t, session)

	// 恢复期内重新显示会取消期限，不额外关闭会话。
	h.setVisible(t, true)
	h.app.Advance(recovery)
	h.surface.Find("id:fake-plugin")
	requireNotClosed(t, session)

	// 再次隐藏并超过期限后关闭会话并回到搜索。
	h.setVisible(t, false)
	h.app.Advance(recovery + time.Second)
	h.surface.WaitFor("id:launcher-query", time.Second)
	requireSessionClosed(t, session)
}

func TestPluginRunnerRecoveryZeroClosesOnHide(t *testing.T) {
	h := startRunnerHarness(t, 0, nil)
	session := h.openAndWait(t)
	h.setVisible(t, false)
	h.surface.WaitFor("id:launcher-query", time.Second)
	requireSessionClosed(t, session)
}

func TestPluginRunnerRecoveryUsesLatestSetting(t *testing.T) {
	current := 2 * time.Minute
	h := startRunnerHarnessWith(t, func() time.Duration { return current }, nil)
	session := h.openAndWait(t)

	// 设置页把恢复期改为 0 后，下一次隐藏立即关闭会话。
	h.app.Post(func() { current = 0 })
	h.app.Settle()
	h.setVisible(t, false)
	h.surface.WaitFor("id:launcher-query", time.Second)
	requireSessionClosed(t, session)
}

// TestPluginRunnerRecoverySettingChangeKeepsPendingDeadline 验证恢复期信号只影响下次隐藏，
// 改值不能取消已启动的期限，也不能把新的零值当成当前隐藏的立即退出请求。
func TestPluginRunnerRecoverySettingChangeKeepsPendingDeadline(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("本测试使用合成可见性与恢复时钟，不代替原生隐藏验证")
	}
	const recovery = 2 * time.Minute
	for _, tc := range []struct {
		name string
		next time.Duration
	}{
		{name: "改为更长", next: 5 * time.Minute},
		{name: "改为更短", next: time.Minute},
		{name: "改为立即关闭"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startRunnerHarness(t, recovery, nil)
			var saved *core.Signal[time.Duration]
			h.app.Post(func() {
				saved = core.NewSignal(h.panel.owner, recovery)
				h.runner.recovery = saved.Get
			})
			h.app.Settle()
			session := h.openAndWait(t)
			h.setVisible(t, false)
			h.app.Advance(recovery / 2)
			h.app.Post(func() { saved.Set(tc.next) })
			h.app.Settle()
			requireNotClosed(t, session)
			h.app.Advance(recovery/2 + time.Second)
			requireSessionClosed(t, session)

			// 下一次隐藏必须使用刚保存的值，而不是永久沿用旧期限。
			h.setVisible(t, true)
			nextSession := h.openAndWait(t)
			h.setVisible(t, false)
			if tc.next > 0 {
				h.app.Advance(tc.next / 2)
				requireNotClosed(t, nextSession)
				h.app.Advance(tc.next/2 + time.Second)
			}
			requireSessionClosed(t, nextSession)
		})
	}
}

// TestNativePluginRunnerRecoversAcrossRealHide 用真实窗口的隐藏/显示验证：
// 恢复期内重新显示保留同一正文；期限届满后关闭会话，下次显示回到搜索。
// 原生测试的 NSGo 时钟仍需显式推进，这里不宣称真实墙钟时长已验收。
func TestNativePluginRunnerRecoversAcrossRealHide(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口的隐藏与恢复")
	}
	const recovery = 500 * time.Millisecond
	h := startNativeRunnerHarness(t, recovery)
	session := h.openAndWait(t)

	// 恢复期内重新显示，不得因原生隐藏重建或关闭会话。
	h.hide(t)
	h.app.Advance(recovery / 5)
	h.show(t)
	h.surface.Find("id:fake-plugin")
	requireNotClosed(t, session)

	// 再次隐藏并超过恢复期，会话关闭；重新显示为启动器搜索。
	h.hide(t)
	h.app.Advance(recovery + time.Second)
	h.app.WaitUntil(3*time.Second, func() bool {
		select {
		case <-session.Done():
			return true
		default:
			return false
		}
	})
	h.show(t)
	h.surface.WaitFor("id:launcher-query", time.Second)
}

func requireNotClosed(t *testing.T, session *fakePluginSession) {
	t.Helper()
	select {
	case <-session.Done():
		t.Fatal("plugin session closed before its recovery window ended")
	default:
	}
}
