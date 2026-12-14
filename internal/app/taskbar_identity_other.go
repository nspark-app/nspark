//go:build !windows

package app

import (
	"context"
	"log/slog"
)

// applyPluginTaskbarIdentity 在非 Windows 平台不做任何事；任务栏身份仅 Windows 有。
func applyPluginTaskbarIdentity(*mainPanel, string, *slog.Logger, func(context.Context) (string, error)) {
}
