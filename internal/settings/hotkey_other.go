//go:build !windows

package settings

import "github.com/nsgo-dev/nsgo/core"

// hotkeyWindowHasKeyboard 不把 Windows 原生焦点实现扩展为其他平台支持承诺。
// 非 Windows 构建继续使用录入器的可见性、Lifecycle 和控件焦点约束。
func hotkeyWindowHasKeyboard(*core.Scope) bool { return true }

// watchHotkeyWindowKeyboard 的非 Windows 路径由录入器已有生命周期订阅负责取消。
func watchHotkeyWindowKeyboard(*core.Scope, func()) func() { return func() {} }
