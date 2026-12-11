//go:build !windows

package app

import "github.com/nsgo-dev/nsgo/core"

// applyPluginTaskbarIdentity 在非 Windows 平台不做任何事；任务栏身份仅 Windows 有。
func applyPluginTaskbarIdentity(*core.Scope, *core.Scope, string) {}
