//go:build windows

package app

import (
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	platformwindows "github.com/nspark-dev/nspark/internal/platform/windows"
)

// applyPluginTaskbarIdentity 给分离后的插件窗口设置独立 AppUserModelID。
//
// HWND 由 NSGo 在窗口创建后报告；若首次读取尚不可用，按有界次数重试，
// 窗口已销毁则停止。失败只影响任务栏分组，不阻塞分离或插件运行。
func applyPluginTaskbarIdentity(owner, view *core.Scope, pluginID string) {
	if owner == nil || view == nil || pluginID == "" {
		return
	}
	apply := func() bool {
		if view.Disposed() {
			return true
		}
		handle, ok := desktop.NativeWindow(view)
		if !ok || handle.Kind != core.NativeHandleWin32 || handle.Handle == 0 {
			return false
		}
		_ = platformwindows.SetWindowAppUserModelID(handle.Handle, pluginAppUserModelID(pluginID))
		return true
	}
	if apply() {
		return
	}

	attempts := 0
	var retry func()
	retry = func() {
		owner.AfterFunc(120*time.Millisecond, func() {
			attempts++
			if apply() || attempts >= 5 {
				return
			}
			retry()
		})
	}
	retry()
}
