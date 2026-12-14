//go:build windows

package app

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	platformwindows "github.com/nspark-dev/nspark/internal/platform/windows"
)

// applyPluginTaskbarIdentity 给分离后的插件窗口设置独立 AppUserModelID 与图标。
//
// HWND 由 NSGo 在窗口创建后报告；句柄未就绪或属性写入失败时按有界次数重试，
// 窗口已销毁则停止，最终写入错误记录到应用日志。图标在后台读取，失败不阻塞分离或运行。
func applyPluginTaskbarIdentity(panel *mainPanel, pluginID string, logger *slog.Logger,
	loadIcon func(context.Context) (string, error),
) {
	applyPluginTaskbarIdentityWithSetter(panel, pluginID, logger,
		platformwindows.SetWindowAppUserModelID, loadIcon)
}

// 分离操作可能来自临时菜单作用域，重试与图标读取均由窗口自身管理。
func applyPluginTaskbarIdentityWithSetter(panel *mainPanel, pluginID string, logger *slog.Logger,
	setIdentity func(uintptr, string) error,
	loadIcon func(context.Context) (string, error),
) {
	if panel == nil || panel.view == nil || panel.view.Disposed() || pluginID == "" {
		return
	}
	view := panel.view
	identity := pluginAppUserModelID(pluginID)
	var apply func()
	retries := 0
	apply = func() {
		handle, ok := desktop.NativeWindow(view)
		var identityErr error
		if ok && handle.Kind == core.NativeHandleWin32 && handle.Handle != 0 {
			if loadIcon != nil {
				loadTaskbarIcon(panel, loadIcon)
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
func loadTaskbarIcon(panel *mainPanel, loadIcon func(context.Context) (string, error)) {
	view := panel.view
	ctx := view.Context()
	go func() {
		uri, err := loadIcon(ctx)
		encoded, ok := strings.CutPrefix(uri, "data:image/png;base64,")
		if err != nil || !ok || ctx.Err() != nil {
			return
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(data) == 0 || ctx.Err() != nil {
			return
		}
		icon, err := platformwindows.DecodeWindowIcon(data)
		if err != nil || ctx.Err() != nil {
			return
		}
		view.Post(func() {
			panel.detachedIcon.Set(uri)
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
