//go:build windows

package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	platformwindows "github.com/nspark-dev/nspark/internal/platform/windows"
)

// applyPluginTaskbarIdentity 给分离后的插件窗口设置独立 AppUserModelID 与图标。
//
// HWND 由 NSGo 在窗口创建后报告；句柄未就绪或属性写入失败时按有界次数重试，
// 窗口已销毁则停止，最终写入错误记录到应用日志。图标在后台读取，失败不阻塞分离或运行。
func applyPluginTaskbarIdentity(owner, view *core.Scope, pluginID string, logger *slog.Logger,
	loadIcon func(context.Context) ([]byte, error),
) {
	if owner == nil || view == nil || pluginID == "" {
		return
	}
	applyPluginTaskbarIdentityWithSetter(owner, view, pluginID, logger,
		platformwindows.SetWindowAppUserModelID, loadIcon)
}

// applyPluginTaskbarIdentityWithSetter 验证属性写入失败后的有界重试与诊断。
func applyPluginTaskbarIdentityWithSetter(owner, view *core.Scope, pluginID string, logger *slog.Logger,
	setIdentity func(uintptr, string) error,
	loadIcon func(context.Context) ([]byte, error),
) {
	if owner == nil || view == nil || pluginID == "" {
		return
	}
	var identityErr error
	apply := func() bool {
		identityErr = nil
		if view.Disposed() {
			return true
		}
		handle, ok := desktop.NativeWindow(view)
		if !ok || handle.Kind != core.NativeHandleWin32 || handle.Handle == 0 {
			return false
		}
		identityErr = setIdentity(handle.Handle, pluginAppUserModelID(pluginID))
		return identityErr == nil
	}
	if !apply() {
		attempts := 0
		var retry func()
		retry = func() {
			owner.AfterFunc(120*time.Millisecond, func() {
				attempts++
				if apply() || attempts >= 5 {
					if attempts >= 5 && identityErr != nil && logger != nil {
						logger.Warn("set plugin taskbar identity", "plugin_id", pluginID, "error", identityErr)
					}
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
