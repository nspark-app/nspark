package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// detailFrameOptions 描述设置和市场详情页共享的宿主级外壳。
// 内容模块只提供标题、返回动作、右侧操作和正文；搜索、安装和权限逻辑由上层注入。
type detailFrameOptions struct {
	TestID  string
	Title   string
	Back    func()
	Actions []core.Node
	Body    core.Node
}

// detailFrame 统一详情页的标题栏、返回行为、操作区和可滚动正文。
func detailFrame(colors settingsTheme, options detailFrameOptions) core.Node {
	actions := append([]core.Node(nil), options.Actions...)
	return core.View{
		TestID: options.TestID,
		Style:  core.Style{Direction: core.Column, Width: core.Pct(100), Height: core.Pct(100)},
		Children: []core.Node{
			core.View{
				TestID: options.TestID + "-header",
				Style: core.Style{
					Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
					Height: core.Pt(44), Padding: core.Symmetric(0, 10),
					Borders: core.Edges{Bottom: 1}, BorderColor: colors.border,
				},
				Children: append([]core.Node{
					base.Button{
						TestID: options.TestID + "-back", Label: "返回",
						Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress: func(core.PressEvent) {
							if options.Back != nil {
								options.Back()
							}
						},
						Children: []core.Node{core.Icon{SVG: core.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>`)), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}},
					},
					core.Text{Content: options.Title, Style: core.Style{Color: colors.subtle, FontSize: 14}},
					core.View{Style: core.Style{FlexGrow: 1}},
				}, actions...),
			},
			core.Scroll{
				TestID:   options.TestID + "-scroll",
				Style:    core.Style{FlexGrow: 1, Width: core.Pct(100)},
				Children: []core.Node{options.Body},
			},
		},
	}
}
