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
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// detachHarness 用假会话驱动正式窗口与宿主编排，不读取或执行真实插件包。
type detachHarness struct {
	app      *nsgotest.App
	host     *launcherHost
	sessions chan *fakePluginSession
}

func startDetachHarness(t *testing.T, options ...nsgotest.Option) *detachHarness {
	t.Helper()
	return startDetachHarnessWithSettings(t, nil, options...)
}

// startDetachHarnessWithSettings 可接入真实应用级安装器，不替换窗口所有权与关闭编排。
func startDetachHarnessWithSettings(
	t *testing.T,
	configure func(*core.Scope, *launcherHost),
	options ...nsgotest.Option,
) *detachHarness {
	t.Helper()
	h := &detachHarness{sessions: make(chan *fakePluginSession, 4)}
	record := pluginSearchRecord(t, runnerTestID, true)
	entries, err := pluginSearchEntries([]catalog.Record{record})
	if err != nil {
		t.Fatal(err)
	}
	index := search.NewIndex(append(entries, search.Entry{ID: "fixture-app", Title: "Fixture App", Kind: search.Application}))
	host := &launcherHost{
		app: New(nil, noApplications, nil, func(search.Entry) error { return nil }, nil),
		index: func() *search.Index {
			return index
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
		if configure != nil {
			configure(cx, host)
		}
		// 宿主是托盘常驻应用：窗口关闭不结束进程，与正式启动配置一致。
		desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
		host.current = host.newLauncher()
		// App.Window 只公开主窗口记录；仅测试用它观察分离时的窗口策略命令。
		desktop.SetMainWindow(cx, host.current.panel.Window)
		host.focus()
	}, append([]nsgotest.Option{testDesktopEnvironment()}, options...)...)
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
	var skipTaskbar, level, constraints, titleBar, framed, shadow, controls, pointer bool
	for _, request := range h.app.Window[marker:] {
		switch request.Action {
		case nsgotest.WindowSetSkipTaskbar:
			skipTaskbar = !request.On
		case nsgotest.WindowSetLevel:
			level = request.Level == core.WindowLevelNormal
		case nsgotest.WindowSetConstraints:
			limits := request.Constraints
			constraints = limits.MinWidth == 520 && limits.MinHeight == 360 &&
				!limits.NoResize && !limits.NoMinimize && !limits.NoMaximize
		case nsgotest.WindowSetTitleBar:
			titleBar = request.Height >= launcher.DetachedHeaderHeight
		case nsgotest.WindowSetTransparent:
			framed = !request.On
		case nsgotest.WindowSetShadow:
			shadow = request.On
		case nsgotest.WindowSetControls:
			controls = !request.Controls.Hidden && request.Controls.Style == desktop.WindowControlsSystem
		case nsgotest.WindowSetPointerEvents:
			pointer = request.PointerEvents == desktop.WindowPointerAuto
		}
	}
	complete := skipTaskbar && level && constraints && titleBar && framed && shadow && controls && pointer
	if !complete {
		t.Fatalf("分离窗口未恢复原生外壳与三按钮：taskbar=%v level=%v constraints=%v titlebar=%v "+
			"framed=%v shadow=%v controls=%v pointer=%v；请求 %+v",
			skipTaskbar, level, constraints, titleBar, framed, shadow, controls, pointer, h.app.Window[marker:])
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

// TestLauncherDetachKeepsRecentAcrossNewWindows 通过真实搜索/成功打开生成历史，
// 分离和独立关闭都不丢失应用级记录；仅用户主动唤起时创建新搜索窗。
func TestLauncherDetachKeepsRecentAcrossNewWindows(t *testing.T) {
	h := startDetachHarness(t)
	searchWindow := windowSurfaces(h.app)[0]
	h.app.WaitUntil(2*time.Second, func() bool { return searchWindow.Find("id:launcher-query").Focused })
	// 短查询仍走真实搜索；核对原生实际输入，避免漏字被误判为最近使用失效。
	searchWindow.Type("id:launcher-query", "app")
	if text := searchWindow.Find("id:launcher-query").Text; text != "app" {
		t.Fatalf("搜索输入 = %q，期望 app", text)
	}
	searchWindow.WaitFor("id:launcher-results >> role:option", 2*time.Second)
	searchWindow.Key("Enter")
	h.app.Settle()
	h.app.Post(h.host.focus)
	h.app.Settle()
	if searchWindow.Find("id:launcher-section-title").Text != "最近使用" {
		t.Fatal("成功打开后未生成最近使用")
	}

	// 假会话只提供内存节点；搜索路径仍由正式 launcher.Open 分派。
	session := newFakePluginSessionNode(core.Input{TestID: "fake-plugin", AutoFocus: true})
	h.sessions <- session
	searchWindow.Type("id:launcher-query", "time")
	if text := searchWindow.Find("id:launcher-query").Text; text != "time" {
		t.Fatalf("插件搜索输入 = %q，期望 time", text)
	}
	searchWindow.WaitFor("id:launcher-results >> role:option", 2*time.Second)
	searchWindow.Key("Enter")
	searchWindow.WaitFor("id:fake-plugin", 3*time.Second)
	h.app.WaitUntil(2*time.Second, func() bool { return searchWindow.Find("id:fake-plugin").Focused })
	searchWindow.Type("id:fake-plugin", "最近使用不能影响独立输入")
	h.detachWindow(t, searchWindow, false)
	originalID := searchWindow.Config().ID

	h.app.Post(h.host.focus)
	h.app.Settle()
	var next *nsgotest.Surface
	for _, window := range windowSurfaces(h.app) {
		if window.Config().ID != originalID && window.Exists("id:launcher-query") {
			next = window
		}
	}
	if next == nil {
		t.Fatal("主动唤起未创建新的启动器")
	}
	next.WaitFor("id:launcher-results", 2*time.Second)
	if next.Find("id:launcher-query").Text != "" || next.Find("id:launcher-section-title").Text != "最近使用" {
		t.Fatal("新启动器未以空查询显示历史")
	}
	items := next.Query("id:launcher-results >> role:option")
	if len(items) != 2 || items[0].Props.Label != "时间工具" || items[1].Props.Label != "Fixture App" {
		t.Fatalf("新启动器最近使用顺序不正确：%+v", items)
	}
	if searchWindow.Find("id:fake-plugin").Text != "最近使用不能影响独立输入" {
		t.Fatal("共享最近使用重挂或清空了独立正文")
	}
	requireNotClosed(t, session)

	// 关闭独立窗口不负责显示搜索；这里搜索已由用户主动打开，关闭只减少一窗。
	searchWindow.Key("Escape")
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 1 })
	requireSessionClosed(t, session)
	if len(next.Query("id:launcher-results >> role:option")) != 2 {
		t.Fatal("独立结束清除了最近使用")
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
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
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

// TestNativeDetachedWindowControls 在 Windows 原生窗口中观察标题栏预留，
// 点击 NSGo 的最小化/关闭按钮，并验证最大化/还原不丢失正文；不自绘系统按钮。
func TestNativeDetachedWindowControls(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口与按钮命中")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", AutoFocus: true})
	inst := h.host.current
	h.app.WaitUntil(2*time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "窗口操作保留输入")
	h.detachWindow(t, surface, false)
	read := func() (core.Edges, bool, bool, bool) {
		var bar core.Edges
		var transparent, minimized, maximized bool
		h.app.Post(func() {
			bar = desktop.TitleBar(inst.panel.view)
			transparent = desktop.Transparent(inst.panel.view)
			minimized = desktop.Minimized(inst.panel.view)
			maximized = desktop.Maximized(inst.panel.view)
		})
		h.app.Settle()
		return bar, transparent, minimized, maximized
	}
	h.app.WaitUntil(2*time.Second, func() bool {
		bar, transparent, _, _ := read()
		return !transparent && bar.Top >= launcher.DetachedHeaderHeight && bar.Right >= 120
	})
	bar, _, _, _ := read()
	restored := surface.WindowState().Frame
	surface.Screenshot("detached-default")
	click := func(indexFromRight int) {
		header := surface.Find("id:plugin-detached-header").Bounds().Size
		buttonWidth := bar.Right / 3
		at := core.Point{X: header.Width - buttonWidth*(core.Points(indexFromRight)+0.5), Y: bar.Top / 2}
		surface.MouseDownAt("id:plugin-detached-header", at, core.MouseButtonLeft)
		surface.MouseUpAt("id:plugin-detached-header", at, core.MouseButtonLeft)
	}
	click(2)
	h.app.WaitUntil(2*time.Second, func() bool { _, _, minimized, _ := read(); return minimized })
	h.app.Advance(settingsview.DefaultPluginRecovery + time.Second)
	requireNotClosed(t, session)
	h.app.Post(inst.panel.Focus)
	h.app.WaitUntil(3*time.Second, func() bool {
		_, _, minimized, _ := read()
		frame := surface.WindowState().Frame
		return !minimized && frame.Width >= restored.Width-1 && frame.Height >= restored.Height-1
	})
	for _, maximized := range []bool{true, false} {
		h.app.Post(func() { desktop.SetMaximized(inst.panel.view, maximized) })
		h.app.WaitUntil(2*time.Second, func() bool { _, _, _, current := read(); return current == maximized })
		if surface.Find("id:fake-plugin").Text != "窗口操作保留输入" {
			t.Fatal("最小化、最大化或还原重挂了插件输入")
		}
		requireNotClosed(t, session)
	}
	click(0)
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("系统关闭按钮退出了宿主，而不是仅结束独立实例")
	}
}

// TestNativeDetachedMenuEndsOnlyWindow 验证真实菜单结束独立窗口不出现搜索面板。
func TestNativeDetachedMenuEndsOnlyWindow(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口与菜单")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "独立正文"})
	h.detachWindow(t, surface, false)
	surface.Press("id:plugin-panel-actions")
	surface.Press("id:plugin-action-exit")
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
	if h.app.Quits != 0 {
		t.Fatal("菜单结束独立实例退出了宿主")
	}
}

// TestLauncherDetachedEndDoesNotOpenSearch 验证独立实例的所有结束入口只关闭自身。
// 关闭后保持托盘常驻，只有用户下一次主动唤起才创建搜索窗口。
func TestLauncherDetachedEndDoesNotOpenSearch(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口关闭与命令记录仅在无头模式断言")
	}
	cases := []struct {
		name string
		end  func(*nsgotest.Surface)
	}{
		{name: "Esc", end: func(surface *nsgotest.Surface) { surface.Key("Escape") }},
		{name: "Ctrl+Q", end: func(surface *nsgotest.Surface) { surface.Key("ctrl+q") }},
		{name: "品牌菜单", end: func(surface *nsgotest.Surface) {
			surface.Press("id:plugin-panel-actions")
			surface.Press("id:plugin-action-exit")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startDetachHarness(t)
			session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "插件正文"})
			h.detachWindow(t, surface, false)
			marker := len(h.app.Window)
			tc.end(surface)
			h.app.Settle()
			if windows := windowSurfaces(h.app); len(windows) != 0 {
				t.Fatalf("结束独立实例后不应显示或创建启动器：%d 个窗口", len(windows))
			}
			requireSessionClosed(t, session)
			if h.app.Quits != 0 {
				t.Fatal("结束独立插件不应退出宿主")
			}
			for _, request := range h.app.Window[marker:] {
				if request.Action == nsgotest.WindowShow || request.Action == nsgotest.WindowOrderFront {
					t.Fatalf("结束实例不应唤起搜索或抢焦点：%+v", request)
				}
			}

			h.app.Post(h.host.focus)
			h.app.Settle()
			if windows := windowSurfaces(h.app); len(windows) != 1 || !windows[0].Exists("id:launcher-query") {
				t.Fatal("关闭独立实例后主动唤起应正常创建搜索窗口")
			}
		})
	}
}

// TestLauncherEmbeddedEndStillReturnsToSearch 保留内嵌插件的 Esc 与菜单返回行为。
func TestLauncherEmbeddedEndStillReturnsToSearch(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口身份仅在无头模式断言")
	}
	for _, menu := range []bool{false, true} {
		name := "Esc"
		if menu {
			name = "品牌菜单"
		}
		t.Run(name, func(t *testing.T) {
			h := startDetachHarness(t)
			session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "插件正文"})
			id := surface.Config().ID
			if menu {
				surface.Press("id:plugin-panel-actions")
				surface.Press("id:plugin-action-exit")
			} else {
				surface.Key("Escape")
			}
			surface.WaitFor("id:launcher-query", time.Second)
			requireSessionClosed(t, session)
			windows := windowSurfaces(h.app)
			if len(windows) != 1 || windows[0].Config().ID != id {
				t.Fatal("结束内嵌插件应复用原启动器返回搜索")
			}
		})
	}
}

// TestLauncherDetachLoadingHintUpdatesInPlace 验证启动期间分离只更新退出提示，
// 正文提示节点不重挂；会话晚到后仍挂载到同一独立窗口。
func TestLauncherDetachLoadingHintUpdatesInPlace(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("节点身份与异步加载仅在无头模式断言")
	}
	h := startDetachHarness(t)
	var openErr error
	h.app.Post(func() { openErr = h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	if openErr != nil {
		t.Fatal(openErr)
	}
	surface := windowSurfaces(h.app)[0]
	surface.WaitFor("id:plugin-runtime-loading", time.Second)
	loadingID := surface.Find("id:plugin-runtime-loading").ID
	hint := surface.Find("id:plugin-runtime-exit-hint")
	hintID := hint.ID
	if hint.Text != "按 Esc 返回搜索" {
		t.Fatalf("内嵌加载退出提示 = %q", hint.Text)
	}
	h.detachWindow(t, surface, false)
	hint = surface.Find("id:plugin-runtime-exit-hint")
	if hint.ID != hintID || hint.Text != "按 Esc 关闭窗口" || surface.Find("id:plugin-runtime-loading").ID != loadingID {
		t.Fatal("分离加载状态未局部更新退出提示，或重挂了正文")
	}
	session := newFakePluginSession("晚到正文")
	h.sessions <- session
	surface.WaitFor("id:fake-plugin", 3*time.Second)
	if !surface.Exists("id:plugin-detached-header") {
		t.Fatal("加载完成丢失了独立窗口模式")
	}
	surface.Key("Escape")
	h.app.Settle()
	requireSessionClosed(t, session)
	if len(windowSurfaces(h.app)) != 0 {
		t.Fatal("加载完成后退出独立窗口不应创建启动器")
	}
}

// TestLauncherDetachedHideAndFocusKeepSession 不把独立窗口隐藏/最小化算作内嵌恢复期，
// 独立窗口再次 Focus 后也不重新启动启动器的失焦隐藏轮询。
func TestLauncherDetachedHideAndFocusKeepSession(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("隐藏与时钟模拟仅在无头模式断言")
	}
	for _, tc := range []struct {
		name     string
		recovery time.Duration
	}{
		{name: "立即关闭配置", recovery: 0},
		{name: "默认恢复期", recovery: settingsview.DefaultPluginRecovery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startDetachHarness(t)
			inst := h.host.current
			// 测试替换恢复期 getter，覆盖独立实例不受内嵌恢复期配置影响。
			h.app.Post(func() { inst.runner.recovery = func() time.Duration { return tc.recovery } })
			h.app.Settle()
			session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "独立正文"})
			h.detach(t, surface)
			h.app.Post(inst.panel.Hide)
			h.app.Settle()
			h.app.Advance(settingsview.DefaultPluginRecovery + time.Second)
			requireNotClosed(t, session)
			if inst.mode.GetUntracked() != panelModePlugin {
				t.Fatal("隐藏独立窗口切回了搜索模式")
			}
			h.app.Post(func() {
				inst.panel.foreground = func() bool { return false }
				inst.panel.Focus()
			})
			h.app.Settle()
			h.app.Advance(launcherFocusGrace + launcherFocusPoll + time.Second)
			requireNotClosed(t, session)
			if !inst.panel.Visible() || !surface.Exists("id:plugin-detached-header") {
				t.Fatal("独立窗口 Focus 后重新启动了失焦自动隐藏")
			}
			h.app.SetWindowEnvironment("", func(env *core.Environment) { env.Minimized = true })
			h.app.Advance(settingsview.DefaultPluginRecovery + time.Second)
			requireNotClosed(t, session)
		})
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
	first.Key("Escape")
	h.app.Settle()
	requireSessionClosed(t, firstSession)
	requireNotClosed(t, secondSession)
	windows = windowSurfaces(h.app)
	if len(windows) != 1 || windows[0].Config().ID != search.Config().ID ||
		!search.Exists("id:plugin-detached-header") || !search.Exists("id:fake-plugin") {
		t.Fatal("结束一个独立实例影响了另一个实例，或额外创建了启动器")
	}
}

// TestSingletonPluginFocusesExistingInstance 验证清单声明 singleton 后，再次打开
// 聚焦已有独立实例，而不是在当前启动器创建新会话。
func TestSingletonPluginFocusesExistingInstance(t *testing.T) {
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			if id != runnerTestID {
				return catalog.Record{}, false
			}
			record := pluginSearchRecord(t, id, true)
			record.Manifest.Singleton = true
			return record, true
		}
	})
	_, detached := h.openPlugin(t, core.View{TestID: "fake-plugin", Children: []core.Node{
		core.Text{TestID: "singleton-body", Content: "单例正文"},
	}})
	detached.Key("ctrl+d")
	detached.WaitFor("id:plugin-detached-header", time.Second)

	h.app.Post(h.host.focus)
	h.app.Settle()
	if len(windowSurfaces(h.app)) != 2 {
		t.Fatalf("分离后窗口数 = %d，期望 2", len(windowSurfaces(h.app)))
	}

	var err error
	h.app.Post(func() { err = h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	if err != nil {
		t.Fatalf("openPlugin(singleton) error = %v", err)
	}
	detached.Find("id:singleton-body")
	select {
	case <-h.sessions:
		t.Fatal("单例插件创建了新的运行会话")
	default:
	}
	for _, surface := range windowSurfaces(h.app) {
		if surface.Exists("id:plugin-runtime-loading") {
			t.Fatal("单例插件在另一窗口重新加载")
		}
	}
}

// TestSingletonPluginEntryUpdatesRunningInstance 验证显式入口重入更新参数而不创建第二会话。
func TestSingletonPluginEntryUpdatesRunningInstance(t *testing.T) {
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			if id != runnerTestID {
				return catalog.Record{}, false
			}
			record := pluginSearchRecord(t, id, true)
			record.Manifest.Singleton = true
			record.Manifest.Entries = []manifest.Entry{
				{Code: "clock", Params: map[string]string{"mode": "clock"}},
				{Code: "countdown", Params: map[string]string{"mode": "countdown"}},
			}
			return record, true
		}
	})
	session, _ := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "单例正文"})

	entry := search.Entry{
		ID: "plugin:" + runnerTestID + "#countdown", Kind: search.Plugin,
		Input: &search.Input{Text: "25 分钟"},
	}
	var openErr error
	h.app.Post(func() { openErr = h.host.openPluginEntry(entry) })
	h.app.Settle()
	if openErr != nil {
		t.Fatalf("openPluginEntry() error = %v", openErr)
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if len(session.entryUpdates) != 1 {
		t.Fatalf("入口更新数 = %d，期望 1", len(session.entryUpdates))
	}
	update := session.entryUpdates[0]
	if update.code != "countdown" || update.params["mode"] != "countdown" || update.input == nil || update.input.Text != "25 分钟" {
		t.Fatalf("单例重入载荷 = %+v", update)
	}
	if len(windowSurfaces(h.app)) != 1 {
		t.Fatal("单例重入创建了新窗口")
	}
	select {
	case <-h.sessions:
		t.Fatal("单例重入创建了新会话")
	default:
	}
}

// TestSingletonPluginEntryKeepsLatestLoadingUpdate 验证加载期多次重入只交付最新入口载荷。
func TestSingletonPluginEntryKeepsLatestLoadingUpdate(t *testing.T) {
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			if id != runnerTestID {
				return catalog.Record{}, false
			}
			record := pluginSearchRecord(t, id, true)
			record.Manifest.Singleton = true
			record.Manifest.Entries = []manifest.Entry{
				{Code: "clock", Params: map[string]string{"mode": "clock"}},
				{Code: "countdown", Params: map[string]string{"mode": "countdown"}},
			}
			return record, true
		}
	})
	openEntry := func(code, text string) error {
		result := make(chan error, 1)
		h.app.Post(func() {
			result <- h.host.openPluginEntry(search.Entry{
				ID: "plugin:" + runnerTestID + "#" + code, Kind: search.Plugin,
				Input: &search.Input{Text: text},
			})
		})
		h.app.Settle()
		select {
		case err := <-result:
			return err
		case <-time.After(time.Second):
			t.Fatal("openPluginEntry() did not run")
			return nil
		}
	}
	if err := openEntry("clock", "初始输入"); err != nil {
		t.Fatalf("首次 openPluginEntry() error = %v", err)
	}
	if err := openEntry("countdown", "最新输入"); err != nil {
		t.Fatalf("加载期重入 openPluginEntry() error = %v", err)
	}

	session := newFakePluginSessionNode(core.Text{TestID: "fake-plugin", Content: "单例正文"})
	h.sessions <- session
	windowSurfaces(h.app)[0].WaitFor("id:fake-plugin", 3*time.Second)
	session.mu.Lock()
	defer session.mu.Unlock()
	if len(session.entryUpdates) != 1 {
		t.Fatalf("加载期交付的入口更新数 = %d，期望 1", len(session.entryUpdates))
	}
	update := session.entryUpdates[0]
	if update.code != "countdown" || update.params["mode"] != "countdown" || update.input == nil || update.input.Text != "最新输入" {
		t.Fatalf("加载期最新重入载荷 = %+v", update)
	}
	select {
	case <-h.sessions:
		t.Fatal("加载期单例重入创建了额外会话")
	default:
	}
}

// TestPluginEntryCodePassedToSession 验证搜索结果中的入口 code 通过打开链传到会话构造。
func TestPluginEntryCodePassedToSession(t *testing.T) {
	var got string
	sessions := make(chan *fakePluginSession, 1)
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			if id != runnerTestID {
				return catalog.Record{}, false
			}
			record := pluginSearchRecord(t, id, true)
			record.Manifest.Entries = []manifest.Entry{{Code: "clock"}}
			return record, true
		}
		host.app.pluginSessions = func(ctx context.Context, _, _ string) (pluginSession, error) {
			got, _ = ctx.Value(entryCodeContextKey{}).(string)
			select {
			case session := <-sessions:
				return session, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	})
	sessions <- newFakePluginSessionNode(core.View{TestID: "fake-plugin"})
	var err error
	h.app.Post(func() {
		err = h.host.openPluginEntry(search.Entry{ID: "plugin:" + runnerTestID + "#clock", Kind: search.Plugin})
	})
	h.app.Settle()
	if err != nil {
		t.Fatalf("openPluginEntry() error = %v", err)
	}
	h.app.WaitUntil(time.Second, func() bool { return got != "" })
	if got != "clock" {
		t.Fatalf("会话收到入口 code = %q，期望 clock", got)
	}
}
