package app

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// settingsWindowHarness 使用生产面板与设置正文，只替换取消动作以观察实例所有权。
// 窗口动作和页面导航均由真实视图驱动；计数可安全跨原生图线程读取。
type settingsWindowHarness struct {
	app      *nsgotest.App
	panel    *nsgotest.Surface
	main     *mainPanel
	canceled atomic.Int32
}

func startSettingsWindowHarness(t *testing.T) *settingsWindowHarness {
	t.Helper()
	h := &settingsWindowHarness{}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
		mode := core.NewSignal(cx, panelModeLauncher)
		showSettings := func() { showPanelMode(h.main, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(h.main, mode, panelModeLauncher) }
		options := settingsview.Options{
			Section: core.NewSignal(cx, settingsview.SectionAppearance),
			Plugins: settingsview.InstallViewOptions{
				State:  func() installflow.State { return installflow.State{} },
				Cancel: func() { h.canceled.Add(1) },
			},
		}
		index := search.NewIndex(nil)
		h.main = openLauncherPanel(cx, New(nil, noApplications, nil, nil, nil).panelContent(
			func() *search.Index { return index }, core.MustParseSVG(brandSVG), mode,
			options, nil, showSettings, showLauncher,
			func() *mainPanel { return h.main }, nil,
		))
		h.main.OnClosing(cx, func(e *desktop.WindowClosing) {
			e.Cancel()
			h.main.Hide()
		})
		h.main.Focus()
	}, testDesktopEnvironment())
	h.panel = launcherPanel(t, h.app)
	return h
}

func settingsWindows(t *testing.T, app *nsgotest.App) []*nsgotest.Surface {
	t.Helper()
	var windows []*nsgotest.Surface
	for _, surface := range app.Surfaces() {
		// 启动器本身也是普通窗口；只统计标题为内置设置的单例窗口。
		if cfg := surface.Config(); cfg.Kind == nsgotest.SurfaceWindow && cfg.Title == settingsview.Title {
			windows = append(windows, surface)
		}
	}
	return windows
}

// settingsLifecycleHarness 组合生产 launcherHost 与应用级安装器；仅插件执行和 Cancel 计数是夹具。
// 真实 Store/预览仍由安装器持有，不用手工创建独立窗口绕过生产分离链。
type settingsLifecycleHarness struct {
	*detachHarness
	root      string
	receive   func([]string)
	installer *installflow.Installer
	canceled  atomic.Int32
}

func startSettingsLifecycleHarness(t *testing.T) *settingsLifecycleHarness {
	t.Helper()
	requireWindowsStore(t)
	h := &settingsLifecycleHarness{root: t.TempDir()}
	h.detachHarness = startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		options := installflow.Options{
			Policy: installflow.DefaultPolicy(),
			OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
				return install.OpenStore(ctx, h.root)
			},
		}
		host.settings, h.receive, _, h.installer, _ = pluginSettingsOptions(
			t.Context(), cx, options, nil, host.showSettings, nil, host.openPlugin, host.closePlugin,
		)
		host.installer = h.installer
		cancel := host.settings.Plugins.Cancel
		host.settings.Plugins.Cancel = func() {
			h.canceled.Add(1)
			cancel()
		}
	})
	return h
}

// detachSettingsAndPlugin 从原启动器分离设置，再在同一窗口打开并原地分离插件。
func (h *settingsLifecycleHarness) detachSettingsAndPlugin(
	t *testing.T,
	page string,
) (*nsgotest.Surface, *nsgotest.Surface, *fakePluginSession) {
	t.Helper()
	original := h.host.current
	launcherWindow := windowSurfaces(h.app)[0]
	filename := hostPluginPackage(t, "lifecycle.nspp", "1.0.0", nil)
	h.app.Post(func() { h.receive([]string{filename}) })
	launcherWindow.WaitFor("id:plugin-preview", 3*time.Second)
	if page == "详情" {
		launcherWindow.Press("id:plugin-risk-open")
		launcherWindow.Press("id:plugin-risk-confirm")
		launcherWindow.WaitFor("id:plugin-install-complete", 3*time.Second)
		launcherWindow.Press("id:plugin-install-done")
		launcherWindow.WaitFor("id:plugin-list", time.Second)
		launcherWindow.Press("id:plugin-record-" + hostTestPluginID)
		launcherWindow.Find("id:plugin-detail")
	} else {
		// 预览保留在应用级安装器中；分离时另外保留用户已切换的外观分组。
		launcherWindow.Press("id:app-settings-nav-appearance")
	}
	before := h.installer.Snapshot()
	launcherWindow.Key("ctrl+d")
	settingsWindow := h.app.Surface("title:" + settingsview.Title)
	settingsWindow.Find("id:settings-detached")
	launcherWindow.Find("id:launcher-query")

	pluginSession := newFakePluginSession("组合生命周期正文")
	h.sessions <- pluginSession
	var openErr error
	h.app.Post(func() { openErr = h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	if openErr != nil {
		t.Fatalf("在原启动器打开插件失败：%v", openErr)
	}
	if h.host.current != original {
		t.Fatal("设置分离后打开插件未复用原启动器")
	}
	launcherWindow.WaitFor("id:fake-plugin", 3*time.Second)
	h.detachWindow(t, launcherWindow, false)
	if h.canceled.Load() != 0 || !reflect.DeepEqual(h.installer.Snapshot(), before) {
		t.Fatal("分离设置或打开/分离插件改变了设置预览")
	}
	return settingsWindow, launcherWindow, pluginSession
}

// quit 模拟生产退出请求及引擎释放应用 Scope；无头宿主只记录 Quit，不自行销毁图。
func (h *settingsLifecycleHarness) quit(t *testing.T) {
	t.Helper()
	h.app.Post(h.host.cx.Quit)
	h.app.Settle()
	if h.app.Quits != 1 {
		t.Fatalf("应用退出请求 = %d 次，期望 1 次", h.app.Quits)
	}
	h.app.Post(h.host.cx.Dispose)
	h.app.Settle()
}

// TestSettingsOpenedPluginKeepsWindowLifecycle 验证设置按钮打开的新启动器独立于按钮 owner。
func TestSettingsOpenedPluginKeepsWindowLifecycle(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("本测试模拟系统前台与恢复时钟，原生前台切换另有专项")
	}
	h := startSettingsLifecycleHarness(t)
	settingsWindow, detached, originalSession := h.detachSettingsAndPlugin(t, "详情")
	foreground := true
	h.app.Post(func() {
		lookup := h.host.app.pluginLookup
		h.host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			if id != hostTestPluginID {
				return lookup(id)
			}
			// 在首次 Focus 前注入同一个可控回调；关闭设置后只改变它读取的值。
			h.host.current.panel.foreground = func() bool { return foreground }
			for _, record := range h.installer.Snapshot().Records {
				if record.Manifest.ID == id {
					return record.Clone(), true
				}
			}
			return catalog.Record{}, false
		}
	})
	h.app.Settle()
	session := newFakePluginSession("设置按钮打开的插件")
	h.sessions <- session
	settingsWindow.Press("id:plugin-detail-open")
	current := h.host.current
	if current == nil || current.panel.Detached() {
		t.Fatal("独立设置没有创建新的内嵌启动器")
	}
	var surface *nsgotest.Surface
	for _, window := range windowSurfaces(h.app) {
		if window != detached && window != settingsWindow {
			surface = window
		}
	}
	if surface == nil {
		t.Fatal("没有找到设置按钮创建的启动器")
	}
	surface.WaitFor("id:fake-plugin", 3*time.Second)

	// 设置窗口销毁按钮 owner；新启动器仍应拥有自己的失焦监听和隐藏恢复期。
	if !settingsWindow.Close() {
		t.Fatal("独立设置窗口不能关闭")
	}
	if current.panel.Window.Closed() {
		t.Fatal("关闭设置级联关闭了新启动器")
	}
	h.app.Post(func() { foreground = false })
	h.app.Settle()
	h.app.Advance(launcherFocusGrace + launcherFocusPoll)
	var visible bool
	h.app.Post(func() { visible = current.panel.Visible() })
	h.app.Settle()
	if visible {
		t.Error("设置按钮 owner 销毁后新启动器失焦没有隐藏")
	}

	// 即使失焦断言失败，也单独检验 Bind 的隐藏恢复路径。
	h.app.Post(current.panel.Hide)
	h.app.Settle()
	h.app.Advance(settingsview.DefaultPluginRecovery + time.Second)
	requireSessionClosed(t, session)
	requireNotClosed(t, originalSession)
}

// TestClosingOldLauncherDoesNotCancelCurrentSettingsPreview 验证旧设置结束不影响新预览。
func TestClosingOldLauncherDoesNotCancelCurrentSettingsPreview(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("本测试观察应用级设置登记与预览快照，仅在无头模式运行")
	}
	h := startSettingsLifecycleHarness(t)
	oldLauncher := windowSurfaces(h.app)[0]
	oldLauncher.Press("id:launcher-brand")
	oldLauncher.Find("id:app-settings")
	oldSettings := h.host.settingsSession
	if oldSettings == nil {
		t.Fatal("原启动器没有登记设置实例")
	}
	oldLauncher.Key("Escape")
	oldLauncher.Find("id:launcher-query")

	oldPlugin := newFakePluginSession("旧启动器插件")
	h.sessions <- oldPlugin
	var openErr error
	h.app.Post(func() { openErr = h.host.openPlugin(runnerTestID) })
	h.app.Settle()
	if openErr != nil {
		t.Fatalf("原启动器打开插件失败：%v", openErr)
	}
	oldLauncher.WaitFor("id:fake-plugin", 3*time.Second)
	h.detachWindow(t, oldLauncher, false)

	// 分离后新建启动器，并在其自身设置实例中准备另一份真实安装预览。
	h.app.Post(h.host.focus)
	h.app.Settle()
	var currentSettings *nsgotest.Surface
	for _, window := range windowSurfaces(h.app) {
		if window != oldLauncher {
			currentSettings = window
		}
	}
	if currentSettings == nil {
		t.Fatal("没有找到分离插件后新建的启动器")
	}
	currentSettings.Press("id:launcher-brand")
	currentSettings.Find("id:app-settings")
	currentSettings.Press("id:app-settings-nav-plugins")
	filename := hostPluginPackage(t, "new-settings.nspp", "1.0.0", nil)
	h.app.Post(func() { h.receive([]string{filename}) })
	currentSettings.WaitFor("id:plugin-preview", 3*time.Second)
	newSettings := h.host.settingsSession
	if newSettings == nil || newSettings == oldSettings {
		t.Fatal("新启动器没有创建并登记独立的设置实例")
	}
	before := h.installer.Snapshot()
	if before.Preview == nil || h.canceled.Load() != 0 {
		t.Fatalf("测试未建立活动预览：Cancel=%d，state=%+v", h.canceled.Load(), before)
	}

	if !oldLauncher.Close() {
		t.Fatal("关闭旧分离插件窗口失败")
	}
	h.app.Settle()
	if h.canceled.Load() != 0 || !reflect.DeepEqual(h.installer.Snapshot(), before) {
		t.Fatalf("旧启动器清理影响了新设置预览：Cancel=%d，before=%+v，after=%+v",
			h.canceled.Load(), before, h.installer.Snapshot())
	}
	if h.host.settingsSession != newSettings || !currentSettings.Exists("id:plugin-preview") {
		t.Fatal("旧设置清理覆盖了新实例登记或卸载了预览正文")
	}
	requireSessionClosed(t, oldPlugin)

	// 再次打开设置仍复用新实例；真正结束它才取消当前预览并释放暂存。
	h.app.Post(h.host.showSettings)
	h.app.Settle()
	if h.host.settingsSession != newSettings || len(windowSurfaces(h.app)) != 1 {
		t.Fatal("旧窗口关闭后没有保留当前设置单例")
	}
	currentSettings.Key("ctrl+q")
	h.app.WaitUntil(3*time.Second, func() bool {
		state := h.installer.Snapshot()
		return state.Phase == installflow.Idle && state.Preview == nil
	})
	if h.canceled.Load() != 1 || h.host.settingsSession != nil || h.app.Quits != 0 {
		t.Fatalf("当前设置结束没有准确释放自身责任：Cancel=%d，Quit=%d",
			h.canceled.Load(), h.app.Quits)
	}
	entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
	if err != nil || len(entries) != 0 || len(h.installer.Snapshot().Records) != 0 {
		t.Fatalf("当前设置结束没有清理预览，或错误提交了安装：entries=%v，err=%v", entries, err)
	}
}

// TestSettingsSingletonReusesDetachedWindow 重复打开只能聚焦已有设置，不能创建第二份正文。
func TestSettingsSingletonReusesDetachedWindow(t *testing.T) {
	h := startSettingsWindowHarness(t)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	id := window.Config().ID
	window.Find("id:app-settings-appearance")
	for range 3 {
		h.app.Post(h.main.Focus)
		h.panel.Press("id:launcher-brand")
		h.panel.Find("id:launcher-header")
		if h.panel.Exists("id:app-settings") || len(settingsWindows(t, h.app)) != 1 ||
			h.app.Surface("title:"+settingsview.Title).Config().ID != id {
			t.Fatal("再次打开设置未复用唯一独立窗口")
		}
	}
	if h.canceled.Load() != 0 || !window.Close() {
		t.Fatal("重复聚焦不应结束设置，唯一窗口应能正常关闭")
	}
	if h.canceled.Load() != 1 || h.app.Quits != 0 {
		t.Fatal("关闭唯一设置只应取消一次预览，不能退出宿主")
	}
}

// TestSettingsDetachKeyboardAndMenu 验证单例分离及键盘、菜单结束入口。
// 原生 Surface 的断言绑定父 testing.T，因此阶段共享一个应用，不在子测试间复用它。
func TestSettingsDetachKeyboardAndMenu(t *testing.T) {
	h := startSettingsWindowHarness(t)
	panelID := h.panel.Config().ID
	h.panel.Press("id:launcher-brand")
	if h.panel.Find("id:launcher-header").Props.WindowDrag != core.WindowDragOn ||
		h.panel.Find("id:panel-content-back").Props.WindowDrag != core.WindowDragOff {
		t.Fatal("设置顶栏应可拖动，返回按钮不能被拖动区域抢占")
	}
	h.panel.Key("ctrl+d")
	first := h.app.Surface("title:" + settingsview.Title)
	first.Find("id:app-settings-appearance")
	h.panel.Find("id:launcher-header")
	if first.Config().TitleBar != desktop.TitleBarHidden || first.Config().SkipTaskbar ||
		first.Config().Constraints.MinWidth != 600 || first.Config().Constraints.MinHeight != 360 {
		t.Fatalf("独立设置应有原生标题栏控件、任务栏入口与尺寸限制：%+v", first.Config())
	}
	if first.Find("id:settings-detached-header").Props.WindowDrag != core.WindowDragOn {
		t.Fatal("独立设置标题栏未注册原生拖动区域")
	}
	if got := h.canceled.Load(); got != 0 {
		t.Fatalf("分离不应取消当前设置实例，实际取消 %d 次", got)
	}

	// 再次打开只聚焦已有单例，主面板继续搜索；Ctrl+D 不创建另一个设置窗。
	h.app.Post(h.main.Focus)
	h.panel.Press("id:launcher-brand")
	h.panel.Find("id:launcher-header")
	first.Press("id:app-settings-nav-plugins")
	first.Find("id:plugin-import-more")
	if len(settingsWindows(t, h.app)) != 1 || h.canceled.Load() != 0 {
		t.Fatal("重复打开不能创建新设置或取消原预览")
	}
	first.Press("id:settings-detached-header-tools >> id:panel-content-actions")
	first.Find("id:panel-action-end")
	if first.Exists("id:panel-action-back") || first.Exists("id:panel-action-detach") {
		t.Fatal("独立设置不应显示无效的返回或再次分离操作")
	}
	first.Key("Escape")
	first.Key("ctrl+d")
	if len(settingsWindows(t, h.app)) != 1 {
		t.Fatal("独立设置不应再次分离")
	}
	first.Key("ctrl+q")
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if got := h.canceled.Load(); got != 1 {
		t.Fatalf("唯一设置结束时应只取消一次，实际 %d 次", got)
	}

	h.app.Post(h.main.Focus)
	h.panel.Press("id:launcher-brand")
	h.panel.Press("id:panel-content-actions")
	h.panel.Press("id:panel-action-detach")
	third := h.app.Surface("title:" + settingsview.Title)
	third.Press("id:panel-content-actions")
	third.Press("id:panel-action-end")
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if h.canceled.Load() != 2 || h.app.Quits != 0 || launcherPanel(t, h.app).Config().ID != panelID {
		t.Fatal("菜单结束应只结束当前设置，保留宿主及原启动器")
	}
}

// TestSettingsDetachedThemeDoesNotEndSession 窗口仍打开时，保存主题不能被误当成正文结束。
func TestSettingsDetachedThemeDoesNotEndSession(t *testing.T) {
	h := startSettingsWindowHarness(t)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	first := h.app.Surface("title:" + settingsview.Title)
	first.Find("id:app-settings-theme")
	// 保存共享主题 KV 不得销毁仍打开的唯一正文，也不应提前取消预览。
	first.Focus("id:app-settings-theme")
	first.Key("down")
	first.Key("down")
	first.Key("down")
	first.Key("enter")
	if value, ok := h.app.Storage().GetItem("appearance"); !ok || value != "dark" {
		t.Fatalf("测试未真正保存不同主题：value=%q，exists=%v", value, ok)
	}
	first.Find("id:app-settings-theme >> text:深色")
	if h.canceled.Load() != 0 || len(settingsWindows(t, h.app)) != 1 {
		t.Fatalf("保存主题提前结束了仍然打开的设置实例：取消 %d 次", h.canceled.Load())
	}
	// 恢复系统主题仍须更新 KV，不因正文稳定挂载而保留过期选值。
	first.Focus("id:app-settings-theme")
	first.Key("down")
	first.Key("up")
	first.Key("up")
	first.Key("enter")
	if value, ok := h.app.Storage().GetItem("appearance"); ok {
		t.Fatalf("恢复系统主题未清除保存值：%q", value)
	}
	first.Find("id:app-settings-theme >> text:跟随系统")
	if !first.Close() {
		t.Fatal("关闭唯一设置失败")
	}
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if h.canceled.Load() != 1 || h.app.Quits != 0 {
		t.Fatalf("保存主题后丢失唯一设置的结束责任：取消 %d 次，退出 %d 次", h.canceled.Load(), h.app.Quits)
	}
}

// TestSettingsDetachedSurvivesPluginWindowEnd 覆盖同一原启动器先后分离设置与插件的组合生命周期。
// 设置页面、安装预览和取消责任不能跟随随后关闭的插件窗口；同一用例也可由原生宿主执行。
func TestSettingsDetachedSurvivesPluginWindowEnd(t *testing.T) {
	for _, page := range []string{"安装预览", "详情"} {
		t.Run(page, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				end  func(*testing.T, *nsgotest.Surface)
			}{
				{name: "Esc", end: func(_ *testing.T, surface *nsgotest.Surface) { surface.Key("Escape") }},
				{name: "Ctrl+Q", end: func(_ *testing.T, surface *nsgotest.Surface) { surface.Key("ctrl+q") }},
				{name: "菜单结束运行", end: func(_ *testing.T, surface *nsgotest.Surface) {
					surface.Press("id:plugin-panel-actions")
					surface.Press("id:plugin-action-exit")
				}},
				{name: "系统关闭", end: func(t *testing.T, surface *nsgotest.Surface) {
					t.Helper()
					if !surface.Close() {
						t.Fatal("插件独立窗口的系统关闭请求被拒绝")
					}
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := startSettingsLifecycleHarness(t)
					settingsWindow, pluginWindow, pluginSession := h.detachSettingsAndPlugin(t, page)
					before := h.installer.Snapshot()
					id := settingsWindow.Config().ID
					pageSelector := "id:app-settings-appearance"
					if page == "详情" {
						pageSelector = "id:plugin-detail"
					}
					pageID := settingsWindow.Find(pageSelector).ID
					tc.end(t, pluginWindow)
					h.app.Settle()
					requireSessionClosed(t, pluginSession)
					windows := settingsWindows(t, h.app)
					after := h.installer.Snapshot()
					t.Logf("插件%s后：设置窗口=%d，Cancel=%d，安装阶段=%s，预览=%v",
						tc.name, len(windows), h.canceled.Load(), after.Phase, after.Preview != nil)
					if len(windows) != 1 || windows[0].Config().ID != id || len(windowSurfaces(h.app)) != 1 {
						t.Fatal("结束插件连带销毁了独立设置，或额外创建了启动器")
					}
					if h.canceled.Load() != 0 || !reflect.DeepEqual(after, before) || h.app.Quits != 0 {
						t.Fatalf("结束插件改变了设置/安装生命周期：Cancel=%d，before=%+v，after=%+v，Quit=%d",
							h.canceled.Load(), before, after, h.app.Quits)
					}
					if settingsWindow.Find(pageSelector).ID != pageID {
						t.Fatal("结束插件重挂了设置原页面")
					}
					if page == "详情" {
						if settingsWindow.Find("id:plugin-detail-id").Text != hostTestPluginID {
							t.Fatal("结束插件丢失设置详情选择")
						}
					} else {
						settingsWindow.Press("id:app-settings-nav-plugins")
						settingsWindow.Find("id:plugin-preview")
					}
					// 已没有当前启动器；宿主设置入口仍聚焦同一单例，而非创建搜索窗。
					h.app.Post(h.host.showSettings)
					h.app.Settle()
					if len(windowSurfaces(h.app)) != 1 || h.app.Surface("title:"+settingsview.Title).Config().ID != id {
						t.Fatal("原启动器销毁后丢失了独立设置单例登记")
					}
					if !settingsWindow.Close() {
						t.Fatal("显式关闭独立设置失败")
					}
					h.app.WaitUntil(3*time.Second, func() bool {
						state := h.installer.Snapshot()
						return state.Phase == installflow.Idle && state.Preview == nil
					})
					if h.canceled.Load() != 1 || len(windowSurfaces(h.app)) != 0 || h.app.Quits != 0 {
						t.Fatalf("显式关闭设置必须且只取消一次：Cancel=%d，窗口=%d，Quit=%d",
							h.canceled.Load(), len(windowSurfaces(h.app)), h.app.Quits)
					}
					entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
					if err != nil || len(entries) != 0 {
						t.Fatalf("显式关闭设置未清理预览暂存：%v，%v", entries, err)
					}
				})
			}
		})
	}
}

// TestSettingsDetachedApplicationExitCleansResources 验证稳定所有权不会使独立窗或安装器逃逸应用清理。
func TestSettingsDetachedApplicationExitCleansResources(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("仅无头模式显式模拟引擎销毁；原生退出由平台释放应用图")
	}
	for _, tc := range []struct {
		name        string
		closePlugin bool
	}{
		{name: "插件仍运行"},
		{name: "插件已关闭", closePlugin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startSettingsLifecycleHarness(t)
			_, pluginWindow, pluginSession := h.detachSettingsAndPlugin(t, "安装预览")
			if tc.closePlugin && !pluginWindow.Close() {
				t.Fatal("关闭插件独立窗口失败")
			}
			if h.canceled.Load() != 0 || len(settingsWindows(t, h.app)) != 1 {
				t.Fatal("退出应用前设置应仍然存活且未取消预览")
			}
			h.quit(t)
			requireSessionClosed(t, pluginSession)
			state := h.installer.Snapshot()
			if len(windowSurfaces(h.app)) != 0 || h.canceled.Load() != 1 ||
				state.Phase != installflow.Closed || state.Preview != nil {
				t.Fatalf("应用退出未完整清理窗口、设置与安装器：窗口=%d，Cancel=%d，state=%+v",
					len(windowSurfaces(h.app)), h.canceled.Load(), state)
			}
			entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("应用退出未清理预览暂存：%v，%v", entries, err)
			}
			// 能再次打开同一隔离安装根，证明退出也释放了应用级 Store 锁。
			store, err := install.OpenStore(t.Context(), h.root)
			if err != nil {
				t.Fatalf("应用退出后安装根仍被占用：%v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestNativeDetachedSettingsResizesContent 检查原生窗口实际尺寸及安全控件留白。
// 原生拖动需要系统鼠标路径，不能用客户区 DragAt 代替。
func TestNativeDetachedSettingsResizesContent(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口尺寸")
	}
	h := startSettingsWindowHarness(t)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitUntil(3*time.Second, func() bool { return window.WindowState().Visible })
	before := window.WindowState().Frame
	beforeSize := window.Find("id:settings-detached").Bounds().Size
	window.Resize(900, 660)
	window.WaitUntil(3*time.Second, func() bool {
		size := window.Find("id:settings-detached").Bounds().Size
		return math.Abs(float64(size.Width-900)) <= 1 && size.Height > beforeSize.Height
	})
	// Frame 含原生边框；测试 Resize 还固定按普通标题栏换算，不能把请求值当成客户区尺寸。
	// 检查真实外框和客户区的增量一致，正文恰好填满客户区减去自绘顶栏后的空间。
	frame := window.WindowState().Frame
	size := window.Find("id:settings-detached").Bounds().Size
	header, body := window.Find("id:settings-detached-header").Bounds(), window.Find("id:app-settings").Bounds()
	if math.Abs(float64(frame.Width-before.Width-(size.Width-beforeSize.Width))) > 1 ||
		math.Abs(float64(frame.Height-before.Height-(size.Height-beforeSize.Height))) > 1 ||
		math.Abs(float64(body.Size.Width-size.Width)) > 1 ||
		math.Abs(float64(body.Size.Height+header.Size.Height-size.Height)) > 1 ||
		math.Abs(float64(body.Origin.Y-header.Size.Height)) > 1 {
		t.Fatalf("正文未跟随原生窗可用尺寸：frame=%+v，size=%v，header=%v，body=%v", frame, size, header, body)
	}
	t.Logf("原生外框 %+v → %+v；客户区 %v → %v", before, frame, beforeSize, size)
	window.Screenshot("settings-detach/resized")
	if !window.Close() || h.app.Quits != 0 {
		t.Fatal("原生关闭独立设置不应退出宿主")
	}
}

// TestSettingsDetachPreservesDetailWithoutPopup 保留详情选择，但不迁移旧正文的菜单与返回处理器。
func TestSettingsDetachPreservesDetailWithoutPopup(t *testing.T) {
	h := startHostInstallHarness(t)
	h.deliver(hostPluginPackage(t, "detail-detach.nspp", "1.0.0", nil))
	store := h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-confirm")
	h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
	h.surface.Press("id:plugin-install-done")
	h.surface.WaitFor("id:plugin-list", time.Second)
	h.surface.Press("id:plugin-record-" + hostTestPluginID)
	h.surface.Find("id:plugin-detail")
	h.surface.Press("id:plugin-detail-settings")
	h.surface.Find("id:plugin-detail-settings-popup")
	before := h.state(t)

	h.surface.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	window.Find("id:plugin-detail")
	if window.Find("id:plugin-detail-id").Text != hostTestPluginID ||
		window.Find("id:plugin-detail-version").Text != "1.0.0" ||
		window.Exists("id:plugin-detail-settings-popup") || window.Exists("id:plugin-risk-dialog") {
		t.Fatal("分离未保留详情选择，或迁移了旧正文的菜单与确认弹层")
	}
	h.surface.Find("id:launcher-header")

	// 再次请求设置复用原详情；主面板不生成第二份正文。
	h.app.Post(h.panel.Focus)
	h.surface.Press("id:launcher-brand")
	h.surface.Find("id:launcher-header")
	window.Find("id:plugin-detail")
	if len(settingsWindows(t, h.app)) != 1 || h.surface.Exists("id:app-settings") {
		t.Fatal("重复打开设置创建了第二份正文")
	}
	window.Key("Escape")
	window.Find("id:plugin-list")
	if state := h.state(t); state.Revision != before.Revision || len(store.Snapshot()) != 1 {
		t.Fatalf("详情分离或返回改变了已确认安装状态：%+v", state)
	}
	if !window.Close() {
		t.Fatal("关闭独立详情窗口失败")
	}
	h.surface.Key("ctrl+q")
	if h.app.Quits != 0 {
		t.Fatal("结束设置实例不应退出宿主")
	}
}

// TestPluginInstallDetachPreservesPreviewOwnership 使用真实 Store 验证跨窗重挂不取消或提交预览。
func TestPluginInstallDetachPreservesPreviewOwnership(t *testing.T) {
	h := startHostInstallHarness(t)
	h.deliver(hostPluginPackage(t, "detach.nspp", "1.0.0", nil))
	store := h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	before := h.state(t)
	h.surface.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	window.Find("id:plugin-preview")
	h.surface.Find("id:launcher-header")

	// 保存应用主题不能销毁独立正文并取消仍然待确认的真实预览。
	window.Press("id:app-settings-nav-appearance")
	window.Focus("id:app-settings-theme")
	window.Key("down")
	window.Key("down")
	window.Key("down")
	window.Key("enter")
	window.Press("id:app-settings-nav-plugins")
	window.Find("id:plugin-preview")
	if state := h.state(t); state.Preview == nil || state.Revision != before.Revision || len(store.Snapshot()) != 0 {
		t.Fatalf("分离改变了预览或安装结果：%+v", state)
	}

	// 再次打开只聚焦已有预览；关闭唯一设置才取消暂存，不另外保留主设置。
	h.app.Post(h.panel.Focus)
	h.surface.Press("id:launcher-brand")
	h.surface.Find("id:launcher-header")
	window.Find("id:plugin-preview")
	if len(settingsWindows(t, h.app)) != 1 || h.surface.Exists("id:app-settings") {
		t.Fatal("预览期间重复打开创建了第二份设置")
	}
	if !window.Close() {
		t.Fatal("独立设置关闭请求不应被宿主的隐藏策略拦截")
	}
	h.app.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
		return state.Phase == installflow.Idle && state.Preview == nil && err == nil && len(entries) == 0
	})
	if len(store.Snapshot()) != 0 || h.app.Quits != 0 {
		t.Fatal("结束唯一设置只应清理预览，不应提交安装或退出宿主")
	}
}

// TestPluginDetachedFilePickerReturnsToCurrentInstance 只验证生产选择器回调的目标路由。
// hook 不等同于 Windows 系统选择器实测。
func TestPluginDetachedFilePickerReturnsToCurrentInstance(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("选择器 hook 仅在无头模式可用")
	}
	h := startHostInstallHarness(t)
	h.surface.Press("id:launcher-brand")
	h.surface.Press("id:app-settings-nav-plugins")
	store := h.store(t)
	h.surface.WaitFor("id:plugin-list", 3*time.Second)
	h.surface.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	filename := hostPluginPackage(t, "picker.nspp", "1.0.0", nil)
	h.app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: filename}} }
	window.Press("id:plugin-import-more")
	window.Press("id:plugin-import-local")
	window.WaitFor("id:plugin-preview", 3*time.Second)
	if !h.surface.Exists("id:launcher-query") || h.surface.Exists("id:app-settings") || len(h.app.FilePicks) != 1 ||
		len(store.Snapshot()) != 0 {
		t.Fatal("独立设置的选择结果回流到主设置或被提前安装")
	}
	window.Key("ctrl+q")
	h.app.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		return state.Phase == installflow.Idle && state.Preview == nil
	})
}
