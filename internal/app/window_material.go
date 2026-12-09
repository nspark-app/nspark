package app

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// initialWindowMaterial 为 Windows 窗口预备材质合成通道。
// NSGo 0.5.0 只能在创建时具备该通道的窗口中切换材质；窗口保持隐藏，
// bindWindowMaterial 在首次显示前恢复用户选择，None 不表示默认开启云母。
func initialWindowMaterial(cx *core.Scope) desktop.WindowMaterial {
	material := core.Untracked(cx, func() desktop.WindowMaterial {
		return settingsview.ReadSavedWindowMaterial(cx)
	})
	if material == desktop.WindowMaterialNone && cx.Env().OS() == core.OSWindows {
		return desktop.WindowMaterialMica
	}
	return material
}

// bindWindowMaterial 在窗口内容的稳定作用域同步应用私有外观设置。
// plainTransparent 仅供使用软件阴影的透明卡片；Windows 启动器与独立窗始终有框，
// 正文铺满客户区，圆角和阴影交给系统。材质只改变底材，不切换窗口装饰。
// 实际材质由 NSGo 环境报告，不以保存值冒充系统已成功应用。
func bindWindowMaterial(view *core.Scope, plainTransparent func() bool) {
	// Effect 延迟到外层批次结束；先同步排入用户材质，避免同批次的 Focus
	// 先显示创建时预备的云母。Untracked 不让初始化订阅 KV 后重挂正文。
	material := core.Untracked(view, func() desktop.WindowMaterial {
		return settingsview.ReadSavedWindowMaterial(view)
	})
	desktop.SetWindowMaterial(view, material)
	view.Effect(func() {
		next := settingsview.ReadSavedWindowMaterial(view)
		if next != material {
			material = next
			desktop.SetWindowMaterial(view, next)
		}
	})
	view.Effect(func() {
		transparent := plainTransparent != nil && plainTransparent()
		desktop.SetWindowTransparent(view, transparent)
		desktop.SetWindowShadow(view, !transparent)
		pointer := desktop.WindowPointerAuto
		if transparent {
			pointer = desktop.WindowPointerPainted
		}
		desktop.SetWindowPointerEvents(view, pointer)
	})
}
