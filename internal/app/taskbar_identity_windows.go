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
func applyPluginTaskbarIdentity(view *core.Scope, pluginID string, logger *slog.Logger,
	loadIcon func(context.Context) ([]byte, error),
) {
	applyPluginTaskbarIdentityWithSetter(view, pluginID, logger,
		platformwindows.SetWindowAppUserModelID, loadIcon)
}

// 分离操作可能来自临时菜单作用域，重试与图标读取均由窗口自身管理。
func applyPluginTaskbarIdentityWithSetter(view *core.Scope, pluginID string, logger *slog.Logger,
	setIdentity func(uintptr, string) error,
	loadIcon func(context.Context) ([]byte, error),
) {
	if view == nil || view.Disposed() || pluginID == "" {
		return
	}
	identity := pluginAppUserModelID(pluginID)
	var apply func()
	retries := 0
	apply = func() {
		handle, ok := desktop.NativeWindow(view)
		var identityErr error
		if ok && handle.Kind == core.NativeHandleWin32 && handle.Handle != 0 {
			if loadIcon != nil {
				loadTaskbarIcon(view, loadIcon)
				loadIcon = nil
			}
			identityErr = setIdentity(handle.Handle, identity)
			if identityErr == nil {
				return
			}
		}
		if retries < 5 {
			retries++
			view.AfterFunc(120*time.Millisecond, apply)
		} else if logger != nil && identityErr != nil {
			logger.Warn("set plugin taskbar identity", "plugin_id", pluginID, "error", identityErr)
		}
	}
	view.Run(apply)
}

// Context 只能在图线程取得；Post 会自动丢弃已关闭窗口的迟到结果。
func loadTaskbarIcon(view *core.Scope, loadIcon func(context.Context) ([]byte, error)) {
	ctx := view.Context()
	go func() {
		data, err := loadIcon(ctx)
		if err != nil || len(data) == 0 || ctx.Err() != nil {
			return
		}
		icon, err := platformwindows.DecodeWindowIcon(data)
		if err != nil || ctx.Err() != nil {
			return
		}
		view.Post(func() {
			handle, ok := desktop.NativeWindow(view)
			if !ok || handle.Kind != core.NativeHandleWin32 || handle.Handle == 0 {
				return
			}
			release, err := icon.Apply(handle.Handle)
			if err != nil {
				return
			}
			view.Cleanup(release)
		})
	}()
}
