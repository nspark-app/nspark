package settings

import (
	"strings"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

func marketEntryByID(entries []market.Entry, id string) (market.Entry, bool) {
	for _, entry := range entries {
		if entry.ID == id {
			return entry.Clone(), true
		}
	}
	return market.Entry{}, false
}

// pluginMarketDetailView 显示当前目录条目对应的 Release 详情和安装动作。
func pluginMarketDetailView(settings Options, pluginState installflow.State, colors settingsTheme, snapshot MarketState, entry market.Entry, page *marketPageState) core.Node {
	cx := colors.view
	cx.OnBackPress(func() bool { page.closeDetail(); return true })
	source := "官方目录"
	if entry.Source == market.SourceThirdParty {
		source = "第三方 · 未验证"
	}
	asset := entry.Release.Asset
	if asset == "" {
		asset = "NSpark Release 资产"
	}
	label, enabled := pluginMarketInstallLabel(settings, pluginState, snapshot, entry)
	return core.View{TestID: "plugin-market-detail", Style: core.Style{Direction: core.Column, Width: core.Pct(100), Height: core.Pct(100)}, Children: []core.Node{
		core.View{TestID: "plugin-market-detail-header", Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8, Height: core.Pt(44), Padding: core.Symmetric(0, 10), Borders: core.Edges{Bottom: 1}, BorderColor: colors.border}, Children: []core.Node{
			base.Button{TestID: "plugin-market-detail-back", Label: "返回插件市场", Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle, OnPress: func(core.PressEvent) { page.closeDetail() }, Children: []core.Node{core.Icon{SVG: lucide.ArrowLeft(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}}},
			core.Text{Content: "插件详情", Style: core.Style{Color: colors.subtle, FontSize: 14}},
			core.View{Style: core.Style{FlexGrow: 1}},
			pluginMarketDetailInstallButton(settings, colors, entry, label, enabled),
		}},
		core.Scroll{TestID: "plugin-market-detail-scroll", Style: core.Style{FlexGrow: 1, Width: core.Pct(100)}, Children: []core.Node{
			core.View{Style: core.Style{Direction: core.Column, Padding: core.Edges{Top: 16, Right: 20, Bottom: 32, Left: 20}}, Children: []core.Node{
				marketDetailHero(entry, source, asset, colors),
				marketDetailTabs(page, colors),
				core.Show{When: func() bool { return page.detailTab.Get() == "details" }, Then: func(*core.Scope) core.Node { return marketDetailDescription(entry, source, colors) }},
				core.Show{When: func() bool { return page.detailTab.Get() == "updates" }, Then: func(*core.Scope) core.Node { return marketDetailUpdates(entry, colors) }},
				core.Show{When: func() bool { return page.detailTab.Get() == "comments" }, Then: func(*core.Scope) core.Node { return pluginMarketStatusView(colors, "评论功能尚未开放", false) }},
			}},
		}},
	}}
}

func marketDetailHero(entry market.Entry, source, asset string, colors settingsTheme) core.Node {
	style := pluginMarketCategoryStyle(pluginMarketCategory(entry))
	return core.View{TestID: "plugin-market-detail-hero", Style: core.Style{Direction: core.Column, Gap: 16, Padding: core.Edges{Top: 8, Bottom: 18}}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16}, Children: []core.Node{
			pluginMarketIconTile(style, 64, 32),
			core.View{Style: core.Style{Direction: core.Column, Gap: 6, FlexGrow: 1}, Children: []core.Node{
				core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
					core.Text{TestID: "plugin-market-detail-name", Content: entry.Name, MaxLines: 1, Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
					marketSourceBadge(source, colors),
				}},
				core.Text{TestID: "plugin-market-detail-description", Content: entry.Description, MaxLines: 3, Style: core.Style{Color: colors.subtle, FontSize: 12}},
			}},
			marketDetailRepositoryLink(entry.Repository),
		}},
		core.View{TestID: "plugin-market-detail-stats", Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Padding: core.Symmetric(14, 0), Borders: core.Edges{Top: 1, Bottom: 1}, BorderColor: colors.border}, Children: []core.Node{
			marketDetailStat(colors, "开发者", repositoryOwner(entry.Repository), "developer"),
			marketDetailStat(colors, "版本", "v"+entry.Version, "version"),
			marketDetailStat(colors, "Release 资产", asset, "asset"),
			marketDetailStat(colors, "更新日期", marketFetchedLabel(entry.UpdatedAt), "updated"),
		}},
	}}
}

func marketDetailRepositoryLink(repository string) core.Node {
	return base.Button{TestID: "plugin-market-detail-repository-link", Label: "仓库 " + repository, Disabled: func() bool { return repository == "" },
		Style:    core.Style{Width: core.Pt(32), Height: core.Pt(32)},
		Children: []core.Node{core.Icon{SVG: lucide.Github(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}}}
}

func marketDetailStat(colors settingsTheme, label, value, id string) core.Node {
	return core.View{TestID: "plugin-market-detail-stat-" + id, Style: core.Style{Direction: core.Column, Gap: 6, FlexGrow: 1, AlignItems: core.AlignCenter}, Children: []core.Node{
		core.Text{Content: label, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 10}},
		core.Text{Content: value, MaxLines: 2, Style: core.Style{Color: colors.text, FontSize: 12}},
	}}
}

func marketSourceBadge(source string, colors settingsTheme) core.Node {
	return core.View{TestID: "plugin-market-detail-source", Style: core.Style{Padding: core.Symmetric(3, 7), CornerRadius: 4, Background: colors.surfaceColors().control}, Children: []core.Node{
		core.Text{Content: source, Style: core.Style{Color: colors.subtle, FontSize: 10}},
	}}
}

func marketDetailTabs(page *marketPageState, colors settingsTheme) core.Node {
	tabs := []struct{ id, label string }{{"details", "详情"}, {"updates", "更新日志"}, {"comments", "留言"}}
	children := make([]core.Node, 0, len(tabs))
	for _, tab := range tabs {
		tab := tab
		children = append(children, base.Button{TestID: "plugin-market-detail-tab-" + tab.id, Label: tab.label,
			Style:   core.Style{Height: core.Pt(36), Padding: core.Symmetric(0, 12), Color: colors.text},
			OnPress: func(core.PressEvent) { page.detailTab.Set(tab.id) }, Children: []core.Node{core.Text{Content: tab.label}}})
	}
	return core.View{TestID: "plugin-market-detail-tabs", Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Borders: core.Edges{Bottom: 1}, BorderColor: colors.border}, Children: children}
}

func marketDetailDescription(entry market.Entry, source string, colors settingsTheme) core.Node {
	capabilities := pluginPreviewCapabilitiesLabel(entry.Permissions)
	if len(entry.Permissions) == 0 {
		capabilities = "未声明"
	}
	return core.View{TestID: "plugin-market-detail-content", Style: core.Style{Direction: core.Column, Gap: 14, Padding: core.Edges{Top: 24}}, Children: []core.Node{
		core.Text{Content: entry.Name, Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
		core.Text{Content: entry.Description, Style: core.Style{Color: colors.text, FontSize: 13}},
		core.View{Style: core.Style{Direction: core.Column, Gap: 8, Padding: core.Edges{Top: 10}}, Children: []core.Node{
			pluginPreviewInfoRow(colors, "插件 ID", entry.ID, "plugin-market-detail-id"),
			pluginPreviewInfoRow(colors, "来源", source, "plugin-market-detail-source-row"),
			pluginPreviewInfoRow(colors, "仓库", entry.Repository, "plugin-market-detail-repository"),
			pluginPreviewInfoRow(colors, "分类", pluginMarketCategory(entry), "plugin-market-detail-category"),
			pluginPreviewInfoRow(colors, "支持平台", joinOrEmpty(entry.Platforms, "未声明"), "plugin-market-detail-platforms"),
			pluginPreviewInfoRow(colors, "声明能力", capabilities, "plugin-market-detail-capabilities"),
		}},
		pluginMarketStatusView(colors, "目录与 Release 信息仅用于发现；安装前仍会检查包清单和内容。请只安装可信来源的插件。", false),
	}}
}

func marketDetailUpdates(entry market.Entry, colors settingsTheme) core.Node {
	return core.View{TestID: "plugin-market-detail-updates", Style: core.Style{Direction: core.Column, Gap: 12, Padding: core.Edges{Top: 24}}, Children: []core.Node{
		core.Text{Content: "v" + entry.Version, Style: core.Style{Color: colors.text, FontSize: 18, FontWeight: core.FontWeightSemibold}},
		core.Text{Content: "发布于 " + marketFetchedLabel(entry.UpdatedAt), Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.Text{Content: "发布者尚未提供详细更新日志。", Style: core.Style{Color: colors.text, FontSize: 13}},
	}}
}

func pluginMarketDetailInstallButton(settings Options, colors settingsTheme, entry market.Entry, label string, enabled bool) core.Node {
	return base.Button{TestID: "plugin-market-detail-install", Label: label, Style: pluginSettingsPrimaryButtonStyle(colors), Disabled: func() bool { return !enabled },
		OnPress: func(core.PressEvent) {
			if enabled && settings.Market.Install != nil {
				settings.Market.Install(entry.Clone())
			}
		},
		Children: []core.Node{core.Text{Content: label}},
	}
}

func repositoryOwner(repository string) string {
	owner, _, _ := strings.Cut(repository, "/")
	return owner
}
func joinOrEmpty(values []string, empty string) string {
	if len(values) == 0 {
		return empty
	}
	return strings.Join(values, ", ")
}
