package settings

import (
	"runtime"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/updater"
)

// nsgoVersionLabel 与关于页运行时说明保持一致；诊断导出复用同一字面值，
// 避免两处显示不同版本。
const nsgoVersionLabel = "0.5.0"

// aboutSettingsPage 参考关于截图的品牌、版本、信息卡片与更新操作层级。
// NSpark 更新使用 NSGo updater；插件检查留在通用设置与插件市场，不能互相代替。
func aboutSettingsPage(scope *core.Scope, settings Options, colors settingsTheme, diagnostics *diagnosticsUI) core.Node {
	version := "开发版本"
	if settings.About.Version != nil {
		version = "v" + settings.About.Version()
	}
	icon := settings.About.Icon
	if icon == nil {
		icon = lucide.Zap()
	}
	accent := settingsAccent(colors)
	// 依据实际按钮底色选择对比度更高的文字，图标继承相同前景色。
	onAccent := core.RGB(0xFFFFFF)
	if !accent.Dark() {
		onAccent = core.RGB(0x000000)
	}
	return core.View{TestID: "app-settings-about", Style: core.Style{
		Direction: core.Column, Gap: 18, Width: core.Pct(100), Padding: core.Edges{Top: 16, Right: 32, Bottom: 16, Left: 32}, AlignItems: core.AlignCenter,
	}, Children: []core.Node{
		aboutAutomaticChecks(scope, colors),
		core.View{Style: core.Style{Direction: core.Column, AlignItems: core.AlignCenter, Gap: 10,
			Padding: core.Edges{Top: 8, Bottom: 14}}, Children: []core.Node{
			core.SVGView{SVG: icon, Style: core.Style{Width: core.Pt(88), Height: core.Pt(88)}},
			core.Text{TestID: "app-settings-about-name", Content: "NSpark",
				Style: core.Style{Color: colors.text, FontSize: 26, FontWeight: core.FontWeightSemibold}},
			core.Text{TestID: "app-settings-about-version", Content: version,
				Style: core.Style{Color: colors.subtle, FontSize: 13}},
		}},
		core.View{Style: core.Style{Display: core.DisplayGrid,
			GridTemplateColumns: "repeat(2, minmax(0, 1fr))", Gap: 12, Width: core.Pct(100)}, Children: []core.Node{
			aboutInfoCard(colors, "桌面技术", "Go + NSGo", lucide.CodeXml()),
			aboutInfoCard(colors, "插件界面", "原生 TSX", lucide.Puzzle()),
		}},
		core.Text{Content: runtime.Version() + "   NSGo " + nsgoVersionLabel, Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.Text{TestID: "app-settings-about-startup", ContentFunc: func() string { return diagnostics.startupSummary(settings.About) },
			Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.Text{TestID: "app-settings-about-update-status", ContentFunc: func() string { return aboutUpdateStatus(scope) },
			Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.Show{When: func() bool {
			return settings.About.LastPluginError != nil && settings.About.LastPluginError() != ""
		}, Then: func(*core.Scope) core.Node {
			return core.Text{TestID: "app-settings-about-last-plugin-error",
				ContentFunc: func() string { return "最近插件错误：" + settings.About.LastPluginError() },
				Style:       core.Style{Color: colors.subtle, FontSize: 12}}
		}},
		base.Button{TestID: "app-settings-about-check-updates", Label: "检查 NSpark 更新",
			Style: core.Style{Height: core.Pt(38), Direction: core.Row, AlignItems: core.AlignCenter,
				JustifyContent: core.JustifyCenter, Gap: 8, Padding: core.Symmetric(0, 24), CornerRadius: 8,
				Background: accent, Color: onAccent,
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
			Disabled: func() bool {
				return settings.About.CheckUpdates == nil || updater.CapabilityOf(scope).Managed == updater.ManagedUnavailable
			},
			OnPress: func(core.PressEvent) {
				if settings.About.CheckUpdates != nil && updater.CapabilityOf(scope).Managed != updater.ManagedUnavailable {
					settings.About.CheckUpdates()
				}
			},
			Children: []core.Node{core.Icon{SVG: lucide.RefreshCw(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}},
				core.Text{Content: "检查更新"}},
		},
		base.Button{TestID: "app-settings-about-diagnostics", Label: "导出诊断信息",
			Disabled: diagnostics.saving.Get,
			Style: core.Style{Height: core.Pt(38), Direction: core.Row, AlignItems: core.AlignCenter,
				JustifyContent: core.JustifyCenter, Gap: 8, Padding: core.Symmetric(0, 20), CornerRadius: 8,
				Color: colors.text, BorderWidth: 1, BorderColor: colors.border,
				Hover:        &core.Style{Background: colors.hover},
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
			StyleFunc: func() core.Style {
				current := colors.surfaceColors()
				return core.Style{Background: current.control, BorderColor: current.border}
			},
			OnPress: func(core.PressEvent) {
				diagnostics.begin(settings)
			},
			Children: []core.Node{
				core.Icon{SVG: lucide.Download(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}},
				core.Text{Content: "导出诊断"},
			}},
		core.Dynamic(func(*core.Scope) core.Node {
			message := diagnostics.status.Get()
			if message == "" {
				return nil
			}
			return core.Text{TestID: "app-settings-about-diagnostics-status", Content: message,
				Style: core.Style{Color: colors.subtle, FontSize: 12}}
		}),
		diagnostics.dialog(colors),
		core.Text{Content: "© 2026 NSpark", Style: core.Style{Color: colors.subtle, FontSize: 11}},
	}}
}

func aboutInfoCard(colors settingsTheme, title, value string, icon *core.SVG) core.Node {
	return core.View{Style: core.Style{Direction: core.Column, AlignItems: core.AlignCenter, Gap: 9,
		Padding: core.Symmetric(16, 12), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 10},
		StyleFunc: colors.cardStyle, Children: []core.Node{
			core.View{Style: core.Style{Width: core.Pt(36), Height: core.Pt(36), AlignItems: core.AlignCenter,
				JustifyContent: core.JustifyCenter, Background: settingsAccent(colors).Faded(0.08), CornerRadius: 8},
				Children: []core.Node{core.Icon{SVG: icon, Style: core.Style{Width: core.Pt(21), Height: core.Pt(21), Color: settingsAccent(colors)}}}},
			core.Text{Content: title, Style: core.Style{Color: colors.subtle, FontSize: 12}},
			core.Text{Content: value, Style: core.Style{Color: colors.text, FontSize: 14}},
		}}
}

func aboutAutomaticChecks(scope *core.Scope, colors settingsTheme) core.Node {
	available := func() bool {
		managed := updater.CapabilityOf(scope).Managed
		return managed == updater.ManagedSelf || managed == updater.ManagedPage
	}
	return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter,
		JustifyContent: core.JustifyEnd, Gap: 10, Width: core.Pct(100)}, Children: []core.Node{
		core.Text{Content: "自动检查 NSpark 更新", Style: core.Style{Color: colors.subtle, FontSize: 12}},
		base.Switch{TestID: "app-settings-about-automatic", Label: "自动检查 NSpark 更新",
			Checked: func() bool { return updater.Status(scope).AutomaticChecks }, Disabled: func() bool { return !available() },
			OnChange: func(on bool) {
				if available() {
					updater.SetAutomaticChecks(scope, on)
				}
			},
			Style: core.Style{FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
			TrackStyle: core.Style{Width: core.Pt(36), Height: core.Pt(20), CornerRadius: 10,
				Background: colors.border, BorderWidth: 1, BorderColor: colors.border, Checked: &core.Style{Background: settingsAccent(colors), BorderColor: settingsAccent(colors), JustifyContent: core.JustifyEnd}},
			ThumbStyle: core.Style{Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8, Background: core.RGB(0xFFFFFF)},
		},
	}}
}

func aboutUpdateStatus(scope *core.Scope) string {
	state := updater.Status(scope)
	switch state.Capability.Managed {
	case updater.ManagedUnavailable:
		return "当前构建未配置 NSpark 更新源"
	case updater.ManagedDevelopment:
		return "开发版本由本地构建更新"
	case updater.ManagedChannel, updater.ManagedStore:
		return "此版本由安装渠道提供更新"
	}
	if state.Available != "" {
		return "可更新至 v" + state.Available
	}
	if state.LastCheck.IsZero() {
		return "尚未检查 NSpark 更新"
	}
	return "最近检查：" + state.LastCheck.Local().Format("2006-01-02 15:04")
}
