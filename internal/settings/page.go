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

// marketPageState 只保存独立市场分组内的浏览状态，不负责切换设置分组。
type marketPageState struct {
	category  *core.Signal[string]
	list      *core.Signal[string]
	seed      *core.Signal[uint64]
	banner    *core.Signal[uint64]
	detailID  *core.Signal[string]
	detailTab *core.Signal[string]
}

// reset 返回市场首页；查询由通用标题栏搜索单独清理。
func (p *marketPageState) reset() {
	p.category.Set("")
	p.list.Set("")
	p.detailID.Set("")
	p.detailTab.Set("details")
}

func (p *marketPageState) openDetail(id string) {
	p.detailTab.Set("details")
	p.detailID.Set(id)
}

func (p *marketPageState) advanceBanner(count int) {
	if count > 1 {
		p.banner.Set((p.banner.GetUntracked() + 1) % uint64(count))
	}
}

func (p *marketPageState) closeDetail() {
	p.detailID.Set("")
	p.detailTab.Set("details")
}

// back 只退出市场内层筛选，不把一级市场分组当作已安装插件的子页。
func (p *marketPageState) back() bool {
	if p.detailID.GetUntracked() != "" {
		p.closeDetail()
		return true
	}
	if p.category.GetUntracked() == "" && p.list.GetUntracked() == "" {
		return false
	}
	p.reset()
	return true
}

// NewPageState 为一次设置实例创建可在同一应用图内重新挂载的页面状态。
func NewPageState(cx *core.Scope) *PageState {
	return &PageState{
		selectedID:   core.NewSignal(cx, ""),
		pluginFilter: core.NewSignal(cx, "all"),
		market: marketPageState{
			category:  core.NewSignal(cx, ""),
			list:      core.NewSignal(cx, ""),
			seed:      core.NewSignal(cx, uint64(0)),
			banner:    core.NewSignal(cx, uint64(0)),
			detailID:  core.NewSignal(cx, ""),
			detailTab: core.NewSignal(cx, "details"),
		},
	}
}
