package settings

import "github.com/nsgo-dev/nsgo/core"

// PageState 保存内置设置在窗口重挂时需要保留的页面选择，不持有窗口和安装资源。
// NSGo 0.5.0 的 Holder 不能跨 Tree；菜单、风险弹层、焦点和滚动位置不属于迁移状态。
type PageState struct {
	selectedID *core.Signal[string]
	marketOpen *core.Signal[bool]
}

// NewPageState 为一次设置实例创建可在同一应用图内重新挂载的页面状态。
func NewPageState(cx *core.Scope) *PageState {
	return &PageState{
		selectedID: core.NewSignal(cx, ""),
		marketOpen: core.NewSignal(cx, false),
	}
}
