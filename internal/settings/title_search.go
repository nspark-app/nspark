package settings

import (
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// clearTitleSearch 以输入文本判断快速返回，不能只看下一帧才发布的 Query。
// 组合期由输入法处理 Esc，不用宿主清空来提前提交候选。
func clearTitleSearch(search *titlesearch.Search) bool {
	if search == nil {
		return false
	}
	state, err := search.Read()
	if err != nil || state.Composing || state.Text == "" {
		return false
	}
	return search.SetText("") == nil
}

// TitleSearchNode 只定制设置标题栏的标识；输入、IME 与生命周期由共享组件负责。
func TitleSearchNode(search *titlesearch.Search, view *core.Scope) core.Node {
	if search == nil {
		return nil
	}
	return search.Node(view, titlesearch.NodeOptions{
		TestID: "settings-title-search", Label: "搜索当前设置页",
	})
}
