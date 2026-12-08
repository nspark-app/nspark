//go:build windows && integration

package settings

import (
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestNativeHotkeyRecordingWindowFocusLoss 区分窗口级失焦释放与控件树内 Blur。
// 只切换本次测试的两个窗口，不注入物理系统按键或关闭其他应用。
func TestNativeHotkeyRecordingWindowFocusLoss(t *testing.T) {
	if nsgotest.Target() != "windows" || os.Getenv("NSPARK_TEST_FOREGROUND") != "1" {
		t.Skip("需在允许测试窗口切换前台的 Windows 桌面设置 NSPARK_TEST_FOREGROUND=1")
	}
	h := startHotkeyViewHarness(t)
	var other *desktop.Window
	h.app.Post(func() {
		other = desktop.OpenWindow(h.scope, desktop.WindowOptions{
			Title: "NSpark 快捷键录入失焦测试", Width: 300, Height: 160, Hidden: true,
		}, func(*core.Scope) core.Node {
			return core.Text{TestID: "hotkey-test-other-window", Content: "本次测试的失焦目标"}
		})
		other.Focus()
	})
	h.app.Settle()
	target := h.app.Surface("id:hotkey-test-other-window")
	target.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, other) })
	h.app.Post(h.window.Focus)
	h.app.Settle()
	// Panel 不激活应用，WindowState.Focused 只比较全局前台 HWND；改查本线程真实键盘焦点。
	h.surface.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, h.window) })
	h.start()
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	if len(h.requests) != 0 || h.started != 1 || h.ended != 0 {
		t.Fatal("主键仍按住时已提交或提前取消录入")
	}

	// Win32 换焦会先 releaseKeys 合成 KeyUp；此 panel 不配置 HideOnBlur，不能靠隐藏掩盖误提交。
	h.app.Post(other.Focus)
	h.app.Settle()
	target.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, other) })
	h.surface.WaitUntil(2*time.Second, func() bool { return !testWindowHasKeyboard(t, h.app, h.window) })
	if !h.surface.WindowState().Visible {
		t.Fatal("失焦测试 panel 意外隐藏，未覆盖可见但失去键盘焦点的路径")
	}
	if h.started != h.ended || len(h.requests) != 0 {
		t.Fatalf("窗口换焦的合成释放未取消录入或提交了候选：start=%d end=%d requests=%v", h.started, h.ended, h.requests)
	}

	// 回到原窗口后补来的释放不能提交过期候选，之后仍应能重新录入。
	h.app.Post(h.window.Focus)
	h.app.Settle()
	h.surface.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, h.window) })
	h.surface.KeyUp("k")
	h.surface.KeyUp("ctrl")
	h.requireIdle()
	if len(h.requests) != 0 {
		t.Fatalf("失焦后迟到释放仍提交候选：%v", h.requests)
	}
	h.start()
	h.surface.Key("ctrl+j")
	h.requireIdle()
	if len(h.requests) != 1 || h.requests[0] != "ctrl+j" {
		t.Fatalf("重新录入未恢复正常提交：%v", h.requests)
	}
	loseKeyboard := func(modifier bool) {
		t.Helper()
		h.start()
		if modifier {
			h.surface.KeyDown("ctrl")
		}
		h.app.Post(other.Focus)
		h.app.Settle()
		target.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, other) })
		// 原生测试也使用手动应用时钟；推进录入期间的检查，不用真实等待冒充定时器运行。
		h.app.Advance(150 * time.Millisecond)
		// 没有候选主键时不会进入候选 KeyUp，仍须主动结束录入并归还暂停责任。
		h.surface.WaitUntil(2*time.Second, func() bool { return h.started == h.ended })
		if len(h.requests) != 1 {
			t.Fatalf("无候选的窗口失焦仍发出请求：%v", h.requests)
		}
		h.app.Post(h.window.Focus)
		h.app.Settle()
		h.surface.WaitUntil(2*time.Second, func() bool { return testWindowHasKeyboard(t, h.app, h.window) })
		if modifier {
			h.surface.KeyUp("ctrl")
		}
		h.requireIdle()
	}
	loseKeyboard(false) // 尚未按键时换焦。
	loseKeyboard(true)  // 仅按住修饰键时换焦。
}

// testWindowHasKeyboard 核对所属 GUI 线程的键盘焦点，不用跨应用前台激活代替本应用换焦。
func testWindowHasKeyboard(t *testing.T, app *nsgotest.App, window *desktop.Window) bool {
	t.Helper()
	var handle desktop.NativeHandle
	app.Post(func() { handle, _ = window.NativeHandle() })
	app.Settle()
	if handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		t.Fatal("测试窗口尚无 Win32 句柄")
	}
	hwnd := windows.HWND(handle.Handle)
	thread, err := windows.GetWindowThreadProcessId(hwnd, nil)
	if err != nil {
		t.Fatalf("读取测试窗口线程：%v", err)
	}
	info := windows.GUIThreadInfo{Size: uint32(unsafe.Sizeof(windows.GUIThreadInfo{}))}
	if err := windows.GetGUIThreadInfo(thread, &info); err != nil {
		t.Fatalf("读取测试窗口焦点：%v", err)
	}
	return info.Focus == hwnd
}
