//go:build windows

package app

import (
	"os"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/launcher"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestNativeMaterialCardPointerRegion 让 Windows 在真实指针位置执行 painted 命中：
// 透明卡片空白区必须接收指针，卡片外的阴影留白必须穿透。保存并恢复光标，
// 不向桌面或其它应用发送点击；控件点击另由 NSGo 脚本输入验证。
func TestNativeMaterialCardPointerRegion(t *testing.T) {
	if nsgotest.Target() != "windows" || os.Getenv("NSGO_LIVE_POINTER") != "1" {
		t.Skip("需要 Windows 交互桌面；NSGO_LIVE_POINTER=1 允许临时移动并恢复光标")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	var presses, wheels atomic.Int32
	session, surface := h.openPlugin(t, core.View{
		TestID: "fake-plugin", Style: core.Style{Height: core.Pt(200)},
		Children: []core.Node{core.View{
			TestID: "pointer-control", Style: core.Style{Width: core.Pt(80), Height: core.Pt(32)},
			OnPress:  func(core.PressEvent) { presses.Add(1) },
			OnWheel:  func(core.WheelEvent) { wheels.Add(1) },
			Children: []core.Node{core.Text{Content: "点击验证"}},
		}},
	})
	inst := h.host.current
	// 这里只测试指针区域；物理光标移入阴影不应让前台轮询结束测试窗口。
	h.app.Post(inst.panel.stopFocusWatch)
	h.app.Settle()
	var handle desktop.NativeHandle
	var ok bool
	h.app.Post(func() { handle, ok = desktop.NativeWindow(inst.panel.view) })
	h.app.Settle()
	if !ok || handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		t.Fatal("没有取得隔离测试窗口的 Win32 句柄")
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	getCursorPos := user32.NewProc("GetCursorPos")
	setCursorPos := user32.NewProc("SetCursorPos")
	clientToScreen := user32.NewProc("ClientToScreen")
	getWindowLongPtr := user32.NewProc("GetWindowLongPtrW")
	var original struct{ X, Y int32 }
	if result, _, err := getCursorPos.Call(uintptr(unsafe.Pointer(&original))); result == 0 {
		t.Fatalf("保存光标位置：%v", err)
	}
	t.Cleanup(func() {
		if result, _, err := setCursorPos.Call(uintptr(original.X), uintptr(original.Y)); result == 0 {
			t.Errorf("恢复光标位置：%v", err)
		}
	})
	move := func(at core.Point, passThrough bool) {
		t.Helper()
		var ratio float32
		h.app.Post(func() { ratio = inst.panel.view.Env().PixelRatio() })
		h.app.Settle()
		if ratio <= 0 {
			t.Fatal("窗口未报告有效 DPI 比例")
		}
		point := struct{ X, Y int32 }{int32(at.X * core.Points(ratio)), int32(at.Y * core.Points(ratio))}
		if result, _, err := clientToScreen.Call(handle.Handle, uintptr(unsafe.Pointer(&point))); result == 0 {
			t.Fatalf("转换隔离测试窗口坐标：%v", err)
		}
		if result, _, err := setCursorPos.Call(uintptr(point.X), uintptr(point.Y)); result == 0 {
			t.Fatalf("移动光标到隔离测试窗口：%v", err)
		}
		const (
			gwlExStyle      = ^uintptr(19) // GWL_EXSTYLE = -20
			wsExLayered     = 0x00080000
			wsExTransparent = 0x00000020
		)
		// 普通窗口的 painted 定时器使用真实系统光标；查询实际外扩样式，
		// 不是由 Surface.PressAt 绕过系统路由后推断空白区是否穿透。
		surface.WaitUntil(2*time.Second, func() bool {
			style, _, _ := getWindowLongPtr.Call(handle.Handle, gwlExStyle)
			return style&wsExLayered != 0 && (style&wsExTransparent != 0) == passThrough
		})
	}
	for _, material := range []desktop.WindowMaterial{
		desktop.WindowMaterialNone, desktop.WindowMaterialMica,
		desktop.WindowMaterialAcrylic, desktop.WindowMaterialTabbed,
	} {
		var saveErr error
		h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, material) })
		h.app.Settle()
		if saveErr != nil {
			t.Fatal(saveErr)
		}
		h.app.WaitUntil(3*time.Second, func() bool {
			var current desktop.WindowMaterial
			h.app.Post(func() { current = inst.panel.view.Env().WindowMaterial() })
			h.app.Settle()
			return current == material
		})
		card := surface.Find("id:launcher-panel").Bounds()
		shadow := core.Point{X: launcher.PanelShadowInset / 2, Y: card.Origin.Y + card.Size.Height/2}
		blank := core.Point{X: card.Origin.X + card.Size.Width - 16, Y: card.Origin.Y + launcher.HeaderHeight + 100}
		// 先确认外部可穿透，再移入卡片，避免上一位置的样式造成假阳性。
		move(shadow, true)
		move(blank, false)
		t.Logf("材质 %v：卡片空白区接收指针，阴影留白穿透", material)
		before := presses.Load()
		surface.Press("id:pointer-control")
		if presses.Load() != before+1 {
			t.Fatal("卡片命中策略吞掉了子控件点击")
		}
		wheelBefore := wheels.Load()
		// Wheel 是 headless 的平台报告；TouchpadScroll 在 Windows 使用原生脚本滚动。
		surface.TouchpadScroll("id:pointer-control", core.Point{}, core.Point{Y: 120})
		if wheels.Load() <= wheelBefore {
			t.Fatal("卡片命中策略吞掉了子控件滚轮")
		}
		panel := surface.Find("id:launcher-panel")
		if panel.Props.FocusStop(panel.Events) {
			t.Fatal("卡片的命中监听不应新增键盘焦点停靠点")
		}
		move(shadow, true)
		requireNotClosed(t, session)
	}
}

// TestNativeDetachedDWMFrameAndMaximizeHitTest 只观察本测试创建的 HWND。
// DWM 查询不实现或修改材质；NSGo 测试宿主隔离非脚本的非客户区点击，
// 因此这里只验证 HTMAXBUTTON 命中与 API 最大化，不宣称物理点击已验收。
func TestNativeDetachedDWMFrameAndMaximizeHitTest(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生 DWM 与非客户区按钮")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "窗口边框验收"})
	inst := h.host.current
	h.detachWindow(t, surface, false)
	var handle desktop.NativeHandle
	var ok bool
	h.app.Post(func() { handle, ok = desktop.NativeWindow(inst.panel.view) })
	h.app.Settle()
	if !ok || handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		t.Fatal("没有取得隔离测试窗口的 Win32 句柄")
	}
	var enabled, thickness, corners uint32
	for _, attribute := range []struct {
		name  string
		id    uint32
		value *uint32
	}{
		{name: "非客户区渲染", id: windows.DWMWA_NCRENDERING_ENABLED, value: &enabled},
		{name: "边框厚度", id: windows.DWMWA_VISIBLE_FRAME_BORDER_THICKNESS, value: &thickness},
		{name: "圆角偏好", id: windows.DWMWA_WINDOW_CORNER_PREFERENCE, value: &corners},
	} {
		if err := windows.DwmGetWindowAttribute(windows.HWND(handle.Handle), attribute.id,
			unsafe.Pointer(attribute.value), uint32(unsafe.Sizeof(*attribute.value))); err != nil {
			t.Fatalf("读取 DWM %s：%v", attribute.name, err)
		}
	}
	if enabled == 0 || thickness == 0 || corners != 2 {
		t.Fatalf("独立窗口未恢复 DWM 原生外壳：rendering=%d border=%d corners=%d", enabled, thickness, corners)
	}
	t.Logf("DWM 非客户区渲染=%d，边框厚度=%d px，圆角偏好=%d", enabled, thickness, corners)

	user32 := windows.NewLazySystemDLL("user32.dll")
	clientToScreen := user32.NewProc("ClientToScreen")
	sendMessage := user32.NewProc("SendMessageW")
	for _, maximized := range []bool{true, false} {
		var bar core.Edges
		var size core.Size
		var ratio float32
		h.app.Post(func() {
			bar = desktop.TitleBar(inst.panel.view)
			size = inst.panel.view.Env().Window()
			ratio = inst.panel.view.Env().PixelRatio()
		})
		h.app.Settle()
		if bar.Right <= 0 || ratio <= 0 {
			t.Fatal("原生窗口未报告系统按钮区域或 DPI 比例")
		}
		// 系统三按钮等宽，最大化位于从右侧算起的中间按钮。
		point := struct{ X, Y int32 }{
			X: int32((size.Width - bar.Right/2) * core.Points(ratio)),
			Y: int32(bar.Top / 2 * core.Points(ratio)),
		}
		if result, _, err := clientToScreen.Call(handle.Handle, uintptr(unsafe.Pointer(&point))); result == 0 {
			t.Fatalf("转换本测试按钮坐标：%v", err)
		}
		lparam := uintptr(uint32(uint16(point.Y))<<16 | uint32(uint16(point.X)))
		const (
			wmNCHitTest = 0x0084
			htMaxButton = 9
		)
		if hit, _, _ := sendMessage.Call(handle.Handle, wmNCHitTest, 0, lparam); hit != htMaxButton {
			t.Fatalf("最大化按钮原生命中 = %d，期望 HTMAXBUTTON", hit)
		}
		h.app.Post(func() { desktop.SetMaximized(inst.panel.view, maximized) })
		h.app.WaitUntil(3*time.Second, func() bool {
			var current bool
			h.app.Post(func() { current = desktop.Maximized(inst.panel.view) })
			h.app.Settle()
			return current == maximized
		})
		requireNotClosed(t, session)
	}
	surface.Key("Escape")
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
}
