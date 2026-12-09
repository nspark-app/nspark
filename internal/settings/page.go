package settings

import "github.com/nsgo-dev/nsgo/core"

// PageState 保存内置设置在窗口重挂时需要保留的页面选择，不持有窗口和安装资源。
// NSGo 0.5.0 的 Holder 不能跨 Tree；菜单、风险弹层、焦点和滚动位置不属于迁移状态。
type PageState struct {
	selectedID *core.Signal[string]
	// pluginFilter 保存已安装列表的“全部/更新”筛选；只是页面选择。
	pluginFilter *core.Signal[string]
	market       marketPageState
}

// marketPageState 保存市场页的导航、分类筛选和“换一批”轮次。
type marketPageState struct {
	open     *core.Signal[bool]
	category *core.Signal[string]
	seed     *core.Signal[uint64]
}

// NewPageState 为一次设置实例创建可在同一应用图内重新挂载的页面状态。
func NewPageState(cx *core.Scope) *PageState {
	return &PageState{
		selectedID:   core.NewSignal(cx, ""),
		pluginFilter: core.NewSignal(cx, "all"),
		market: marketPageState{
			open:     core.NewSignal(cx, false),
			category: core.NewSignal(cx, ""),
			seed:     core.NewSignal(cx, uint64(0)),
		},
	}
}
