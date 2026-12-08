package app

import (
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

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
			func() *mainPanel { return h.main },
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
	first.Press("id:panel-content-actions")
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
	h.deliver(hostPluginPackage(t, "detail-detach.nspark", "1.0.0", nil))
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
	h.deliver(hostPluginPackage(t, "detach.nspark", "1.0.0", nil))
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
	filename := hostPluginPackage(t, "picker.nspark", "1.0.0", nil)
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
