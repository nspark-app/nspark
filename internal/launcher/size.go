package launcher

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// ContentSizeWithinWorkArea 将视觉内容限制在当前显示器的工作区内。
// 透明卡片为阴影留白，有框窗口扣除平台实际报告的非客户区，不写死边框或 DPI。
// 应在局部样式或布局绑定内读取，不能因尺寸报告变化重挂插件正文。
func ContentSizeWithinWorkArea(cx *core.Scope, size core.Size) core.Size {
	area := cx.Env().Display().VisibleFrame.Size
	insets := WindowInsets(cx)
	if desktop.Transparent(cx) {
		insets = core.Size{Width: 2 * PanelShadowInset, Height: 2 * PanelShadowInset}
	}
	if area.Width > 0 {
		size.Width = min(size.Width, max(1, area.Width-insets.Width))
	}
	if area.Height > 0 {
		size.Height = min(size.Height, max(1, area.Height-insets.Height))
	}
	return size
}

// WindowInsets 以同一窗口的外框与客户区报告测量原生装饰占用。
// 隐藏创建阶段报告尚未齐全时返回零；客户区约束仍由 NSGo 补足原生装饰。
func WindowInsets(cx *core.Scope) core.Size {
	frame, client := desktop.Frame(cx), cx.Env().Window()
	if desktop.Transparent(cx) || frame.Width <= 0 || frame.Height <= 0 ||
		client.Width <= 0 || client.Height <= 0 || cx.Env().Minimized() {
		return core.Size{}
	}
	return core.Size{
		Width:  max(0, frame.Width-client.Width),
		Height: max(0, frame.Height-client.Height),
	}
}
