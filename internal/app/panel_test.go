package app

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestMainPanelWindowPositioning 检查普通窗口的尺寸与位置命令。
// 首次显示由内容布局居中；拖动后内容变化保持原点；隐藏/恢复只前置窗口。
// 无头环境只模拟平台报告；真实首帧、鼠标拖动及多屏/DPI 仍需 Windows 实机验证。
func TestMainPanelWindowPositioning(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("平台环境报告与命令记录仅在无头模式断言")
	}
	// 负坐标及非零工作区顶边只验证坐标合同，不表示实际多屏已验收。
	area := core.Bounds{Origin: core.Point{X: -1600, Y: 40}, Size: core.Size{Width: 1600, Height: 960}}
	var panel *mainPanel
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		mode := core.NewSignal(cx, panelModeLauncher)
		showSettings := func() { showPanelMode(panel, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(panel, mode, panelModeLauncher) }
		index := search.NewIndex(nil)
		panel = openLauncherPanel(cx, New(nil, nil, nil, nil, nil).panelContent(
			func() *search.Index { return index }, core.MustParseSVG(brandSVG), mode,
			settingsview.Options{}, nil, showSettings, showLauncher, func() *mainPanel { return panel }, nil,
		))
		// App.Window 只公开主窗口记录；此标记仅用于读取测试窗口的公开命令。
		desktop.SetMainWindow(cx, panel.Window)
		panel.Focus()
	}, nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, CanPlaceWindows: true,
		Displays:  []core.DisplayInfo{{ID: "test", Frame: area, VisibleFrame: area, Scale: 1, Main: true}},
		DisplayID: "test",
	}))
	surface := launcherPanel(t, app)
	surface.Find("id:launcher-query")
	// 布局回调设置窗口尺寸的命令在下一帧发出。
	app.Settle()

	near := func(a, b core.Points) bool { return math.Abs(float64(a-b)) <= 1 }
	// 首次显示：卡片布局后设置窗口尺寸并在工作区内居中，不登记 panel 锚点。
	baseHeight := launcher.HeaderHeight
	var first *nsgotest.WindowRequest
	for i := range app.Window {
		switch request := &app.Window[i]; request.Action {
		case nsgotest.WindowSetAnchor:
			t.Fatalf("普通窗口不应再登记 panel 锚点：%+v", request)
		case nsgotest.WindowSetFrame:
			first = request
		}
	}
	if first == nil {
		t.Fatal("首次布局没有设置窗口尺寸")
	}
	centerX := area.Origin.X + (area.Size.Width-launcher.PanelWidth)/2
	centerY := area.Origin.Y + (area.Size.Height-baseHeight)/2
	if first.Frame.Width != launcher.PanelWidth || !near(first.Frame.Height, baseHeight) ||
		!near(first.Frame.X, centerX) || !near(first.Frame.Y, centerY) {
		t.Fatalf("首次显示 Frame = %+v，期望居中的 %v×%v", first.Frame, launcher.PanelWidth, baseHeight)
	}

	// 平台发布拖动结果后，后续布局不再改写可见窗口位置。
	target := core.WindowFrame{
		X: area.Origin.X + 200, Y: area.Origin.Y + 120,
		Width: launcher.PanelWidth, Height: baseHeight, Move: true,
	}
	start := len(app.Window)
	app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowFrame = target })
	app.Settle()
	for _, request := range app.Window[start:] {
		if request.Action == nsgotest.WindowSetFrame || request.Action == nsgotest.WindowSetAnchor {
			t.Fatalf("拖动结果不应被位置恢复改写：%+v", request)
		}
	}

	// 设置正文增高沿用当前原点，仅改变高度。
	start = len(app.Window)
	surface.Press("id:launcher-brand")
	surface.Find("id:app-settings-theme")
	app.Settle()
	var grown *nsgotest.WindowRequest
	for i := range app.Window[start:] {
		if request := &app.Window[start+i]; request.Action == nsgotest.WindowSetFrame {
			grown = request
		}
	}
	if grown == nil || !near(grown.Frame.X, target.X) || !near(grown.Frame.Y, target.Y) ||
		!near(grown.Frame.Height, baseHeight+settingsview.Height) {
		t.Fatalf("设置增高 Frame = %+v，期望原点 %v,%v 与高度 %v", grown, target.X, target.Y, baseHeight+settingsview.Height)
	}

	// 隐藏期间未知的 Frame 不得触发移动；恢复只前置窗口。
	start = len(app.Window)
	app.Post(panel.Hide)
	app.Settle()
	for _, request := range app.Window[start:] {
		if request.Action == nsgotest.WindowOrderFront || request.Action == nsgotest.WindowShow {
			t.Fatal("隐藏不得因输入或位置复位再次显示窗口")
		}
	}
	app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowFrame = core.WindowFrame{} })
	start = len(app.Window)
	app.Post(panel.Toggle)
	app.Settle()
	var actions []nsgotest.WindowAction
	for _, request := range app.Window[start:] {
		switch request.Action {
		case nsgotest.WindowOrderFront:
			actions = append(actions, request.Action)
		case nsgotest.WindowSetFrame, nsgotest.WindowSetAnchor, nsgotest.WindowShow:
			t.Fatalf("恢复只能前置已有窗口，不能追加显示或移动：%+v", request)
		}
	}
	if !slices.Equal(actions, []nsgotest.WindowAction{nsgotest.WindowOrderFront}) {
		t.Fatalf("恢复时序 = %v，期望仅 orderFront", actions)
	}
}

// TestNativeSettingsPanelResizesInPlaceAndStaysInWorkArea 检查真实 Frame，而非配置上限。
// 空间足够时只增高同一面板；底边空间不足时上移，返回后仍保留搜索输入焦点。
func TestNativeSettingsPanelResizesInPlaceAndStaysInWorkArea(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生面板与显示器工作区")
	}
	const (
		wait                  = 2 * time.Second
		tolerance core.Points = 1 // 容许原生 DPI 换算中的像素取整。
	)
	var view *core.Scope
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		mode := core.NewSignal(cx, panelModeLauncher)
		var panel *mainPanel
		showSettings := func() { showPanelMode(panel, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(panel, mode, panelModeLauncher) }
		index := search.NewIndex(nil)
		content := New(nil, nil, nil, nil, nil).panelContent(
			func() *search.Index { return index }, core.MustParseSVG(brandSVG), mode,
			settingsview.Options{}, nil, showSettings, showLauncher, func() *mainPanel { return panel }, nil,
		)
		panel = openLauncherPanel(cx, func(scope *core.Scope) core.Node {
			view = scope
			return content(scope)
		})
		panel.Focus()
	}, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	panel := launcherPanel(t, app)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Visible })
	panel.Find("id:launcher-query")
	id := panel.Config().ID

	workArea := make(chan core.Bounds, 1)
	var insets core.Size
	panel.Post(func() {
		workArea <- view.Env().Display().VisibleFrame
		insets = launcher.WindowInsets(view)
	})
	panel.Settle()
	var area core.Bounds
	select {
	case area = <-workArea:
	default:
		t.Fatal("未能读取主面板的显示器工作区")
	}
	clientSettingsHeight := settingsview.Height + launcher.HeaderHeight
	settingsHeight := clientSettingsHeight + insets.Height
	if area.Size.Width < launcher.PanelWidth+insets.Width || area.Size.Height < settingsHeight+20 {
		t.Skipf("工作区 %v 不足以验证设置设计尺寸和原点保持", area)
	}
	near := func(a, b core.Points) bool { return math.Abs(float64(a-b)) <= float64(tolerance) }
	initial := panel.WindowState().Frame
	checkIdentity := func() {
		t.Helper()
		if current := launcherPanel(t, app).Config(); current.ID != id || current.Kind != nsgotest.SurfaceWindow {
			t.Fatalf("设置切换后未复用原窗口：%+v", current)
		}
		for _, surface := range app.Surfaces() {
			if surface.Config().Kind == nsgotest.SurfaceWindow && surface.Config().ID != id {
				t.Fatalf("设置切换额外创建了独立窗口：%+v", surface.Config())
			}
		}
	}

	for _, stage := range []struct {
		name       string
		y          core.Points
		keepOrigin bool
	}{
		{name: "空间足够", y: area.Origin.Y + 10, keepOrigin: true},
		{name: "靠近工作区底边", y: area.Origin.Y + area.Size.Height - initial.Height - 2},
	} {
		t.Logf("阶段：%s", stage.name)
		target := core.WindowFrame{
			X: area.Origin.X + (area.Size.Width-initial.Width)/2,
			Y: stage.y, Move: true,
		}
		panel.Post(func() { desktop.SetWindowFrame(view, target) })
		panel.WaitUntil(wait, func() bool {
			frame := panel.WindowState().Frame
			return near(frame.X, target.X) && near(frame.Y, target.Y)
		})
		before := panel.WindowState().Frame
		panel.Press("id:launcher-brand")
		panel.Find("id:app-settings-theme")
		panel.WaitUntil(wait, func() bool { return near(panel.WindowState().Frame.Height, settingsHeight) })
		// 在原生尺寸发布后等工作区约束完成；不把短暂越界误判为最终位置。
		panel.WaitUntil(wait, func() bool {
			frame := panel.WindowState().Frame
			return frame.Y >= area.Origin.Y-tolerance &&
				frame.Y+frame.Height <= area.Origin.Y+area.Size.Height+tolerance
		})
		after := panel.WindowState().Frame
		card := panel.Find("id:launcher-panel").Bounds()
		if !near(after.Width, before.Width) || !near(after.Width, launcher.PanelWidth+insets.Width) || !near(after.X, before.X) {
			t.Fatalf("设置模式改变了主面板宽度或横坐标：之前 %+v，之后 %+v", before, after)
		}
		if card.Origin != (core.Point{}) || !near(card.Size.Width, launcher.PanelWidth) || !near(card.Size.Height, clientSettingsHeight) {
			t.Fatalf("设置正文未铺满设计客户区：%+v", card)
		}
		if stage.keepOrigin && !near(after.Y, before.Y) {
			t.Fatalf("工作区足够时设置模式改变了原点：之前 %+v，之后 %+v", before, after)
		}
		if !stage.keepOrigin && after.Y >= before.Y-tolerance {
			t.Fatalf("工作区底边空间不足却未上移：之前 %+v，之后 %+v", before, after)
		}
		checkIdentity()
		t.Logf("搜索 Frame=%+v；设置 Frame=%+v；工作区=%+v", before, after, area)

		panel.Press("id:panel-content-back")
		panel.WaitUntil(wait, func() bool { return near(panel.WindowState().Frame.Height, initial.Height) })
		returned := panel.WindowState().Frame
		if !near(returned.Width, before.Width) || !near(returned.X, after.X) || !near(returned.Y, after.Y) {
			t.Fatalf("返回搜索改变了宽度或重新定位原点：设置 %+v，返回 %+v", after, returned)
		}
		if !panel.WindowState().Visible || !panel.Find("id:launcher-query").Focused {
			t.Fatal("返回搜索后面板应保持可见且输入框保有焦点")
		}
		checkIdentity()
	}
}

// TestNativeSettingsPanelRestoresOriginAfterHide 检查真实原生隐藏和与快捷键同路径的再次唤起。
// 自动化不模拟前台权限：真实失焦与物理快捷键另由实机交互验证。
func TestNativeSettingsPanelRestoresOriginAfterHide(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口")
	}
	const wait = 3 * time.Second
	var toggle, hide func()
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		mode := core.NewSignal(cx, panelModeLauncher)
		var panel *mainPanel
		showSettings := func() { showPanelMode(panel, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(panel, mode, panelModeLauncher) }
		index := search.NewIndex(nil)
		panel = openLauncherPanel(cx, New(nil, nil, nil, nil, nil).panelContent(
			func() *search.Index { return index },
			core.MustParseSVG(brandSVG),
			mode,
			settingsview.Options{},
			nil,
			showSettings,
			showLauncher,
			func() *mainPanel { return panel }, nil,
		))
		toggle = panel.Toggle // 与正式快捷键回调保持同一唤起路径。
		hide = panel.Hide
		panel.Focus()
	}, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	panel := launcherPanel(t, app)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Visible })
	panel.Find("id:launcher-query")
	panel.Press("id:launcher-brand")
	panel.Find("id:app-settings-theme")
	panel.Settle()
	before := panel.WindowState().Frame
	id := panel.Config().ID

	app.Post(hide)
	panel.WaitUntil(wait, func() bool { return !panel.WindowState().Visible })
	app.Post(toggle)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Visible })
	panel.Find("id:app-settings-theme")
	after := panel.WindowState().Frame
	t.Logf("设置隐藏恢复：隐藏前 %+v；恢复后 %+v", before, after)
	if math.Abs(float64(after.X-before.X)) > 1 || math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Fatalf("设置隐藏后唤起改变了原点：隐藏前 %+v；恢复后 %+v", before, after)
	}
	if panel.Config().ID != id || math.Abs(float64(after.Height-before.Height)) > 1 {
		t.Fatal("恢复应保留原设置面板及正文高度")
	}
}
