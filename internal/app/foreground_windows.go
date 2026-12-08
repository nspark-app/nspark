//go:build windows

package app

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"golang.org/x/sys/windows"
)

// launcherForeground 判断启动器窗口是否仍是系统前台窗口。
// 平台尚未发布原生句柄时返回 true，避免无头测试或窗口初始化阶段误隐藏。
func launcherForeground(view *core.Scope) bool {
	handle, ok := desktop.NativeWindow(view)
	if !ok || handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		return true
	}
	foreground := windows.GetForegroundWindow()
	return foreground == 0 || uintptr(foreground) == handle.Handle
}
