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

// TestNativeDetachedPluginFitsClientAfterResizeAndMaximize 使用窗口 API 验证缩放，
// 不把 API 步骤当作鼠标拖边或非客户区最大化按钮的实机验收。
func TestNativeDetachedPluginFitsClientAfterResizeAndMaximize(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生尺寸与客户区截图")
	}
	checkDetachedPluginResize(test, disconnectedDesktop())
}

func TestNativeEmbeddedMaterialFitsClientArea(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生外框与客户区尺寸")
	}
	checkEmbeddedMaterial(test, disconnectedDesktop())
}

// 只有测试进程所在会话明确断开时才跳过像素断言。查询失败仍需验收。
func disconnectedDesktop() bool {
	var current, count uint32
	var sessions *windows.WTS_SESSION_INFO
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &current) != nil ||
		windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count) != nil {
		return false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	for _, session := range unsafe.Slice(sessions, count) {
		if session.SessionID == current {
			return session.State == windows.WTSDisconnected
		}
	}
	return false
}

// TestNativeMaterialCardPointerRegion 验证 framed 窗口以原生客户区接收指针，
// 不再依赖透明卡片的 Painted 命中或客户区外的软件阴影留白。保存并恢复光标，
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
	// 这里只测试客户区指针路由；停止前台轮询避免光标移动影响测试窗口生命周期。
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
	move := func(at core.Point) {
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
		// 查询实际扩展样式，确认 framed 窗口没有透明/分层输入路由。
		const gwlExStyle = ^uintptr(19) // GWL_EXSTYLE = -20
		surface.WaitUntil(2*time.Second, func() bool {
			style, _, _ := getWindowLongPtr.Call(handle.Handle, gwlExStyle)
			return style&0x00080000 == 0 && style&0x00000020 == 0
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
		inside := core.Point{X: card.Origin.X + card.Size.Width - 16, Y: card.Origin.Y + launcher.HeaderHeight + 100}
		// 正式启动器始终 framed + Auto：窗口内接收原生指针，阴影在 HWND 客户区外。
		move(inside)
		style, _, _ := getWindowLongPtr.Call(handle.Handle, ^uintptr(19))
		if style&0x00080000 != 0 || style&0x00000020 != 0 {
			t.Fatalf("材质 %v：framed 窗口不应设置 layered/transparent 输入样式：%#x", material, style)
		}
		t.Logf("材质 %v：framed 客户区由原生窗口接收指针", material)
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
		requireNotClosed(t, session)
	}
}

// TestNativeEmbeddedMaterialHasNoOuterBand 覆盖内嵌设置的实际材质边界。
// 正文必须铺满客户区，圆角与阴影由 DWM 提供；不能靠关闭材质消除外圈。
func TestNativeEmbeddedMaterialHasNoOuterBand(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生材质与窗口边界")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	inst := h.host.current
	h.app.Post(func() {
		// 视觉专项不以测试桌面的前台授权为前提，不替代失焦专项。
		inst.panel.stopFocusWatch()
		h.host.showSettings()
	})
	h.app.Settle()
	surface := windowSurfaces(h.app)[0]
	surface.WaitFor("id:app-settings-window-material", 3*time.Second)
	windowID := surface.Config().ID
	var baseline core.WindowFrame
	var native desktop.NativeHandle
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
	}{
		{name: "default", material: desktop.WindowMaterialNone},
		{name: "mica", material: desktop.WindowMaterialMica},
		{name: "acrylic", material: desktop.WindowMaterialAcrylic},
		{name: "mica-alt", material: desktop.WindowMaterialTabbed},
	} {
		var saveErr error
		h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, tc.material) })
		h.app.Settle()
		if saveErr != nil {
			t.Fatal(saveErr)
		}
		var client core.Size
		var handle desktop.NativeHandle
		var nativeOK bool
		surface.WaitUntil(3*time.Second, func() bool {
			var material desktop.WindowMaterial
			h.app.Post(func() {
				client = inst.panel.view.Env().Window()
				material = inst.panel.view.Env().WindowMaterial()
				handle, nativeOK = desktop.NativeWindow(inst.panel.view)
			})
			h.app.Settle()
			return material == tc.material && client.Width > 0 && client.Height > 0 && nativeOK
		})
		state := surface.WindowState()
		card := surface.Find("id:launcher-panel").Bounds()
		surface.Screenshot("material/boundary-settings-" + tc.name)
		t.Logf("%s：外框=%+v，客户区=%+v，正文卡片=%+v", tc.name, state.Frame, client, card)
		// 直接约束导致矩形外圈的空白区域，而非仅检查材质枚举或输入命中。
		if absPoints(card.Origin.X, 0) > 1 || absPoints(card.Origin.Y, 0) > 1 ||
			absPoints(card.Size.Width, client.Width) > 1 || absPoints(card.Size.Height, client.Height) > 1 {
			t.Errorf("%s：卡片外仍有材质留白：卡片=%+v，客户区=%+v", tc.name, card, client)
		}
		if tc.name == "default" {
			baseline, native = state.Frame, handle
		} else if handle != native || surface.Config().ID != windowID ||
			absPoints(state.Frame.X, baseline.X) > 1 || absPoints(state.Frame.Y, baseline.Y) > 1 ||
			absPoints(state.Frame.Width, baseline.Width) > 1 || absPoints(state.Frame.Height, baseline.Height) > 1 {
			t.Errorf("%s：材质切换改变原窗口或几何：之前=%+v，现在=%+v", tc.name, baseline, state.Frame)
		}
		var enabled, corners uint32
		for _, attribute := range []struct {
			id    uint32
			value *uint32
		}{
			{id: windows.DWMWA_NCRENDERING_ENABLED, value: &enabled},
			{id: windows.DWMWA_WINDOW_CORNER_PREFERENCE, value: &corners},
		} {
			if err := windows.DwmGetWindowAttribute(windows.HWND(handle.Handle), attribute.id,
				unsafe.Pointer(attribute.value), uint32(unsafe.Sizeof(*attribute.value))); err != nil {
				t.Fatalf("读取 DWM 窗口边界：%v", err)
			}
		}
		if enabled == 0 || corners != 2 {
			t.Errorf("%s：窗口没有系统圆角与阴影所需的原生外壳：rendering=%d corners=%d", tc.name, enabled, corners)
		}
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
