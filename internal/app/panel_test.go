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

// TestMainPanelRestoresPositionBeforeShow 检查应用发出的定位时序，不用最终 Frame 掩盖闪动。
// 无头环境只模拟平台报告；真实首帧、鼠标拖动及多屏/DPI 仍需 Windows 实机验证。
func TestMainPanelRestoresPositionBeforeShow(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("平台环境报告与命令记录仅在无头模式断言")
	}
	for _, tc := range []struct {
		name     string
		settings bool
	}{
		{name: "启动器"},
		{name: "内嵌设置", settings: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
					settingsview.Options{}, nil, showSettings, showLauncher, func() *mainPanel { return panel },
				))
				// App.Window 只公开主窗口记录；此标记仅用于读取测试面板的公开命令。
				desktop.SetMainWindow(cx, panel.Window)
				panel.Focus()
			}, nsgotest.Environment(core.Environment{
				OS: core.OSWindows, Idiom: core.IdiomDesktop, CanPlaceWindows: true,
				Displays:  []core.DisplayInfo{{ID: "test", Frame: area, VisibleFrame: area, Scale: 1, Main: true}},
				DisplayID: "test",
			}))
			surface := launcherPanel(t, app)
			surface.Find("id:launcher-query")
			for _, request := range app.Window {
				if request.Action == nsgotest.WindowSetAnchor || request.Action == nsgotest.WindowSetFrame {
					t.Fatalf("首次显示应使用平台默认定位，不能恢复历史位置：%+v", request)
				}
			}
			height := launcher.HeaderHeight + 2*launcher.PanelShadowInset
			if tc.settings {
				surface.Press("id:launcher-brand")
				surface.Find("id:app-settings-theme")
				height += settingsview.Height
			}
			for i := range 3 {
				target := core.WindowFrame{
					X: area.Origin.X + 200 + core.Points(i)*20, Y: area.Origin.Y + 30 + core.Points(i)*10,
					Width: launcher.PanelOuterWidth, Height: height, Move: true,
				}
				// 平台发布拖动结果后只允许一次锚点同步，继续 settle 不应产生反馈循环。
				start := len(app.Window)
				app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowFrame = target })
				anchors := 0
				for _, request := range app.Window[start:] {
					if request.Action == nsgotest.WindowSetAnchor {
						anchors++
					}
					if request.Action == nsgotest.WindowSetFrame {
						t.Fatal("合法工作区内的拖动不应被位置恢复改写")
					}
				}
				if (i == 0 && anchors != 0) || (i > 0 && anchors != 1) {
					t.Fatalf("拖动结果应稳定同步定位锚点，第 %d 次记录 %d 次", i+1, anchors)
				}
				stable := len(app.Window)
				app.Settle()
				if len(app.Window) != stable {
					t.Fatal("相同平台 Frame 反复产生定位命令")
				}

				start = len(app.Window)
				app.Post(panel.Hide)
				app.Settle()
				for _, request := range app.Window[start:] {
					if request.Action == nsgotest.WindowOrderFront || request.Action == nsgotest.WindowShow {
						t.Fatal("隐藏不得因输入或位置复位再次显示窗口")
					}
				}
				// 隐藏期间未知的 Frame 不得覆盖最后一个可见位置。
				app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowFrame = core.WindowFrame{} })
				start = len(app.Window)
				app.Post(panel.Toggle)
				app.Settle()
				var actions []nsgotest.WindowAction
				for _, request := range app.Window[start:] {
					switch request.Action {
					case nsgotest.WindowSetAnchor:
						expected := core.Bounds{
							Origin: core.Point{X: target.X, Y: area.Origin.Y - 6},
							Size:   core.Size{Width: target.Width, Height: target.Y - area.Origin.Y},
						}
						if request.AnchorBounds != expected {
							t.Fatalf("恢复锚点未使用最后可见位置：得到 %+v，期望 %+v", request.AnchorBounds, expected)
						}
						actions = append(actions, request.Action)
					case nsgotest.WindowOrderFront:
						actions = append(actions, request.Action)
					case nsgotest.WindowSetFrame, nsgotest.WindowShow:
						t.Fatalf("恢复只能先登记锚点再前置，不能追加显示或移动：%+v", request)
					}
				}
				if !slices.Equal(actions, []nsgotest.WindowAction{nsgotest.WindowSetAnchor, nsgotest.WindowOrderFront}) {
					t.Fatalf("恢复时序 = %v，期望先 setAnchor 后 orderFront", actions)
				}
			}
		})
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
			settingsview.Options{}, nil, showSettings, showLauncher, func() *mainPanel { return panel },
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
	panel.Post(func() { workArea <- view.Env().Display().VisibleFrame })
	panel.Settle()
	var area core.Bounds
	select {
	case area = <-workArea:
	default:
		t.Fatal("未能读取主面板的显示器工作区")
	}
	settingsHeight := settingsview.Height + launcher.HeaderHeight + 2*launcher.PanelShadowInset
	if area.Size.Width < launcher.PanelOuterWidth || area.Size.Height < settingsHeight+20 {
		t.Skipf("工作区 %v 不足以验证设置设计尺寸和原点保持", area)
	}
	near := func(a, b core.Points) bool { return math.Abs(float64(a-b)) <= float64(tolerance) }
	initial := panel.WindowState().Frame
	checkIdentity := func() {
		t.Helper()
		if current := launcherPanel(t, app).Config(); current.ID != id || current.Kind != nsgotest.SurfacePanel {
			t.Fatalf("设置切换后未复用原面板：%+v", current)
		}
		for _, surface := range app.Surfaces() {
			if surface.Config().Kind == nsgotest.SurfaceWindow {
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
		if !near(after.Width, before.Width) || !near(after.Width, launcher.PanelOuterWidth) || !near(after.X, before.X) {
			t.Fatalf("设置模式改变了主面板宽度或横坐标：之前 %+v，之后 %+v", before, after)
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
			func() *mainPanel { return panel },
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
