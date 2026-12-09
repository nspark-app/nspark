package launcher

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// WindowSurfaceBackground 为应用绘制区选择实色回退或材质叠色。
// NSGo 0.5.0 的 Windows 多窗口没有运行期原生外观广播；强制主题时使用
// 半透明中性主题层缓解正文与底材明暗冲突，不表示原生材质/系统按钮已同步。
// 本函数应在窗口的一层背景 StyleFunc 中调用，不能在父子容器重复叠色。
func WindowSurfaceBackground(cx *core.Scope, background core.Color) core.Color {
	if !desktop.ShowsMaterial(cx) || cx.Env().IncreaseContrast() {
		return background
	}
	if forcedWindowsAppearance(cx) {
		// 沿用参考独立标题栏的 72% 叠层，保留底材透色而非覆盖成固定实色。
		return background.Faded(0.72)
	}
	return core.Transparent
}

// forcedWindowsAppearance 只识别应用的显式主题，不读取或改写系统主题。
// NSGo 没有公开原生 HWND 的当前明暗报告，因此不猜测它与应用是否一致。
func forcedWindowsAppearance(cx *core.Scope) bool {
	return cx.Env().OS() == core.OSWindows && cx.Env().Appearance() != core.AppearanceSystem
}
