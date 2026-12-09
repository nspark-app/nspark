package settings

import (
	"strings"

	"github.com/nsgo-dev/nsgo/core"
)

// TitleSearch 是设置窗口标题栏的搜索状态，由宿主创建并放入窗口作用域。
//
// 页面只更新占位符与可见性并读取查询词；输入控件由标题栏挂载，切换页面时
// 清空旧查询，避免把上一个页面的筛选带入下一个页面。
type TitleSearch struct {
	text        *core.Signal[string]
	placeholder *core.Signal[string]
	visible     *core.Signal[bool]
}

// NewTitleSearch 创建一个隐藏的标题栏搜索状态。
func NewTitleSearch(cx *core.Scope) *TitleSearch {
	return &TitleSearch{
		text:        core.NewSignal(cx, ""),
		placeholder: core.NewSignal(cx, ""),
		visible:     core.NewSignal(cx, false),
	}
}

// SetPage 更新当前页的占位符与可见性；页面变化时清空旧查询。
func (search *TitleSearch) SetPage(placeholder string, visible bool) {
	if search == nil {
		return
	}
	if search.placeholder.GetUntracked() != placeholder || search.visible.GetUntracked() != visible {
		search.text.Set("")
	}
	search.placeholder.Set(placeholder)
	search.visible.Set(visible)
}

// Query 返回去掉首尾空白的搜索词；读取会订阅文本变化。
func (search *TitleSearch) Query() string {
	if search == nil {
		return ""
	}

	return strings.TrimSpace(search.text.Get())
}

// Node 构建标题栏输入；当前页不需要搜索时返回 nil。
func (search *TitleSearch) Node(cx *core.Scope) core.Node {
	if search == nil {
		return nil
	}

	return core.Dynamic(func(inner *core.Scope) core.Node {
		if !search.visible.Get() {
			return nil
		}
		background, text, placeholder := core.RGBA(0x000000, 0.05), core.RGB(0x222222), core.RGB(0x8A8A8A)
		if inner.Env().Dark() {
			background, text, placeholder = core.RGBA(0xFFFFFF, 0.08), core.RGB(0xF2F2F2), core.RGB(0x9A9A9A)
		}

		return core.Input{
			TestID: "settings-title-search",
			Role:   core.RoleSearchField,
			Label:  "搜索当前设置页",
			PlaceholderFunc: func() string {
				return search.placeholder.Get()
			},
			Value:    search.text.Get,
			OnChange: func(value string) { search.text.Set(value) },
			Style: core.Style{
				Width: core.Pt(260), Height: core.Pt(28),
				Padding: core.Symmetric(0, 10), Background: background,
				CornerRadius: 6, FontSize: 12, Color: text, PlaceholderColor: placeholder,
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: text},
			},
		}
	})
}
