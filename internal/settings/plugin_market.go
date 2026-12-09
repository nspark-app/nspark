package settings

import (
	"fmt"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// pluginMarketView 绘制官方市场列表；只展示快照并提交用户明确选择的条目。
// 返回键先关闭市场页，再交给设置宿主。
func pluginMarketView(settings Options, state installflow.State, colors settingsTheme,
	open *core.Signal[bool],
) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		cx.OnBackPress(func() bool {
			open.Set(false)
			return true
		})

		return pluginMarketBody(settings, state, colors, settings.Market.State().Clone(), open)
	})
}

// pluginMarketBody 是市场页正文：刷新、缓存时间、错误和条目列表。
func pluginMarketBody(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, open *core.Signal[bool],
) core.Node {
	refreshDisabled := snapshot.Loading
	header := core.View{
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			Height: core.Pt(44), Padding: core.Symmetric(0, 10),
			Borders: core.Edges{Bottom: 1}, BorderColor: colors.border,
		},
		Children: []core.Node{
			base.Button{
				TestID: "plugin-market-back", Label: "返回插件列表",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				OnPress:   func(core.PressEvent) { open.Set(false) },
				Children:  []core.Node{core.Text{Content: "‹"}},
			},
			core.Text{Content: "插件市场", Style: core.Style{Color: colors.subtle, FontSize: 14}},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{
				TestID: "plugin-market-refresh", Label: "刷新插件市场",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				Disabled:  func() bool { return refreshDisabled },
				OnPress: func(core.PressEvent) {
					if settings.Market.Refresh != nil {
						settings.Market.Refresh()
					}
				},
				Children: []core.Node{core.Text{Content: "刷新"}},
			},
		},
	}

	parts := []core.Node{header}
	if snapshot.Loading {
		parts = append(parts, pluginMarketStatusView(colors, "正在获取插件目录…", false))
	}
	if snapshot.Error != "" {
		parts = append(parts, pluginMarketStatusView(colors, snapshot.Error, true))
	}
	if snapshot.FetchedAt != "" {
		status := "目录更新于 " + marketFetchedLabel(snapshot.FetchedAt)
		if snapshot.Cached {
			status += "（来自缓存，可能不是最新）"
		}
		parts = append(parts, pluginMarketStatusView(colors, status, false))
	}

	if len(snapshot.Entries) == 0 && !snapshot.Loading && snapshot.Error == "" {
		parts = append(parts, pluginMarketStatusView(colors, "目录中没有可用插件", false))
	}
	for _, entry := range snapshot.Entries {
		parts = append(parts, pluginMarketEntryRow(settings, state, colors, snapshot, entry))
	}

	return core.View{
		TestID: "plugin-market",
		Style: core.Style{
			Direction: core.Column,
			Width:     core.Pct(100),
			Gap:       12,
			Padding:   core.Edges{Bottom: 24},
		},
		Children: parts,
	}
}

// pluginMarketStatusView 是市场页的状态行；错误使用危险色。
func pluginMarketStatusView(colors settingsTheme, text string, danger bool) core.Node {
	color := colors.subtle
	role := core.RoleStatus
	if danger {
		color = colors.danger
	}
	return core.View{
		Role:  role,
		Style: core.Style{Direction: core.Row, Padding: core.Edges{Right: 32, Left: 32}},
		Children: []core.Node{
			core.Text{Content: text, Style: core.Style{Color: color, FontSize: 12}},
		},
	}
}

// pluginMarketEntryRow 绘制一个目录条目及安装/更新动作。
func pluginMarketEntryRow(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, entry market.Entry,
) core.Node {
	label, enabled := pluginMarketInstallLabel(settings, state, snapshot, entry)
	actions := []core.Node{
		core.Text{Content: entry.Name, Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
		core.Text{Content: "v" + entry.Version, Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.View{Style: core.Style{FlexGrow: 1}},
		pluginMarketSourceTag(colors, entry.ID),
		base.Button{
			TestID: "plugin-market-install-" + entry.ID, Label: label + " " + entry.Name,
			Style:     pluginSettingsSecondaryButtonStyle(colors),
			StyleFunc: colors.controlStyle,
			Disabled:  func() bool { return !enabled },
			OnPress: func(core.PressEvent) {
				if settings.Market.Install != nil {
					settings.Market.Install(entry.Clone())
				}
			},
			Children: []core.Node{core.Text{Content: label}},
		},
	}

	children := []core.Node{
		core.View{
			Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8},
			Children: actions,
		},
	}
	if entry.Description != "" {
		children = append(children, core.Text{
			Content: entry.Description,
			Style:   core.Style{Color: colors.subtle, FontSize: 12},
		})
	}
	children = append(children, core.Text{
		Content: "能力：" + pluginPreviewCapabilitiesLabel(entry.Permissions),
		Style:   core.Style{Color: colors.subtle, FontSize: 12},
	})

	return core.View{
		TestID: "plugin-market-entry-" + entry.ID,
		Style: core.Style{
			Direction:    core.Column,
			Gap:          6,
			Padding:      core.All(12),
			Margin:       core.Edges{Right: 32, Left: 32},
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		StyleFunc: colors.cardStyle,
		Children:  children,
	}
}

// pluginMarketUpdateCount 统计已安装且有更高市场版本的插件数量。
func pluginMarketUpdateCount(records []catalog.Record, entries []market.Entry) int {
	installed := make(map[string]string, len(records))
	for _, record := range records {
		installed[record.Manifest.ID] = record.Manifest.Version
	}
	count := 0
	for _, entry := range entries {
		current, ok := installed[entry.ID]
		if ok && semver.Compare("v"+entry.Version, "v"+current) > 0 {
			count++
		}
	}

	return count
}

// pluginMarketUpdatesView 在插件列表上方提示可更新数量，并提供市场入口。
func pluginMarketUpdatesView(settings Options, colors settingsTheme, count int,
	open *core.Signal[bool],
) core.Node {
	return core.View{
		TestID: "plugin-market-updates",
		Role:   core.RoleStatus,
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10,
			Padding:    core.Symmetric(8, 10),
			Margin:     core.Edges{Right: 32, Left: 32},
			Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{
			core.Text{
				Content: fmt.Sprintf("发现 %d 个插件可更新", count),
				Style:   core.Style{Color: colors.text, FontSize: 12},
			},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{
				TestID: "plugin-market-updates-open", Label: "查看插件市场",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				OnPress:   func(core.PressEvent) { openPluginMarket(settings, open) },
				Children:  []core.Node{core.Text{Content: "查看"}},
			},
		},
	}
}

// pluginMarketSourceTag 显示目录来源；当前快照只包含官方目录条目。
func pluginMarketSourceTag(colors settingsTheme, id string) core.Node {
	return core.View{
		TestID: "plugin-market-source-" + id,
		Style: core.Style{
			Padding:      core.Symmetric(1, 6),
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 4,
		},
		Children: []core.Node{
			core.Text{Content: "官方", Style: core.Style{Color: colors.subtle, FontSize: 11}},
		},
	}
}

// pluginMarketInstallLabel 返回按钮文案和可用状态；已安装同版或下载中不可重复提交。
func pluginMarketInstallLabel(settings Options, state installflow.State, snapshot MarketState,
	entry market.Entry,
) (string, bool) {
	if snapshot.Installing == entry.ID {
		return "下载中…", false
	}
	for _, record := range state.Records {
		if record.Manifest.ID != entry.ID {
			continue
		}
		if sameMarketVersion(record.Manifest.Version, entry.Version) {
			return "已安装", false
		}
		if semver.Compare("v"+entry.Version, "v"+record.Manifest.Version) > 0 {
			return "更新", pluginMarketInstallAllowed(settings, state, snapshot)
		}

		return "安装", pluginMarketInstallAllowed(settings, state, snapshot)
	}

	return "安装", pluginMarketInstallAllowed(settings, state, snapshot)
}

// pluginMarketInstallAllowed 只在安装器空闲且市场接线时允许提交。
func pluginMarketInstallAllowed(settings Options, state installflow.State, snapshot MarketState) bool {
	if settings.Market.Install == nil || snapshot.Installing != "" || state.Busy() || state.Preview != nil ||
		state.RecoveryRequired || state.Phase == installflow.Unavailable || state.Phase == installflow.CleanupFailed {
		return false
	}

	return true
}

// sameMarketVersion 比较语义化版本，构建元数据差异不视为新版本。
func sameMarketVersion(current, incoming string) bool {
	return semver.Compare("v"+current, "v"+incoming) == 0
}

// marketFetchedLabel 把缓存时间转成本地可读时间；无法解析时原样显示。
func marketFetchedLabel(value string) string {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.Local().Format("2006-01-02 15:04")
	}

	return value
}
