package settings

import (
	"time"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// pluginMarketBanner 在市场列表顶部轮换真实插件条目；无条目时不占位。
func pluginMarketBanner(snapshot MarketState, page *marketPageState, colors settingsTheme) core.Node {
	entries := pluginMarketSorted(snapshot.Entries)
	if len(entries) == 0 {
		return nil
	}
	if len(entries) > 1 {
		return core.Func(func(cx *core.Scope) core.Node {
			var arm func()
			arm = func() {
				cx.AfterFunc(6*time.Second, func() {
					page.advanceBanner(len(entries))
					arm()
				})
			}
			arm()
			return core.Dynamic(func(*core.Scope) core.Node {
				page.banner.Get()
				return pluginMarketBannerCard(entries, page, colors)
			})
		})
	}
	return pluginMarketBannerCard(entries, page, colors)
}

// pluginMarketBannerCard 展示当前推荐；手动轮换按钮位于卡片外，避免嵌套 pressable。
func pluginMarketBannerCard(entries []market.Entry, page *marketPageState, colors settingsTheme) core.Node {
	entry := entries[page.banner.Get()%uint64(len(entries))]
	source := "官方目录"
	if entry.Source == market.SourceThirdParty {
		source = "第三方 · 未验证"
	}
	return core.View{TestID: "plugin-market-banner-row", Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
		base.Button{
			TestID: "plugin-market-banner", Label: "插件推荐：" + entry.Name,
			Style: core.Style{
				Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12,
				FlexGrow: 1, MinWidth: core.Pt(0), Height: core.Pt(104), Padding: core.Symmetric(16, 18),
				CornerRadius: 10, BorderWidth: 1, BorderColor: colors.border,
			},
			StyleFunc: func() core.Style {
				return core.Style{Background: colors.surfaceColors().card, Hover: &core.Style{Background: colors.surfaceColors().hover}}
			},
			OnPress: func(core.PressEvent) { page.openDetail(entry.ID) },
			Children: []core.Node{
				pluginMarketIconTile(pluginMarketCategoryStyle(pluginMarketCategory(entry)), 64, 34),
				core.View{Style: core.Style{Direction: core.Column, Gap: 6, FlexGrow: 1}, Children: []core.Node{
					core.Text{Content: entry.Name, MaxLines: 1, Style: core.Style{Color: colors.text, FontSize: 18, FontWeight: core.FontWeightSemibold}},
					core.Text{Content: entry.Description, MaxLines: 2, Style: core.Style{Color: colors.subtle, FontSize: 12}},
					core.Text{Content: source + " · v" + entry.Version, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 10}},
				}},
				core.Icon{SVG: lucide.ChevronRight(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16), Color: colors.subtle}},
			},
		},
		base.Button{TestID: "plugin-market-banner-next", Label: "下一款推荐", Style: pluginSettingsSecondaryButtonStyle(colors),
			OnPress:  func(core.PressEvent) { page.advanceBanner(len(entries)) },
			Children: []core.Node{core.Text{Content: "换一个"}}},
	}}
}
