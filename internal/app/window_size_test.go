package app

import (
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestEmbeddedPluginFitsSmallWorkArea 让固定正文与视觉卡片使用同一工作区限制。
// 外框/客户区报告为合成数据，不把这个测试称为多屏或多 DPI 实测。
func TestEmbeddedPluginFitsSmallWorkArea(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("需要无头环境模拟小工作区")
	}
	area := core.Bounds{Size: core.Size{Width: 620, Height: 400}}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
		Displays:  []core.DisplayInfo{{ID: "fixture", Main: true, Scale: 1, Frame: area, VisibleFrame: area}},
		DisplayID: "fixture", CanPlaceWindows: true,
	}))
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", AutoFocus: true})
	h.app.WaitUntil(time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "小工作区保留状态")
	inputID := surface.Find("id:fake-plugin").ID
	card := surface.Find("id:launcher-panel")
	if card.Bounds().Size != (core.Size{Width: 564, Height: 344}) {
		t.Fatalf("透明卡片没有适配工作区与阴影：%+v", card.Bounds())
	}
	var saveErr error
	h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, desktop.WindowMaterialMica) })
	h.app.Settle()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	// 模拟真实有框窗口装饰占用，随后让正文局部样式与客户区约束重新计算。
	surface.Resize(604, 391)
	h.app.SetWindowEnvironment("", func(env *core.Environment) {
		env.WindowFrame = core.WindowFrame{Move: true, Width: 620, Height: 400}
		env.WindowTransparent = false
	})
	card = surface.Find("id:launcher-panel")
	if card.Bounds().Size != (core.Size{Width: 604, Height: 391}) || len(card.Children) != 2 {
		t.Fatalf("有框卡片未扣除实测装饰：%+v", card.Bounds())
	}
	body := card.Children[1].Bounds()
	if body.Size.Height != 391-launcher.HeaderHeight || body.Origin.Y+body.Size.Height > 391 {
		t.Fatalf("小工作区的插件正文仍使用固定 476 点高度：%+v", body)
	}
	if input := surface.Find("id:fake-plugin"); input.ID != inputID || input.Text != "小工作区保留状态" {
		t.Fatal("工作区尺寸变化重挂了插件输入")
	}
	requireNotClosed(t, session)
}

// TestNativeDetachedPluginFitsClientAfterResizeAndMaximize 使用边缘像素验证独立窗口
// 分离、API 调整尺寸及最大化/还原后铺满实际客户区，自动适配不回写独立尺寸。
// 不把 API 步骤当作鼠标拖动边缘或非客户区最大化按钮的实机验收。
func TestNativeDetachedPluginFitsClientAfterResizeAndMaximize(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生尺寸与客户区截图")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	session, surface := h.openPlugin(t, materialEdgeBody())
	inst := h.host.current
	h.app.WaitUntil(2*time.Second, func() bool { return surface.Find("id:material-input").Focused })
	surface.Type("id:material-input", "独立缩放保留输入")
	inputID, windowID := surface.Find("id:material-input").ID, surface.Config().ID
	h.detachWindow(t, surface, false)
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
	}{
		{name: "default", material: desktop.WindowMaterialNone},
		{name: "mica", material: desktop.WindowMaterialMica},
		{name: "acrylic", material: desktop.WindowMaterialAcrylic},
		{name: "mica-alt", material: desktop.WindowMaterialTabbed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saveErr error
			h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, tc.material) })
			h.app.Settle()
			if saveErr != nil {
				t.Fatal(saveErr)
			}
			for _, resize := range []struct {
				name string
				size core.Size
			}{
				{name: "600x400", size: core.Size{Width: 600, Height: 400}},
				{name: "960x640", size: core.Size{Width: 960, Height: 640}},
			} {
				// NSGo 0.5.0 的测试 Resize 按普通标题栏补装饰，不能精确调整隐藏标题栏
				// 的客户区。使用实测装饰和公开 Frame API 发起尺寸请求，不硬编码补偿。
				h.app.Post(func() {
					frame := desktop.Frame(inst.panel.view)
					insets := launcher.WindowInsets(inst.panel.view)
					frame.Width, frame.Height = resize.size.Width+insets.Width, resize.size.Height+insets.Height
					frame.Animated = false
					desktop.SetWindowFrame(inst.panel.view, frame)
				})
				h.app.Settle()
				requireNativeMaterialEdges(t, h, surface, inst.panel.view, tc.name+"-"+resize.name, resize.size)
			}
			for _, maximized := range []bool{true, false} {
				h.app.Post(func() { desktop.SetMaximized(inst.panel.view, maximized) })
				h.app.WaitUntil(3*time.Second, func() bool {
					var current bool
					h.app.Post(func() { current = desktop.Maximized(inst.panel.view) })
					h.app.Settle()
					return current == maximized
				})
				phase, wantClient := "maximized", core.Size{}
				if !maximized {
					phase, wantClient = "restored", core.Size{Width: 960, Height: 640}
				}
				requireNativeMaterialEdges(t, h, surface, inst.panel.view, tc.name+"-"+phase, wantClient)
			}
			if input := surface.Find("id:material-input"); input.ID != inputID || input.Text != "独立缩放保留输入" ||
				surface.Config().ID != windowID {
				t.Fatal("独立尺寸或材质切换重建了窗口、正文或输入")
			}
			requireNotClosed(t, session)
		})
	}
}

// requireNativeMaterialEdges 等待同一原生窗口报告稳定，然后核对布局与可见像素。
func requireNativeMaterialEdges(t *testing.T, h *detachHarness, surface *nsgotest.Surface, view *core.Scope, name string, wantClient core.Size) {
	t.Helper()
	var client, lastClient core.Size
	var frame, lastFrame core.WindowFrame
	var ratio float32
	stable := 0
	h.app.WaitUntil(3*time.Second, func() bool {
		h.app.Post(func() {
			client, frame, ratio = view.Env().Window(), desktop.Frame(view), view.Env().PixelRatio()
		})
		h.app.Settle()
		if client.Width <= 0 || client.Height <= 0 || ratio <= 0 {
			return false
		}
		if frame == lastFrame && client == lastClient {
			stable++
		} else {
			lastFrame, lastClient, stable = frame, client, 0
		}
		return stable >= 3
	})
	// 不能只证明布局贴合最终客户区，还要防止自动适配把用户请求的尺寸改回。
	if wantClient.Width > 0 && (absPoints(client.Width, wantClient.Width) > 1 || absPoints(client.Height, wantClient.Height) > 1) {
		t.Fatalf("%s：客户区尺寸被改写：实际=%+v，请求=%+v，外框=%+v", name, client, wantClient, frame)
	}
	card, body := surface.Find("id:launcher-panel").Bounds(), surface.Find("id:fake-plugin").Bounds()
	pixels := surface.Capture()
	if math.Abs(float64(pixels.Bounds().Dx())-float64(client.Width)*float64(ratio)) > 1 ||
		math.Abs(float64(pixels.Bounds().Dy())-float64(client.Height)*float64(ratio)) > 1 {
		t.Fatal("截图像素与客户区/DPI 坐标合同不一致")
	}
	if absPoints(card.Size.Width, client.Width) > 1 || absPoints(card.Size.Height, client.Height) > 1 ||
		body.Origin.X+body.Size.Width > client.Width+1 || body.Origin.Y+body.Size.Height > client.Height+1 {
		t.Fatalf("独立内容不在客户区内：frame=%+v client=%+v card=%+v body=%+v", frame, client, card, body)
	}
	for _, marker := range []struct {
		id    string
		color color.NRGBA
	}{
		{id: "material-right-edge", color: color.NRGBA{G: 0xB0, B: 0x50, A: 0xFF}},
		{id: "material-bottom-edge", color: color.NRGBA{R: 0xD0, B: 0xD0, A: 0xFF}},
	} {
		bounds := surface.FindMounted("id:" + marker.id).Bounds()
		minimum := int(float64(bounds.Size.Width*bounds.Size.Height) * float64(ratio*ratio) / 2)
		count := countMaterialMarkerPixels(pixels, marker.color)
		if count < max(1, minimum) {
			t.Fatalf("%s：%s 边缘像素=%d，至少=%d，布局=%+v，客户区=%+v", name, marker.id, count, minimum, bounds, client)
		}
	}
	surface.Screenshot("material/detached-client-" + name)
}

// materialEdgeBody 只创建测试节点，用两侧纯色标记暴露原生客户区裁切。
func materialEdgeBody() core.Node {
	return core.View{
		TestID: "fake-plugin", Style: core.Style{Position: core.Relative, FlexGrow: 1},
		Children: []core.Node{
			core.Input{TestID: "material-input", AutoFocus: true},
			core.View{TestID: "material-right-edge", Style: core.Style{
				Position: core.Absolute, Right: core.Pt(1), Top: core.Pt(60),
				Width: core.Pt(4), Height: core.Pt(24), Background: core.RGB(0x00B050),
			}},
			core.View{TestID: "material-bottom-edge", Style: core.Style{
				Position: core.Absolute, Left: core.Pt(40), Bottom: core.Pt(1),
				Width: core.Pt(24), Height: core.Pt(4), Background: core.RGB(0xD000D0),
			}},
		},
	}
}
