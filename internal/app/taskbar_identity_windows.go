//go:build windows

package app

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	platformwindows "github.com/nspark-dev/nspark/internal/platform/windows"
)

// applyPluginTaskbarIdentity 给分离后的插件窗口设置独立 AppUserModelID 与图标。
//
// HWND 由 NSGo 在窗口创建后报告；若首次读取尚不可用，按有界次数重试，
// 窗口已销毁则停止。图标在后台读取，失败只影响任务栏外观，不阻塞分离或运行。
func applyPluginTaskbarIdentity(owner, view *core.Scope, pluginID string,
	loadIcon func(context.Context) ([]byte, error),
) {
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
	if !apply() {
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

	if loadIcon == nil {
		return
	}
	go func() {
		data, err := loadIcon(owner.Context())
		if err != nil || len(data) == 0 {
			return
		}
		owner.Post(func() {
			if view.Disposed() {
				return
			}
			handle, ok := desktop.NativeWindow(view)
			if !ok || handle.Kind != core.NativeHandleWin32 || handle.Handle == 0 {
				return
			}
			release, err := platformwindows.SetWindowIconFromPNG(handle.Handle, data)
			if err != nil {
				return
			}
			view.Run(func() { view.Cleanup(release) })
		})
	}()
}
