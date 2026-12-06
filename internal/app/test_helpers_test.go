package app

import (
	"runtime"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// requireWindowsStore 仅在 Windows 上运行真实 Store 文件系统测试。
func requireWindowsStore(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("install.Store 仅在 Windows 实现")
	}
}

// testDesktopEnvironment 让无头测试模拟 Windows 桌面环境。
func testDesktopEnvironment() nsgotest.Option {
	return nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop})
}

// appAppearance 在图线程读取应用作用域的有效外观。
func appAppearance(t *testing.T, app *nsgotest.App, cx *core.Scope) core.Appearance {
	t.Helper()
	got := make(chan core.Appearance, 1)
	app.Post(func() { got <- cx.Env().Appearance() })
	app.Settle()
	select {
	case appearance := <-got:
		return appearance
	default:
		t.Fatal("未能读取应用外观")
		return core.AppearanceSystem
	}
}
