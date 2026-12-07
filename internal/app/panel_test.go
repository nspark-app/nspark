package app

import (
	"math"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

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
			settingsview.Options{}, showSettings, showLauncher,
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
			showSettings,
			showLauncher,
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
