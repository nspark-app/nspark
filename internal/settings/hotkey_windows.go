package settings

import (
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"golang.org/x/sys/windows"
)

// hotkeyWindowHasKeyboard 核对录入窗口所属 GUI 线程的实际键盘焦点。
// NSGo 会在窗口失焦时先合成 KeyUp、再更新可见性；树内焦点和应用 Lifecycle 不能替代此检查。
// 只查询自身窗口，不枚举其他应用、不监听键盘，也不要求非激活面板成为全局前台窗口。
func hotkeyWindowHasKeyboard(cx *core.Scope) bool {
	handle, ok := desktop.NativeWindow(cx)
	if !ok {
		// 无原生句柄的宿主（如无头树）由调用方的可见性、Lifecycle 和控件焦点约束。
		return true
	}
	if handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		return false
	}
	hwnd := windows.HWND(handle.Handle)
	thread, err := windows.GetWindowThreadProcessId(hwnd, nil)
	if err != nil || thread == 0 {
		return false
	}
	info := windows.GUIThreadInfo{Size: uint32(unsafe.Sizeof(windows.GUIThreadInfo{}))}
	return windows.GetGUIThreadInfo(thread, &info) == nil && info.Focus == hwnd
}

// watchHotkeyWindowKeyboard 仅在录入期间检查自身窗口焦点，补足无候选时不会收到 KeyUp 的路径。
// NSGo 0.5.0 没有公开的窗口键盘焦点订阅；不安装系统钩子，不在录入之外轮询。
func watchHotkeyWindowKeyboard(cx *core.Scope, lost func()) func() {
	if _, ok := desktop.NativeWindow(cx); !ok {
		return func() {}
	}
	stopped := false
	var stopTimer func() bool
	var check func()
	check = func() {
		if stopped {
			return
		}
		if !hotkeyWindowHasKeyboard(cx) {
			lost()
			return
		}
		stopTimer = cx.AfterFunc(100*time.Millisecond, check)
	}
	stopTimer = cx.AfterFunc(100*time.Millisecond, check)
	return func() {
		if stopped {
			return
		}
		stopped = true
		stopTimer()
	}
}
