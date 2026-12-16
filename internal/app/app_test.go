package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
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

// TestMain 为 Windows 原生面板用例注册 NSGo 测试入口。
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestLauncherTrayAndQuit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("托盘点击模拟只在无头模式可用")
	}
	a := startTestApp(t, t.Context(), nil, noApplications, nsgotest.HotKeyTaken("alt+space"))
	panel := launcherPanel(t, a)
	if panel.Config().Kind != nsgotest.SurfaceWindow || !panel.Config().SkipTaskbar ||
		!panel.Exists("id:launcher-query") {
		t.Fatal("启动器应在不占任务栏的普通窗口内显示搜索框")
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
	a.ChoosePopup(settingsview.Title)
	panel.Find("id:app-settings-theme")

	// “插件管理”直接定位到设置插件分组，而不是仅打开默认外观页。
	a.ClickTrayTitle("NSpark", core.MouseButtonRight)
	a.ChoosePopup("插件管理")
	panel.Find("id:plugin-status")
	if panel.Exists("id:app-settings-theme") {
		t.Fatal("插件管理入口仍显示外观分组")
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

// launcherHarness 用一个真实面板承载启动器，供原生隐藏与再唤起用例复用。
// 它走与 Application.start 相同的 launcherContent，因而窗口可见状态接线一致。
type launcherHarness struct {
	t      *testing.T
	app    *nsgotest.App
	panel  *nsgotest.Surface
	window *mainPanel
	scope  *core.Scope
	opened []string
}

func startLauncherHarness(t *testing.T, entries []search.Entry) *launcherHarness {
	t.Helper()
	const wait = 2 * time.Second
	h := &launcherHarness{t: t}
	host := New(entries, noApplications, nil, func(entry search.Entry) error {
		h.opened = append(h.opened, entry.ID)
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		index := search.NewIndex(entries)
		var main *mainPanel
		main = openLauncherPanel(cx, func(view *core.Scope) core.Node {
			h.scope = view
			return host.launcherContent(func() *search.Index { return index }, nil, nil, nil,
				func() bool { return true }, nil,
				func(bounds core.Bounds) { main.cardLaidOut(bounds) },
				func() *mainPanel { return main }, nil)(view)
		})
		h.window = main
		main.OnClosing(cx, func(e *desktop.WindowClosing) {
			e.Cancel()
			main.Hide()
		})
		main.Focus()
	}, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))

	h.panel = launcherPanel(t, h.app)
	h.panel.WaitFor("id:launcher-query", wait)
	if nsgotest.Target() != "" {
		h.panel.WaitUntil(wait, func() bool { return h.panel.WindowState().Visible })
	}
	return h
}

func (h *launcherHarness) show() {
	h.t.Helper()
	const wait = 2 * time.Second
	// 与托盘/快捷键共用宿主 Focus，恢复时重新登记失焦轮询，而非只发原生显示命令。
	h.panel.Post(h.window.Focus)
	if nsgotest.Target() != "" {
		h.panel.WaitUntil(wait, func() bool { return h.panel.WindowState().Visible })
	}
	h.panel.WaitFor("id:launcher-query", wait)
}

func (h *launcherHarness) waitHidden() {
	h.t.Helper()
	const wait = 2 * time.Second
	h.panel.WaitUntil(wait, func() bool { return !h.panel.WindowState().Visible })
}

// requireEmptyRecent 断言再唤起时查询为空、最近使用仍在且默认选中最近打开项。
func (h *launcherHarness) requireEmptyRecent(stage string) {
	h.t.Helper()
	if got := h.panel.Find("id:launcher-query").Text; got != "" {
		h.t.Fatalf("%s后再唤起查询 = %q，期望为空", stage, got)
	}
	if got := h.panel.Find("id:launcher-section-title").Text; got != "最近使用" {
		h.t.Fatalf("%s后再唤起分区标题 = %q，期望 最近使用", stage, got)
	}
	first := h.panel.Find("role:option Tool Alpha")
	if !first.Props.Selected {
		h.t.Fatalf("%s后再唤起应选中最近打开的 Tool Alpha", stage)
	}
}

func TestNativeLauncherOpenAndCloseClearQuery(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口的隐藏与再唤起")
	}
	entries := []search.Entry{
		{ID: "alpha", Title: "Tool Alpha", Kind: search.Setting},
		{ID: "atlas", Title: "Tool Atlas", Kind: search.Setting},
	}
	h := startLauncherHarness(t, entries)

	// 成功打开后由宿主隐藏；再次唤起应回到空查询并保留最近使用。
	h.panel.Type("id:launcher-query", "tool")
	h.panel.Key("Enter")
	if !slices.Equal(h.opened, []string{"alpha"}) {
		t.Fatalf("Enter 打开 %q，期望 [alpha]", h.opened)
	}
	h.waitHidden()
	h.show()
	h.requireEmptyRecent("成功打开")

	// 关闭请求也只隐藏面板；再次唤起同样为空查询。
	h.panel.Type("id:launcher-query", "tool")
	if h.panel.Close() {
		t.Fatal("关闭请求不应销毁启动器面板")
	}
	h.waitHidden()
	h.show()
	h.requireEmptyRecent("关闭")
}

func TestLauncherBlurPollingClearsQuery(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("使用手动时钟和模拟前台，原生窗口另有专项")
	}
	harness := startLauncherHarness(t, []search.Entry{
		{ID: "alpha", Title: "Tool Alpha", Kind: search.Setting},
	})
	harness.panel.Type("id:launcher-query", "tool")
	harness.panel.Key("Enter")
	harness.panel.WaitForGone("id:launcher-query", time.Second)

	foreground := false
	harness.app.Post(func() { harness.window.foreground = func() bool { return foreground } })
	harness.show()
	harness.panel.Type("id:launcher-query", "tool")
	harness.app.Advance(launcherFocusPoll)
	harness.panel.Find("id:launcher-query")

	// 首次取得前台后再失去，应在下一个轮询周期隐藏，无需等待宽限期结束。
	harness.app.Post(func() { foreground = true })
	harness.app.Settle()
	harness.app.Advance(launcherFocusPoll)
	harness.panel.Find("id:launcher-query")
	harness.app.Post(func() { foreground = false })
	harness.app.Settle()
	harness.app.Advance(launcherFocusPoll)
	if harness.panel.Exists("id:launcher-query") {
		t.Fatal("已取得前台的启动器失焦后未及时隐藏")
	}
	harness.show()
	harness.requireEmptyRecent("失焦隐藏")
	harness.app.Advance(launcherFocusGrace + launcherFocusPoll)
	if harness.panel.Exists("id:launcher-query") {
		t.Fatal("重新唤起后始终未取得前台，宽限期结束仍未隐藏")
	}
}

func TestLauncherRemainsVisibleDuringGitHubAuthorization(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("使用手动时钟模拟 GitHub Device Flow 期间的浏览器失焦")
	}
	harness := startLauncherHarness(t, nil)
	authorizationPending := true
	harness.app.Post(func() {
		harness.window.foreground = func() bool { return false }
		harness.window.keepVisibleOnBlur = func() bool { return authorizationPending }
	})
	harness.show()
	harness.app.Advance(launcherFocusGrace + launcherFocusPoll)
	if !harness.panel.Exists("id:launcher-query") {
		t.Fatal("GitHub 授权等待期间浏览器取得前台后启动器被自动隐藏")
	}
	harness.app.Post(func() { authorizationPending = false })
	harness.app.Settle()
	harness.app.Advance(launcherFocusPoll)
	if harness.panel.Exists("id:launcher-query") {
		t.Fatal("GitHub 授权结束后启动器失焦仍未恢复自动隐藏")
	}
}

func TestNativeLauncherBlurClearsQuery(t *testing.T) {
	if nsgotest.Target() != "windows" || os.Getenv("NSPARK_TEST_FOREGROUND") != "1" {
		t.Skip("需在允许测试窗口切换前台的 Windows 桌面设置 NSPARK_TEST_FOREGROUND=1")
	}
	entries := []search.Entry{
		{ID: "alpha", Title: "Tool Alpha", Kind: search.Setting},
		{ID: "atlas", Title: "Tool Atlas", Kind: search.Setting},
	}
	h := startLauncherHarness(t, entries)
	// 脚本输入不证明窗口取得系统前台；先确认真实前台，再测试隐藏与再唤起。
	if !waitForNativeFocus(t, h.panel, 2*time.Second) {
		t.Skip("Windows 未向测试宿主授予前台焦点，跳过真实失焦验收")
	}
	h.panel.Type("id:launcher-query", "tool")
	h.panel.Key("Enter")
	h.waitHidden()
	h.show()
	h.panel.Type("id:launcher-query", "tool")
	if !blurNativeLauncher(t, h.app, h.panel, h.scope) {
		t.Skip("Windows 未向辅助窗口授予前台焦点，跳过真实失焦验收")
	}
	h.show()
	h.requireEmptyRecent("失焦隐藏")
}

// 原生 WaitUntil 不驱动应用定时器。在两次真实前台确认后分别推进一次轮询，避免误测宽限期超时。
func blurNativeLauncher(test *testing.T, app *nsgotest.App, panel *nsgotest.Surface, scope *core.Scope) bool {
	test.Helper()
	if !waitForNativeFocus(test, panel, 2*time.Second) {
		return false
	}
	app.Advance(launcherFocusPoll)
	const title = "NSpark 原生失焦测试"
	app.Post(func() {
		other := desktop.OpenWindow(scope, desktop.WindowOptions{
			Title: title, Width: 300, Height: 160, Hidden: true,
		}, func(*core.Scope) core.Node { return core.Text{Content: title} })
		other.Focus()
	})
	other := app.Surface("title:" + title)
	if !waitForNativeFocus(test, other, 2*time.Second) {
		return false
	}
	app.Advance(launcherFocusPoll)
	panel.WaitUntil(2*time.Second, func() bool { return !panel.WindowState().Visible })
	return true
}

// waitForNativeFocus 区分系统拒绝测试进程切换前台和产品失焦行为不正确。
func waitForNativeFocus(test *testing.T, surface *nsgotest.Surface, timeout time.Duration) bool {
	test.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		if surface.WindowState().Focused {
			return true
		}
		select {
		case <-poll.C:
		case <-deadline.C:
			return false
		}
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
	card := panel.Find("id:launcher-panel").Bounds()
	if card.Origin != (core.Point{}) || card.Size.Width != launcher.PanelWidth ||
		absPoints(card.Size.Height, launcher.HeaderHeight) > 1 || initial.Height < card.Size.Height {
		t.Fatalf("首次打开应只有铺满客户区的搜索栏：外框=%+v，正文=%+v", initial, card)
	}
	// 系统阴影位于客户区外；仅以实测外框差值约束展开上限，不加入软件阴影留白。
	chrome := initial.Height - card.Size.Height

	panel.Type(query, "tool")
	panel.Find(expand)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > initial.Height })
	collapsed := panel.WindowState().Frame

	panel.Press(expand)
	panel.WaitUntil(wait, func() bool { return panel.WindowState().Frame.Height > collapsed.Height })
	if expanded := panel.WindowState().Frame; expanded.Width != initial.Width || expanded.Height > launcher.PanelMaxHeight+chrome+1 {
		t.Errorf("展开只能在客户区上限内增加高度，实际尺寸 = %v，客户区上限 = %v，实测装饰 = %v", expanded, launcher.PanelMaxHeight, chrome)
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
	var main *mainPanel
	a := nsgotest.StartApp(t, func(cx *core.Scope) {
		main = openLauncherPanel(cx, func(view *core.Scope) core.Node {
			panelScope = view
			index := search.NewIndex(entries)
			return launcher.View(view, launcher.Options{
				Index:      func() *search.Index { return index },
				Brand:      core.MustParseSVG(brandSVG),
				SearchMode: func() bool { return true },
				// 直接构建视图时也要接线卡片布局，窗口才会随内容增减高度。
				CardLayout: func(bounds core.Bounds) { main.cardLaidOut(bounds) },
			})
		})
		main.Focus()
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
	var insets core.Size
	panel.Post(func() { insets = launcher.WindowInsets(panelScope) })
	panel.Settle()
	if area.Size.Width < launcher.PanelWidth+insets.Width || area.Size.Height < launcher.PanelMaxHeight+insets.Height {
		t.Skipf("Windows 工作区 %v 不足以容纳 %v×%v pt 的客户区及实测装饰 %v", area.Size, launcher.PanelWidth, launcher.PanelMaxHeight, insets)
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
	settleLauncherSearch(a)
	panel.Find("role:option 声音设置")
	panel.Key("Escape")
	panel.Type("id:launcher-query", "编辑器")
	settleLauncherSearch(a)
	panel.Find("text:未找到匹配结果")

	close(release)
	if !panel.WaitFor("role:option 文字编辑器", time.Second).Props.Selected {
		t.Fatal("异步索引从无匹配变为有匹配时应默认选中首项")
	}
	panel.Key("Escape")
	panel.Type("id:launcher-query", "声音")
	settleLauncherSearch(a)
	panel.Find("role:option 声音设置")
}

func TestLauncherSettingsEscapeClosesOverlayBeforeLeaving(t *testing.T) {
	a := startTestApp(t, t.Context(), nil, noApplications)
	panel := launcherPanel(t, a)

	panel.Press("id:launcher-brand")
	panel.Find("id:app-settings-theme")

	// 内容菜单是普通 Overlay；Escape 应先关闭菜单，不能跳回搜索模式。
	panel.Press("id:panel-content-actions")
	panel.WaitFor("id:panel-action-end", time.Second)
	panel.Key("Escape")
	panel.WaitForGone("id:panel-action-end", time.Second)
	panel.Find("id:app-settings-theme")
	if panel.Exists("id:launcher-query") {
		t.Fatal("关闭设置操作菜单时不应返回启动器")
	}

	// 第二次 Escape 才离开设置正文。
	panel.Key("Escape")
	panel.Find("id:launcher-query")
}

func TestLauncherSettingsEscapeClosesThemeSelectBeforeLeaving(t *testing.T) {
	a := startTestApp(t, t.Context(), nil, noApplications)
	panel := launcherPanel(t, a)

	panel.Press("id:launcher-brand")
	panel.Find("id:app-settings-theme")
	panel.Focus("id:app-settings-theme")
	panel.Key("Enter")
	panel.WaitFor("role:listbox", time.Second)
	panel.Key("Escape")
	panel.WaitForGone("role:listbox", time.Second)
	panel.Find("id:app-settings-theme")
	if panel.Exists("id:launcher-query") {
		t.Fatal("关闭主题下拉时不应返回启动器")
	}

	panel.Key("Escape")
	panel.Find("id:launcher-query")
}

func TestLauncherOpensHostSettings(t *testing.T) {
	const query = "id:launcher-query"
	const result = `role:option "NSpark 设置"`
	var scope *core.Scope
	host := New(nil, noApplications, nil, func(entry search.Entry) error {
		if entry.Kind == search.HostSetting {
			t.Error("宿主设置不应交给 Windows Shell")
		}
		return nil
	}, nil)
	a := nsgotest.StartApp(t, func(cx *core.Scope) {
		scope = cx
		host.start(t.Context(), cx)
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"appearance": "light"}))
	if got := appAppearance(t, a, scope); got != core.AppearanceLight {
		t.Fatalf("启动时的应用主题 = %v，期望浅色", got)
	}
	panel := launcherPanel(t, a)
	for _, term := range []string{"设置", "shezhi", "shez"} {
		panel.Type(query, term)
		settleLauncherSearch(a)
		panel.Find(result)
		panel.Key("Escape")
	}

	// Surfaces 也包含托盘图标；验证打开前后身份与种类，不把托盘误算成设置窗。
	before := a.Surfaces()
	for _, surface := range before {
		t.Logf("打开设置前 surface: %+v", surface.Config())
		if cfg := surface.Config(); cfg.ID != panel.Config().ID && cfg.Kind != nsgotest.SurfaceTrayIcon {
			t.Fatalf("应用不应创建额外窗口，surface = %+v", cfg)
		}
	}
	panel.Type(query, "shez")
	panel.Key("Enter")
	panel.Find("id:app-settings-theme")
	after := a.Surfaces()
	if len(after) != len(before) {
		t.Fatalf("打开设置改变了 surface 数量：打开前 %d，打开后 %d", len(before), len(after))
	}
	for i, surface := range after {
		t.Logf("打开设置后 surface: %+v", surface.Config())
		if got, want := surface.Config(), before[i].Config(); got.ID != want.ID || got.Kind != want.Kind || got.Main != want.Main {
			t.Fatalf("打开设置改变了 surface 身份：打开前 %+v，打开后 %+v", want, got)
		}
	}
	if launcherPanel(t, a) != panel {
		t.Fatal("设置应复用原来的唯一主面板")
	}
	panel.Find("id:panel-content-back")
	panel.Press("id:panel-content-back")
	panel.Find("id:launcher-query")
	panel.Find(result)
}

// TestLauncherOpensHostSettingsSections 验证插件管理与插件市场可分别搜索，
// 并直接打开对应设置分组而不是默认页。
func TestLauncherOpensHostSettingsSections(t *testing.T) {
	const query = "id:launcher-query"
	host := New(nil, noApplications, nil, func(search.Entry) error { return nil }, nil)
	host.EnableSyncTargetSettings()
	host.syncCredentials = &syncTestVault{}
	a := nsgotest.StartApp(t, func(cx *core.Scope) {
		host.start(t.Context(), cx)
	}, testDesktopEnvironment())
	panel := launcherPanel(t, a)

	for _, stage := range []struct {
		term, result, want string
	}{
		{term: "通用设置", result: `role:option "通用设置"`, want: "id:app-settings-general"},
		{term: "外观设置", result: `role:option "外观设置"`, want: "id:app-settings-theme"},
		{term: "插件管理", result: `role:option "插件管理"`, want: "id:plugin-unavailable"},
		{term: "插件市场", result: `role:option "插件市场"`, want: "id:plugin-market"},
		{term: "别名", result: `role:option "自定义数据"`, want: "id:app-settings-custom-data"},
		{term: "关于 NSpark", result: `role:option "关于 NSpark"`, want: "id:app-settings-about"},
	} {
		panel.Clear(query)
		panel.Type(query, stage.term)
		settleLauncherSearch(a)
		panel.Find(stage.result)
		panel.Key("Enter")
		panel.Find(stage.want)
		panel.Press("id:panel-content-back")
		panel.Find("id:launcher-query")
	}
}

func TestGitHubSyncWithoutOAuthClient(test *testing.T) {
	host := New(nil, noApplications, nil, nil, nil)
	host.EnableSyncTargetSettings()
	host.syncCredentials = &syncTestVault{}
	application := nsgotest.StartApp(test, func(scope *core.Scope) {
		host.start(test.Context(), scope)
	}, testDesktopEnvironment())
	panel := launcherPanel(test, application)
	panel.Type("id:launcher-query", "同步设置")
	settleLauncherSearch(application)
	panel.Key("Enter")
	const selector = "id:app-settings-sync-target-kind"
	panel.WaitUntil(3*time.Second, func() bool { return panel.Exists(selector) && panel.Enabled(selector) })
	panel.Focus(selector)
	panel.Key("down")
	panel.Press("role:option /^GitHub 仓库$/")
	if panel.Exists("id:app-settings-sync-github-login") || !panel.Exists("id:app-settings-sync-owner") {
		test.Fatal("未配置 OAuth 时错误地显示了设备登录，隐藏了手动配置")
	}
	panel.Type("id:app-settings-sync-github-client-id", "fixture-client")
	panel.Press("id:app-settings-sync-github-enable")
	panel.WaitFor("id:app-settings-sync-github-login", time.Second)
	if panel.Exists("id:app-settings-sync-owner") || panel.Exists("id:app-settings-sync-credential") {
		test.Fatal("设备登录和手动凭据输入同时出现")
	}
}

func TestApplicationsSearchableBeforeIconsLoad(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例在无头模式控制图标加载的完成时机")
	}
	const result = `role:option "Editor"`
	const icon = result + " >> id:launcher-icon"
	const imageURI = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j9ZkAAAAASUVORK5CYII="
	releaseIcons := make(chan struct{})
	host := New(nil, func(context.Context) ([]search.Entry, error) {
		return []search.Entry{{ID: "editor", Title: "Editor"}, {ID: "editor-lite", Title: "Editor Lite"}}, nil
	}, func(ctx context.Context, entries []search.Entry) []search.Entry {
		select {
		case <-releaseIcons:
			// 图标阶段不能改写名称或目标，也不能让没有图标的条目消失。
			return []search.Entry{{ID: entries[0].ID, Title: "Other name", IconDataURI: imageURI}}
		case <-ctx.Done():
			return entries
		}
	}, func(search.Entry) error { return nil }, nil)
	a := nsgotest.StartApp(t, func(cx *core.Scope) { host.start(t.Context(), cx) }, testDesktopEnvironment())
	panel := launcherPanel(t, a)
	panel.Type("id:launcher-query", "editor")
	settleLauncherSearch(a)
	if !panel.WaitFor(result, time.Second).Props.Selected {
		t.Fatal("后台提取图标前，应用名称应已可搜索并选中")
	}
	if len(panel.Find(icon).Ops) == 0 {
		t.Fatal("图标仍在加载时应使用内置图标")
	}

	close(releaseIcons)
	panel.WaitUntil(time.Second, func() bool { return panel.Find(icon).Image.Source.URI == imageURI })
	if !panel.Find(result).Props.Selected {
		t.Fatal("补充图标不应重置当前结果的选择")
	}
	panel.Find(`role:option "Editor Lite"`)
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

func TestApplicationCancellationStopsIconLoading(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例在无头模式控制图标加载的取消时机")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	stopped := make(chan error, 1)
	host := New(nil, func(context.Context) ([]search.Entry, error) {
		return []search.Entry{{ID: "editor", Title: "Editor"}}, nil
	}, func(ctx context.Context, entries []search.Entry) []search.Entry {
		close(started)
		<-ctx.Done()
		stopped <- ctx.Err()
		return entries
	}, nil, nil)
	a := nsgotest.StartApp(t, func(cx *core.Scope) { host.start(ctx, cx) }, testDesktopEnvironment())
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("图标加载未启动")
	}
	cancel()
	a.WaitUntil(time.Second, func() bool { return a.Quits == 1 })
	select {
	case err := <-stopped:
		if err != context.Canceled {
			t.Fatalf("图标加载退出原因 = %v，期望 context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("应用退出未取消图标加载")
	}
}

func startTestApp(t *testing.T, ctx context.Context, settings []search.Entry,
	load func(context.Context) ([]search.Entry, error), opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	host := New(settings, load, nil, func(search.Entry) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return nsgotest.StartApp(t, func(cx *core.Scope) { host.start(ctx, cx) },
		append(opts, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))...)
}

func noApplications(context.Context) ([]search.Entry, error) { return nil, nil }

func launcherPanel(t *testing.T, a *nsgotest.App) *nsgotest.Surface {
	t.Helper()
	// 启动器可以是搜索内容，也可以显示设置或插件正文；用根内容标识定位，
	// 不依赖窗口种类或标题。
	return a.Surface("id:launcher-surface")
}
