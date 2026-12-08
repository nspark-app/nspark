//go:build !windows

package app

import "github.com/nsgo-dev/nsgo/core"

// launcherForeground 在非 Windows 平台不做逐窗口前台判断。
// Windows 首发以外仍复用托盘、快捷键等唤起路径，失焦隐藏保持平台默认行为。
func launcherForeground(*core.Scope) bool { return true }
