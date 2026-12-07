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
			options, showSettings, showLauncher,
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
		if surface.Config().Kind == nsgotest.SurfaceWindow {
			windows = append(windows, surface)
		}
	}
	return windows
}

// TestSettingsDetachKeyboardMenuAndIndependentNavigation 在同一宿主内验证多开与三种结束入口。
// 原生 Surface 的断言绑定父 testing.T，因此阶段共享一个应用，不在子测试间复用它。
func TestSettingsDetachKeyboardMenuAndIndependentNavigation(t *testing.T) {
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
	h.panel.Find("id:launcher-query")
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

	// 重新打开同一内置设置，再通过菜单分离；各实例拥有独立的分组导航。
	h.app.Post(h.main.Focus)
	h.panel.Press("id:launcher-brand")
	h.panel.Press("id:app-settings-nav-plugins")
	h.panel.Press("id:panel-content-actions")
	h.panel.Press("id:panel-action-detach")
	windows := settingsWindows(t, h.app)
	if len(windows) != 2 || windows[0].Config().ID == windows[1].Config().ID {
		t.Fatalf("再次分离应创建第二个实例，实际窗口 %d 个", len(windows))
	}
	second := windows[1]
	second.Find("id:plugin-import-more")
	first.Find("id:app-settings-appearance")
	second.Press("id:app-settings-nav-appearance")
	first.Press("id:app-settings-nav-plugins")
	first.Find("id:plugin-import-more")
	second.Find("id:app-settings-appearance")
	h.panel.Find("id:launcher-query")
	if h.panel.Config().ID != panelID || h.canceled.Load() != 0 {
		t.Fatal("多次分离不应替换主面板或取消其它设置实例")
	}

	// 独立窗口不提供返回搜索或再次分离的菜单项，也不重复登记 Ctrl+D。
	second.Press("id:panel-content-actions")
	second.Find("id:panel-action-end")
	if second.Exists("id:panel-action-back") || second.Exists("id:panel-action-detach") {
		t.Fatal("独立设置不应显示无效的返回或再次分离操作")
	}
	second.Key("Escape")
	second.Key("ctrl+d")
	if len(settingsWindows(t, h.app)) != 2 {
		t.Fatal("独立设置不应再次分离")
	}

	if !first.Close() || h.canceled.Load() != 0 {
		t.Fatal("关闭一个独立实例不应取消另一个实例的安装预览")
	}
	second.Key("ctrl+q")
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if got := h.canceled.Load(); got != 1 {
		t.Fatalf("最后一个设置实例结束时应只取消一次，实际 %d 次", got)
	}

	h.app.Post(h.main.Focus)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	third := h.app.Surface("title:" + settingsview.Title)
	third.Press("id:panel-content-actions")
	third.Press("id:panel-action-end")
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if h.canceled.Load() != 2 || h.app.Quits != 0 || launcherPanel(t, h.app).Config().ID != panelID {
		t.Fatal("菜单结束应只结束当前设置，保留宿主及原启动器")
	}
}

// TestSettingsDetachedThemeDoesNotEndInstances 窗口仍打开时，保存主题不能被误当成正文结束。
func TestSettingsDetachedThemeDoesNotEndInstances(t *testing.T) {
	h := startSettingsWindowHarness(t)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	first := h.app.Surface("title:" + settingsview.Title)
	first.Find("id:app-settings-theme")
	h.app.Post(h.main.Focus)
	h.panel.Press("id:launcher-brand")
	h.panel.Key("ctrl+d")
	windows := settingsWindows(t, h.app)
	if len(windows) != 2 {
		t.Fatalf("预期两个独立设置，实际 %d 个", len(windows))
	}
	second := windows[1]
	second.Find("id:app-settings-theme")

	// 主题 KV 是应用级数据；任一实例保存都不能销毁其它实例的稳定正文。
	first.Focus("id:app-settings-theme")
	first.Key("down")
	first.Key("down")
	first.Key("down")
	first.Key("enter")
	if value, ok := h.app.Storage().GetItem("appearance"); !ok || value != "dark" {
		t.Fatalf("测试未真正保存不同主题：value=%q，exists=%v", value, ok)
	}
	first.Find("id:app-settings-theme")
	second.Find("id:app-settings-theme >> text:深色")
	if h.canceled.Load() != 0 || len(settingsWindows(t, h.app)) != 2 {
		t.Fatalf("保存主题提前结束了仍然打开的设置实例：取消 %d 次", h.canceled.Load())
	}
	// 第二个窗口选择回系统主题时必须真正更新共享 KV，而不因过期选择值被吞掉。
	second.Focus("id:app-settings-theme")
	second.Key("down")
	second.Key("up")
	second.Key("up")
	second.Key("enter")
	if value, ok := h.app.Storage().GetItem("appearance"); ok {
		t.Fatalf("另一个实例恢复系统主题未清除保存值：%q", value)
	}
	first.Find("id:app-settings-theme >> text:跟随系统")
	if !first.Close() || h.canceled.Load() != 0 {
		t.Fatal("关闭一个实例不应结束另一个仍打开的设置")
	}
	second.Key("ctrl+q")
	h.app.WaitUntil(time.Second, func() bool { return len(settingsWindows(t, h.app)) == 0 })
	if h.canceled.Load() != 1 || h.app.Quits != 0 {
		t.Fatalf("保存主题后丢失最后实例的结束责任：取消 %d 次，退出 %d 次", h.canceled.Load(), h.app.Quits)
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
	h.surface.Find("id:launcher-query")

	// 再开的主设置拥有新页面选择；独立窗口的返回只处理其自己的详情。
	h.app.Post(h.panel.Focus)
	h.surface.Press("id:launcher-brand")
	h.surface.Find("id:plugin-list")
	if h.surface.Exists("id:plugin-detail") {
		t.Fatal("新设置实例复用了独立窗口的详情选择")
	}
	window.Key("Escape")
	window.Find("id:plugin-list")
	h.surface.Find("id:plugin-list")
	if state := h.state(t); state.Revision != before.Revision || len(store.Snapshot()) != 1 || store.Snapshot()[0].Enabled {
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
	h.surface.Find("id:launcher-query")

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

	// 主面板再次打开时复用同一应用级预览；关闭独立实例不能清理它。
	h.app.Post(h.panel.Focus)
	h.surface.Press("id:launcher-brand")
	h.surface.Find("id:plugin-preview")
	if !window.Close() {
		t.Fatal("独立设置关闭请求不应被宿主的隐藏策略拦截")
	}
	h.surface.Find("id:plugin-preview")
	if state := h.state(t); state.Preview == nil || state.Revision != before.Revision {
		t.Fatalf("关闭其它实例取消了主面板的预览：%+v", state)
	}
	h.surface.Key("ctrl+q")
	h.app.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
		return state.Phase == installflow.Idle && state.Preview == nil && err == nil && len(entries) == 0
	})
	if len(store.Snapshot()) != 0 || h.app.Quits != 0 {
		t.Fatal("结束最后实例只应清理预览，不应提交安装或退出宿主")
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
