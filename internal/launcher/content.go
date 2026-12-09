package launcher

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// HeaderHeight 是搜索和嵌入内容共用的顶部栏高度，不额外增加一条设置标题栏。
const HeaderHeight = searchBarHeight

// contentBar 沿用 ZTools 的当前内容胶囊、返回按钮和右侧上下文操作区。
// 不放一个不能搜索正文的输入框，也不把尚未实现的插件动作画成空按钮。
func (s *state) contentBar(colors palette, content *Content) core.Node {
	children := []core.Node{
		base.Button{
			TestID: "panel-content-back", Label: "返回搜索", AutoFocus: content.FocusBack,
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			Style: core.Style{
				Height: core.Pt(32), Direction: core.Row, AlignItems: core.AlignCenter,
				ColumnGap: 8, Padding: core.Symmetric(0, 10), CornerRadius: 6,
				Background: colors.selected, Color: colors.text,
				Hover:        &core.Style{Background: colors.hover},
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text},
			},
			OnPress: func(core.PressEvent) {
				if content.Back != nil {
					content.Back()
				}
			},
			Children: []core.Node{
				core.Text{TestID: "panel-content-title", Content: content.Title,
					Style: core.Style{FontSize: 14, FontWeight: core.FontWeightSemibold}},
				core.Text{Content: "×", Style: core.Style{FontSize: 16, Color: colors.subtle}},
			},
		},
	}
	if content.Center != nil {
		children = append(children, content.Center)
	}
	children = append(children,
		core.View{Style: core.Style{FlexGrow: 1}},
		content.Actions,
	)

	return core.View{
		TestID:  "launcher-header",
		Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		Style: core.Style{
			Height: core.Pt(HeaderHeight), Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Edges{Left: 8, Right: 8}, ColumnGap: 8,
			Borders: core.Edges{Bottom: 1}, BorderColor: colors.border,
		},
		Children: children,
	}
}
