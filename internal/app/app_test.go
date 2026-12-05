package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

// TestMain 为 Windows 原生面板用例注册 NSGo 测试入口。
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestLauncherTrayAndQuit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("托盘点击模拟只在无头模式可用")
	}
	a := startTestApp(t, t.Context(), nil, noApplications, nsgotest.HotKeyTaken("alt+space"))
	panel := launcherPanel(t, a)
	if !panel.Config().HideOnBlur || !panel.Exists("id:launcher-query") {
		t.Fatal("启动器应在原生失焦隐藏面板内显示搜索框")
	}
	if panel.Close() {
		t.Fatal("关闭请求不应销毁启动器面板")
	}

	a.ClickTrayTitle("NSpark", core.MouseButtonRight)
	if !slices.ContainsFunc(a.PopupMenu, func(item nsgotest.MenuItem) bool {
		return item.Label == "Alt+Space 已被占用" && item.Disabled
	}) {
		t.Fatal("托盘未报告全局快捷键冲突")
	}
	a.ChoosePopup("打开 NSpark")
	if a.Quits != 0 {
		t.Fatal("唤起启动器不应退出宿主")
	}

	a.ClickTrayTitle("NSpark", core.MouseButtonRight)
	a.ChoosePopup("退出 NSpark")
	if a.Quits != 1 {
		t.Fatalf("退出请求次数 = %d，期望 1", a.Quits)
	}
}

func TestNativeLauncherCloseHidesPanel(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 NSGo Windows 原生窗口状态")
	}
	a := startTestApp(t, t.Context(), nil, noApplications)
	panel := launcherPanel(t, a)
	panel.WaitUntil(time.Second, func() bool { return panel.WindowState().Visible })
	if panel.Close() {
		t.Fatal("关闭请求不应销毁启动器面板")
	}
	panel.WaitUntil(time.Second, func() bool { return !panel.WindowState().Visible })
	if launcherPanel(t, a) != panel {
		t.Fatal("隐藏后应保留原面板供下次唤起")
	}
}

func TestNativeLauncherFitsContent(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口尺寸")
	}
	const (
		query  = "id:launcher-query"
		expand = "id:launcher-expand"
		wait   = 2 * time.Second
	)
	// 展开后超过高度上限，用真实窗口验证结果区滚动而不是面板继续长高。
	entries := make([]search.Entry, 60)
	for i := range entries {
		name := fmt.Sprintf("Tool %02d", i+1)
		entries[i] = search.Entry{ID: name, Title: name, Kind: search.Setting}
	}
	a := startTestApp(t, t.Context(), entries, noApplications)
	panel := launcherPanel(t, a)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Visible })
	panel.Find("id:launcher-brand")
	initial := panel.WindowState().Frame
	if initial.Height <= 0 || initial.Height > 52 {
		t.Fatalf("首次打开只有搜索栏，原生高度却为 %v", initial.Height)
	}

	panel.Type(query, "tool")
	panel.Find(expand)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > initial.Height })
	collapsed := panel.WindowState().Frame

	panel.Press(expand)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > collapsed.Height })
	if expanded := panel.WindowState().Frame; expanded.Width != initial.Width || expanded.Height > 521 {
		t.Errorf("展开只能在窗口尺寸上限内增加高度，实际尺寸 = %v", expanded)
	}

	panel.Key("Shift+Tab")
	last := panel.Find("role:option Tool 60")
	viewport := panel.Find("id:launcher-results").Bounds()
	if bounds := last.Bounds(); !last.Props.Selected || bounds.Origin.Y < viewport.Origin.Y ||
		bounds.Origin.Y+bounds.Size.Height > viewport.Origin.Y+viewport.Size.Height+1 {
		t.Fatalf("反向循环应选中末项并滚动到可见区：末项 %v，可见区 %v", bounds, viewport)
	}

	panel.Press(expand)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height == collapsed.Height })
	panel.Key("Escape")
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height == initial.Height })
	if !panel.WindowState().Visible || !panel.Find(query).Focused {
		t.Fatal("清空查询后应保持窗口可见且搜索框仍有焦点")
	}
}

func TestNativeLauncherExpansionStaysInWorkArea(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口及显示器工作区")
	}
	const (
		query                 = "id:launcher-query"
		expand                = "id:launcher-expand"
		wait                  = 2 * time.Second
		bottomGap core.Points = 2
		tolerance core.Points = 1 // 允许 Windows 按 DPI 换算时的像素取整。
	)
	entries := make([]search.Entry, 60)
	for i := range entries {
		name := fmt.Sprintf("Tool %02d", i+1)
		entries[i] = search.Entry{ID: name, Title: name, Kind: search.Setting}
	}

	// 复用宿主的面板构造，只在内容回调中捕获供图线程使用的面板 Scope。
	var panelScope *core.Scope
	a := nsgotest.StartApp(t, func(cx *core.Scope) {
		panel := openLauncherPanel(cx, func(view *core.Scope) core.Node {
			panelScope = view
			return launcher.View(view, launcher.Options{
				Entries: func() []search.Entry { return entries },
				Brand:   core.MustParseSVG(brandSVG),
			})
		})
		panel.Focus()
	}, nsgotest.Environment(core.Environment{ReduceMotion: true})) // 禁用动画，不覆盖系统显示器信息。
	panel := launcherPanel(t, a)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Visible })

	readWorkArea := func() core.Bounds {
		t.Helper()
		area := make(chan core.Bounds, 1)
		panel.Post(func() { area <- panelScope.Env().Display().VisibleFrame })
		panel.Settle()
		select {
		case bounds := <-area:
			return bounds
		default:
			t.Fatal("未能从面板 Scope 读取显示器工作区")
			return core.Bounds{}
		}
	}
	near := func(a, b core.Points) bool { return math.Abs(float64(a-b)) <= float64(tolerance) }
	checkPanel := func(stage string, state nsgotest.WindowState, area core.Bounds) {
		t.Helper()
		f := state.Frame
		inX := f.X >= area.Origin.X-tolerance && f.X+f.Width <= area.Origin.X+area.Size.Width+tolerance
		inY := f.Y >= area.Origin.Y-tolerance && f.Y+f.Height <= area.Origin.Y+area.Size.Height+tolerance
		if !f.Move || !inX || !inY {
			t.Errorf("%s后窗口超出工作区：窗口 %+v，工作区 %+v", stage, f, area)
		}
		// 原生测试可向非前台窗口发按键；这里验证窗口未隐藏、面板内的输入焦点未丢失。
		if !state.Visible || !panel.Find(query).Focused {
			t.Fatalf("%s后窗口应保持可见且搜索框保有焦点：%+v", stage, state)
		}
	}

	area := readWorkArea()
	if area.Size.Width < launcher.PanelWidth || area.Size.Height < launcher.PanelMaxHeight {
		t.Skipf("Windows 工作区 %v 不足以容纳 %v×%v pt 的展开面板", area.Size, launcher.PanelWidth, launcher.PanelMaxHeight)
	}
	initial := panel.WindowState().Frame
	panel.Type(query, "tool")
	panel.WaitFor(expand, wait)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > initial.Height })
	collapsed := panel.WindowState().Frame

	// 横向居中，收起时底边仍在工作区内；原地增高则必然越过底边。
	bottom := area.Origin.Y + area.Size.Height
	target := core.WindowFrame{
		X:     area.Origin.X + (area.Size.Width-collapsed.Width)/2,
		Y:     bottom - collapsed.Height - bottomGap,
		Move:  true,
		Width: collapsed.Width, Height: collapsed.Height,
	}
	panel.Post(func() { desktop.SetWindowFrame(panelScope, target) })
	placed := panel.WindowState()
	if f := placed.Frame; !near(f.X, target.X) || !near(f.Y, target.Y) || !near(f.Height, target.Height) {
		t.Fatalf("未能将收起的窗口移至工作区底部：窗口 %+v，目标 %+v", f, target)
	}
	checkPanel("移至底部", placed, area)

	panel.Press(expand)
	// 用移动后的实际原点证明展开高度在原位放不下，而不是仅观察到一次取整变化。
	roomBelow := bottom - placed.Frame.Y
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > roomBelow+tolerance })
	expanded := panel.WindowState()
	if !near(expanded.Frame.Width, placed.Frame.Width) {
		t.Errorf("展开不应改变窗口宽度：展开 %v，收起 %v", expanded.Frame.Width, placed.Frame.Width)
	}
	checkPanel("展开", expanded, readWorkArea())

	panel.Press(expand)
	panel.WaitUntil(wait, func() bool { return near(panel.WindowState().Frame.Height, placed.Frame.Height) })
	checkPanel("收起", panel.WindowState(), readWorkArea())
}

func TestSettingsRemainSearchableWhenAppScanReturnsPartialResults(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例在无头模式控制开始菜单扫描的完成时机")
	}
	settings := []search.Entry{{ID: "sound", Title: "声音设置", Kind: search.Setting}}
	release := make(chan struct{})
	a := startTestApp(t, t.Context(), settings, func(ctx context.Context) ([]search.Entry, error) {
		select {
		case <-release:
			return []search.Entry{{ID: "editor", Title: "文字编辑器"}}, context.DeadlineExceeded
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	panel := launcherPanel(t, a)

	// 应用索引仍在加载时，设置结果应独立可用。
	panel.Type("id:launcher-query", "声音")
	panel.Find("role:option 声音设置")
	panel.Key("Escape")
	panel.Type("id:launcher-query", "编辑器")
	panel.Find("text:未找到匹配结果")

	close(release)
	if !panel.WaitFor("role:option 文字编辑器", time.Second).Props.Selected {
		t.Fatal("异步索引从无匹配变为有匹配时应默认选中首项")
	}
	panel.Key("Escape")
	panel.Type("id:launcher-query", "声音")
	panel.Find("role:option 声音设置")
}

func TestApplicationCancellationRequestsQuit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例观察无头应用的退出请求")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	stopped := make(chan error, 1)
	a := startTestApp(t, ctx, nil, func(loadCtx context.Context) ([]search.Entry, error) {
		close(started)
		<-loadCtx.Done()
		stopped <- loadCtx.Err()
		return nil, loadCtx.Err()
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("开始菜单扫描未启动")
	}
	cancel()
	a.WaitUntil(time.Second, func() bool { return a.Quits == 1 })
	select {
	case err := <-stopped:
		if err != context.Canceled {
			t.Fatalf("扫描退出原因 = %v，期望 context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("应用退出未取消开始菜单扫描")
	}
}

func startTestApp(t *testing.T, ctx context.Context, settings []search.Entry,
	load func(context.Context) ([]search.Entry, error), opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	host := New(settings, load, func(search.Entry) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return nsgotest.StartApp(t, func(cx *core.Scope) { host.start(ctx, cx) },
		append(opts, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))...)
}

func noApplications(context.Context) ([]search.Entry, error) { return nil, nil }

func launcherPanel(t *testing.T, a *nsgotest.App) *nsgotest.Surface {
	t.Helper()
	var panels []*nsgotest.Surface
	for _, surface := range a.Surfaces() {
		if surface.Config().Kind == nsgotest.SurfacePanel {
			panels = append(panels, surface)
		}
	}
	if len(panels) != 1 {
		t.Fatalf("期望一个启动器面板，实际 %d 个", len(panels))
	}
	return panels[0]
}
