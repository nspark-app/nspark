package launcher_test

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
)

// TestContentSizeWithinWorkArea 仅模拟尺寸合同；多 DPI、多屏仍需实机验证。
func TestContentSizeWithinWorkArea(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("合成的外框/客户区报告只在无头测试使用")
	}
	for _, tc := range []struct {
		name        string
		area        core.Size
		frame       core.Size
		client      core.Size
		transparent bool
		want        core.Size
	}{
		{name: "透明阴影", area: core.Size{Width: 720, Height: 420}, transparent: true,
			want: core.Size{Width: 664, Height: 364}},
		{name: "有框实测装饰", area: core.Size{Width: 720, Height: 420},
			frame: core.Size{Width: 816, Height: 529}, client: core.Size{Width: 800, Height: 520},
			want: core.Size{Width: 704, Height: 411}},
		{name: "另一组DPI装饰", area: core.Size{Width: 600, Height: 400},
			frame: core.Size{Width: 812.8, Height: 527.2}, client: core.Size{Width: 800, Height: 520},
			want: core.Size{Width: 587.2, Height: 392.8}},
		{name: "极小工作区", area: core.Size{Width: 32, Height: 40}, transparent: true,
			want: core.Size{Width: 1, Height: 1}},
		{name: "未报告工作区", want: core.Size{Width: 800, Height: 520}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got core.Size
			nsgotest.Start(t, func(cx *core.Scope) core.Node {
				got = launcher.ContentSizeWithinWorkArea(cx, core.Size{Width: 800, Height: 520})
				return core.Text{Content: "尺寸合同"}
			}, nsgotest.Size(tc.client.Width, tc.client.Height), nsgotest.Environment(core.Environment{
				OS: core.OSWindows, Idiom: core.IdiomDesktop, WindowTransparent: tc.transparent,
				WindowFrame: core.WindowFrame{Move: true, Width: tc.frame.Width, Height: tc.frame.Height},
				Displays: []core.DisplayInfo{{ID: "fixture", Main: true, Scale: 1,
					VisibleFrame: core.Bounds{Size: tc.area}}}, DisplayID: "fixture",
			}))
			if got != tc.want {
				t.Fatalf("可用内容尺寸 = %+v，期望 %+v", got, tc.want)
			}
		})
	}
}

// TestFramedSearchUsesWorkAreaWithoutShadowInset 验证有框搜索不再白白预留阴影空间。
func TestFramedSearchUsesWorkAreaWithoutShadowInset(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例使用合成的工作区与装饰报告")
	}
	app := startView(t, launcher.Options{Index: staticIndex(gridEntries(20))},
		nsgotest.Size(704, 411), nsgotest.Environment(core.Environment{
			OS: core.OSWindows, Idiom: core.IdiomDesktop,
			WindowFrame: core.WindowFrame{Move: true, Width: 720, Height: 420},
			Displays: []core.DisplayInfo{{ID: "fixture", Main: true, Scale: 1,
				VisibleFrame: core.Bounds{Size: core.Size{Width: 720, Height: 420}}}}, DisplayID: "fixture",
		}))
	app.Type(queryField, "grid")
	requireGrid(t, app, 7, entryTitles(gridEntries(14))...)
	if got := app.Find(panelRoot).Bounds().Size.Width; got != 704 {
		t.Fatalf("有框视觉卡片宽度 = %v，期望工作区扣实测边框后的 704", got)
	}
}

// TestDetachedHeaderKeepsToolsVisible 为长标题保留完整工具区与系统按钮区域。
func TestDetachedHeaderKeepsToolsVisible(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例显式报告系统按钮占用")
	}
	var detached *core.Signal[bool]
	var pinned *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		detached = core.NewSignal(cx, true)
		pinned = core.NewSignal(cx, false)
		return launcher.View(cx, launcher.Options{
			Detached: detached.Get,
			Content: func() *launcher.Content {
				return &launcher.Content{
					Title:           "用于验证长标题不挤占系统按钮和置顶操作的测试插件",
					Body:            core.View{Style: core.Style{FlexGrow: 1}},
					DetachedActions: core.View{TestID: "fixture-action", Style: core.Style{Width: core.Pt(28), Height: core.Pt(28)}},
					Pinned:          pinned,
				}
			},
		})
	}, nsgotest.Size(520, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, TitleBar: core.Edges{Top: 52, Right: 138},
	}))
	bar, title := app.Find("id:plugin-detached-header"), app.Find("id:plugin-detached-title")
	pin, action := app.Find("id:plugin-detached-header-pin"), app.Find("id:fixture-action")
	if bar.Bounds().Size.Height != 52 || title.Bounds().Size.Width > 121 {
		t.Fatalf("长标题布局没有收紧：bar=%+v title=%+v", bar.Bounds(), title.Bounds())
	}
	for _, tool := range []*nsgotest.View{pin, action} {
		bounds := tool.Bounds()
		if bounds.Size.Width != 28 || bounds.Size.Height != 28 || bounds.Origin.X+bounds.Size.Width > 520-138 {
			t.Fatalf("标题工具未完整落在系统按钮左侧：%+v", bounds)
		}
	}
	if pin.Style.Background&0xFF != 0 {
		t.Fatal("未置顶工具应使用透明底色")
	}
	id := pin.ID
	app.Press("id:plugin-detached-header-pin")
	pin = app.Find("id:plugin-detached-header-pin")
	if pin.ID != id || pin.Props.Label != "取消置顶" {
		t.Fatal("置顶切换重挂了按钮或未更新状态")
	}
}

// TestDetachedHeaderUsesCompactHeight 验证常规系统标题栏占用较小时使用 38 pt 设计高度。
func TestDetachedHeaderUsesCompactHeight(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return launcher.DetachedHeader(cx, launcher.DetachedHeaderOptions{TestID: "compact-header", Title: "设置"})
	}, nsgotest.Size(520, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, TitleBar: core.Edges{Top: 24, Right: 138},
	}))
	if got := app.Find("id:compact-header").Bounds().Size.Height; got != 38 {
		t.Fatalf("紧凑标题栏高度 = %v，期望 38 pt", got)
	}
}

// TestDetachedHeaderMaterialPalette 核对材质/高对比度下的明确叠色规则。
func TestDetachedHeaderMaterialPalette(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例模拟材质环境")
	}
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
		dark     bool
		contrast bool
		want     core.Color
	}{
		{name: "无材质", want: core.RGB(0xFCFCFC)},
		{name: "深色无材质", dark: true, want: core.RGB(0x202020)},
		{name: "云母", material: desktop.WindowMaterialMica, want: core.Transparent},
		{name: "亚克力浅色", material: desktop.WindowMaterialAcrylic, want: core.RGB(0xFCFCFC).Faded(0.72)},
		{name: "亚克力深色", material: desktop.WindowMaterialAcrylic, dark: true, want: core.RGB(0x202020).Faded(0.72)},
		{name: "高对比度", material: desktop.WindowMaterialMica, contrast: true, want: core.RGB(0xFCFCFC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
				return launcher.DetachedHeader(cx, launcher.DetachedHeaderOptions{TestID: "header", Title: "测试"})
			}, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop,
				Dark: tc.dark, WindowMaterial: tc.material, IncreaseContrast: tc.contrast}))
			if got := app.Find("id:header").Style.Background; got != tc.want {
				t.Fatalf("标题栏背景 = %#x，期望 %#x", got, tc.want)
			}
		})
	}
}
