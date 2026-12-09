package settings

import (
	"fmt"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// aboutSettingsPage 绘制关于页：版本、自动检查开关与手动检查更新。
// 只展示宿主提供的版本和近期目录状态，不读取安装路径或网络凭据。
func aboutSettingsPage(scope *core.Scope, settings Options, colors settingsTheme) core.Node {
	version := "0.1.0"
	if settings.About.Version != nil {
		version = settings.About.Version()
	}

	return core.View{
		TestID: "app-settings-about",
		Style:  core.Style{Direction: core.Column, Gap: 20, Padding: core.All(32)},
		Children: []core.Node{
			core.Text{
				Content: "关于",
				Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
			},
			core.View{
				Role:      core.RoleGroup,
				StyleFunc: colors.cardStyle,
				Style: core.Style{
					Direction: core.Column, Gap: 12, Padding: core.All(16),
					Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
				},
				Children: []core.Node{pluginUpdateCheckRow(scope, settings.PluginUpdates, colors)},
			},
			core.View{
				Style: core.Style{Direction: core.Column, AlignItems: core.AlignCenter, Gap: 6, Padding: core.Symmetric(16, 0)},
				Children: []core.Node{
					core.Text{
						TestID: "app-settings-about-name", Content: "NSpark",
						Style: core.Style{Color: colors.text, FontSize: 24, FontWeight: core.FontWeightSemibold},
					},
					core.Text{
						TestID: "app-settings-about-version", Content: "v" + version,
						Style: core.Style{Color: colors.subtle, FontSize: 13},
					},
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				loading := false
				if settings.Market.State != nil {
					loading = settings.Market.State().Loading
				}
				return core.View{
					Style: core.Style{Direction: core.Column, AlignItems: core.AlignCenter, Gap: 8},
					Children: []core.Node{
						core.Text{
							TestID: "app-settings-about-update-status", Content: pluginAboutUpdateStatus(settings),
							Style: core.Style{Color: colors.subtle, FontSize: 12},
						},
						base.Button{
							TestID: "app-settings-about-check-updates", Label: "检查更新",
							Style:     pluginSettingsPrimaryButtonStyle(colors),
							StyleFunc: colors.controlStyle,
							Disabled:  func() bool { return loading },
							OnPress: func(core.PressEvent) {
								if settings.Market.Refresh != nil {
									settings.Market.Refresh()
								}
							},
							Children: []core.Node{core.Text{Content: "检查更新"}},
						},
					},
				}
			}),
			core.Text{
				Content: "© 2026 NSpark",
				Style:   core.Style{Color: colors.subtle, FontSize: 11},
			},
		},
	}
}

// pluginAboutUpdateStatus 描述最近一次目录检查与可更新数量。
func pluginAboutUpdateStatus(settings Options) string {
	if settings.Plugins.State == nil || settings.Market.State == nil {
		return "插件市场未接线"
	}
	marketState := settings.Market.State()
	if marketState.Loading {
		return "正在检查更新…"
	}
	if marketState.Error != "" {
		return marketState.Error
	}
	if marketState.FetchedAt == "" {
		return "尚未检查更新"
	}
	state := settings.Plugins.State()
	if updates := pluginMarketUpdateCount(state.Records, marketState.Entries); updates > 0 {
		return fmt.Sprintf("发现 %d 个插件可更新", updates)
	}

	return "所有插件都是最新的"
}
