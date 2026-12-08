package app

import (
	"context"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// detachHarness 用假会话驱动正式窗口与宿主编排，不读取或执行真实插件包。
type detachHarness struct {
	app      *nsgotest.App
	host     *launcherHost
	sessions chan *fakePluginSession
}

func startDetachHarness(t *testing.T) *detachHarness {
	t.Helper()
	h := &detachHarness{sessions: make(chan *fakePluginSession, 4)}
	record := pluginSearchRecord(t, runnerTestID, true)
	host := &launcherHost{
		app: New(nil, noApplications, nil, func(search.Entry) error { return nil }, nil),
		index: func() *search.Index {
			return search.NewIndex(nil)
		},
		brand:    core.MustParseSVG(brandSVG),
		recovery: func() time.Duration { return settingsview.DefaultPluginRecovery },
	}
	host.app.pluginLookup = func(id string) (catalog.Record, bool) {
		if id != runnerTestID {
			return catalog.Record{}, false
		}
		return record.Clone(), true
	}
	host.app.pluginSessions = func(ctx context.Context, _, _ string) (pluginSession, error) {
		select {
		case session := <-h.sessions:
			return session, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	h.host = host
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		host.cx = cx
		host.settings = settingsview.Options{}
		// 宿主是托盘常驻应用：窗口关闭不结束进程，与正式启动配置一致。
		desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
		host.current = host.newLauncher()
		// App.Window 只公开主窗口记录；仅测试用它观察分离时的窗口策略命令。
		desktop.SetMainWindow(cx, host.current.panel.Window)
		host.focus()
	}, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))
	return h
}

// windowSurfaces 返回所有普通窗口；托盘图标等其它 surface 不参与窗口计数。
func windowSurfaces(app *nsgotest.App) []*nsgotest.Surface {
	var windows []*nsgotest.Surface
	for _, surface := range app.Surfaces() {
		if surface.Config().Kind == nsgotest.SurfaceWindow {
			windows = append(windows, surface)
		}
	}
	return windows
}

// openPlugin 通过宿主入口打开假插件并等待正文挂载。
func (h *detachHarness) openPlugin(t *testing.T, node core.Node) (*fakePluginSession, *nsgotest.Surface) {
	t.Helper()
	session := newFakePluginSessionNode(node)
	h.sessions <- session
	result := make(chan error, 1)
	h.app.Post(func() { result <- h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("openPlugin() error = %v", err)
		}
	default:
		t.Fatal("openPlugin() did not run")
	}
	windows := windowSurfaces(h.app)
	if len(windows) != 1 {
		t.Fatalf("打开插件后普通窗口数 = %d，期望 1", len(windows))
	}
	windows[0].WaitFor("id:fake-plugin", 3*time.Second)
	return session, windows[0]
}

// detach 模拟 Ctrl+D，并检查窗口策略确实原地改变。
func (h *detachHarness) detach(t *testing.T, surface *nsgotest.Surface) {
	t.Helper()
	h.detachWindow(t, surface, true)
}

// detachWindow 完成原地转换；checkPolicy 仅对以主窗口身份记录命令的表面启用。
// nsgotest 只在窗口打开时登记主表面，后续新建窗口的策略命令不会进入 App.Window。
func (h *detachHarness) detachWindow(t *testing.T, surface *nsgotest.Surface, checkPolicy bool) {
	t.Helper()
	id := surface.Config().ID
	// 每个新启动器都要登记为测试主窗口，窗口策略命令才会被 App.Window 记录。
	h.app.Post(func() {
		if current := h.host.current; current != nil && current.panel.Window != nil {
			desktop.SetMainWindow(h.host.cx, current.panel.Window)
		}
	})
	h.app.Settle()
	before := windowSurfaces(h.app)
	marker := len(h.app.Window)
	surface.Key("ctrl+d")
	h.app.Settle()
	surface.WaitFor("id:plugin-detached-header", time.Second)
	after := windowSurfaces(h.app)
	if len(after) != len(before) {
		t.Fatalf("分离创建或替换了窗口：之前 %d 个，之后 %+v", len(before), after)
	}
	var kept bool
	for _, window := range after {
		if window.Config().ID == id {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("分离后原窗口不存在：%+v", after)
	}
	if !checkPolicy {
		return
	}
	var skipTaskbar, level, constraints, titleBar bool
	for _, request := range h.app.Window[marker:] {
		switch request.Action {
		case nsgotest.WindowSetSkipTaskbar:
			skipTaskbar = !request.On
		case nsgotest.WindowSetLevel:
			level = request.Level == core.WindowLevelNormal
		case nsgotest.WindowSetConstraints:
			constraints = request.Constraints.MinWidth == 520 && request.Constraints.MinHeight == 360
		case nsgotest.WindowSetTitleBar:
			titleBar = request.Height >= launcher.HeaderHeight
		}
	}
	if !skipTaskbar || !level || !constraints || !titleBar {
		t.Fatalf("分离窗口策略不完整：taskbar=%v level=%v constraints=%v titlebar=%v，marker=%d，全部请求 %+v",
			skipTaskbar, level, constraints, titleBar, marker, h.app.Window)
	}
}

// TestLauncherDetachPreservesPluginInputAndStartsFreshSearch 验证原地转换保留正文状态，
// 且在下次唤起时新建搜索窗口而不是复用已转为插件的窗口。
func TestLauncherDetachPreservesPluginInputAndStartsFreshSearch(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口命令记录仅在无头模式断言")
	}
	h := startDetachHarness(t)
	_, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", Label: "插件输入", AutoFocus: true})
	h.app.WaitUntil(time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "保留这段状态")
	if text := surface.Find("id:fake-plugin").Text; text != "保留这段状态" {
		t.Fatalf("输入未写入插件控件：%q", text)
	}

	h.detach(t, surface)
	// 正文节点仍在同一位置：输入控件没有重新挂载，内容不丢失。
	if text := surface.Find("id:fake-plugin").Text; text != "保留这段状态" {
		t.Fatalf("分离后插件输入 = %q，期望保留原状态", text)
	}
	if title := surface.Find("id:plugin-detached-title").Text; title != "时间工具" {
		t.Fatalf("独立窗口标题 = %q", title)
	}

	// 下次唤起创建新的搜索窗口；已分离窗口继续独立存在。
	h.app.Post(h.host.focus)
	h.app.Settle()
	windows := windowSurfaces(h.app)
	if len(windows) != 2 {
		t.Fatalf("分离后再次唤起窗口数 = %d，期望 2", len(windows))
	}
	var search, detached *nsgotest.Surface
	for _, window := range windows {
		switch {
		case window.Exists("id:launcher-query"):
			search = window
		case window.Exists("id:plugin-detached-header"):
			detached = window
		}
	}
	if search == nil || detached == nil || search == detached {
		t.Fatalf("未按预期拆分搜索窗口与插件窗口：search=%v detached=%v", search, detached)
	}
	search.WaitFor("id:launcher-query", time.Second)
	search.Type("id:launcher-query", "fresh")
	if detached.Find("id:fake-plugin").Text != "保留这段状态" {
		t.Fatal("创建新搜索窗口改变了已分离插件的正文状态")
	}
}

// TestNativeLauncherDetachPreservesPluginState 在真实 Windows 窗口上验证原地分离：
// 同一窗口转成独立外观，插件输入保留，Esc 结束会话且不退出宿主。
func TestNativeLauncherDetachPreservesPluginState(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", Label: "插件输入", AutoFocus: true})
	h.app.WaitUntil(2*time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "保留这段状态")

	h.detachWindow(t, surface, false)
	if text := surface.Find("id:fake-plugin").Text; text != "保留这段状态" {
		t.Fatalf("分离后插件输入 = %q，期望保留原状态", text)
	}
	surface.WaitUntil(2*time.Second, func() bool { return surface.WindowState().Visible })

	surface.Key("Escape")
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 1 })
	h.app.WaitUntil(2*time.Second, func() bool {
		select {
		case <-session.Done():
			return true
		default:
			return false
		}
	})
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("结束独立插件退出了宿主")
	}
}

// TestLauncherDetachedEscapeClosesAndReturnsToSearch 验证 Esc 结束独立实例并回到搜索。
func TestLauncherDetachedEscapeClosesAndReturnsToSearch(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口关闭命令仅在无头模式断言")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "插件正文"})
	h.detach(t, surface)

	surface.Key("Escape")
	h.app.WaitUntil(3*time.Second, func() bool {
		windows := windowSurfaces(h.app)
		return len(windows) == 1 && windows[0].Exists("id:launcher-query")
	})
	h.app.WaitUntil(time.Second, func() bool {
		select {
		case <-session.Done():
			return true
		default:
			return false
		}
	})
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("按 Esc 结束独立插件不应退出宿主")
	}
	search := windowSurfaces(h.app)[0]
	search.WaitFor("id:launcher-query", time.Second)
	if !search.Find("id:launcher-query").Focused {
		t.Fatal("结束独立插件后搜索框应取得焦点")
	}
}

// TestLauncherDetachedCloseDoesNotQuitAndUninstallClosesWindow 验证关闭与卸载责任。
func TestLauncherDetachedCloseDoesNotQuitAndUninstallClosesWindow(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口关闭与 surface 状态仅在无头模式断言")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "插件正文"})
	h.detach(t, surface)

	// 标题栏关闭走窗口关闭事件，不主动打开搜索，也不退出宿主。
	if !surface.Close() {
		t.Fatal("独立窗口关闭请求被拒绝")
	}
	h.app.WaitUntil(time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("关闭独立插件窗口退出了宿主")
	}

	// 再开一个实例并分离；卸载同一插件时由宿主关闭该窗口。
	session, surface = h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "第二个实例"})
	h.detachWindow(t, surface, false)
	h.app.Post(func() { h.host.closePlugin(runnerTestID) })
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("卸载关闭实例退出了宿主")
	}
}

// TestLauncherDetachKeepsDefaultMultiInstance 验证默认允许同一插件多个实例与独立窗口。
func TestLauncherDetachKeepsDefaultMultiInstance(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口命令记录仅在无头模式断言")
	}
	h := startDetachHarness(t)
	firstSession, first := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "实例一"})
	h.detach(t, first)

	h.app.Post(h.host.focus)
	h.app.Settle()
	windows := windowSurfaces(h.app)
	var search *nsgotest.Surface
	for _, window := range windows {
		if window.Exists("id:launcher-query") {
			search = window
		}
	}
	if search == nil {
		t.Fatal("分离后未创建新的搜索窗口")
	}

	// 通过新搜索窗口的宿主入口再打开同一插件，形成第二个独立会话。
	secondSession := newFakePluginSessionNode(core.Text{TestID: "fake-plugin", Content: "实例二"})
	h.sessions <- secondSession
	result := make(chan error, 1)
	h.app.Post(func() { result <- h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	if err := <-result; err != nil {
		t.Fatalf("第二次 openPlugin() error = %v", err)
	}
	search.WaitFor("id:fake-plugin", 3*time.Second)
	h.detachWindow(t, search, false)

	windows = windowSurfaces(h.app)
	if len(windows) != 2 {
		t.Fatalf("两个分离实例窗口数 = %d，期望 2", len(windows))
	}
	if firstSession == secondSession {
		t.Fatal("多实例复用了同一会话")
	}
}
