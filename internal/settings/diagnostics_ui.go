package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// diagnosticsUI 由设置正文的稳定 Scope 拥有；主题重绘沿用快照和选择，离开
// 关于页或取消时清空预览。系统保存请求也绑定该 Scope，不依赖弹层存活。
type diagnosticsUI struct {
	scope          *core.Scope
	open           *core.Signal[bool]
	saving         *core.Signal[bool]
	status         *core.Signal[string]
	snapshot       *core.Signal[diagnosticSnapshot]
	includePlugins *core.Signal[bool]
	includeFailure *core.Signal[bool]
	includeStartup *core.Signal[bool]
	latestCrash    *core.Resource[string]
}

func newDiagnosticsUI(scope *core.Scope, section *core.Signal[string]) *diagnosticsUI {
	return &diagnosticsUI{
		scope: scope, open: core.NewSignal(scope, false), saving: core.NewSignal(scope, false),
		status: core.NewSignal(scope, ""), snapshot: core.NewSignal(scope, diagnosticSnapshot{}),
		includePlugins: core.NewSignal(scope, false), includeFailure: core.NewSignal(scope, false),
		includeStartup: core.NewSignal(scope, false), latestCrash: latestCrashResource(scope, section),
	}
}

func (dialog *diagnosticsUI) begin(settings Options) {
	if dialog.scope.Disposed() || dialog.saving.GetUntracked() || dialog.open.GetUntracked() {
		return
	}
	dialog.scope.Batch(func() {
		dialog.status.Set("")
		snapshot := captureDiagnostics(dialog.scope, settings)
		snapshot.startup = dialog.startupSummary(settings.About)
		dialog.snapshot.Set(snapshot)
		dialog.includePlugins.Set(false)
		dialog.includeFailure.Set(false)
		dialog.includeStartup.Set(false)
		dialog.open.Set(true)
	})
}

func (dialog *diagnosticsUI) close() {
	dialog.scope.Batch(func() {
		dialog.open.Set(false)
		dialog.snapshot.Set(diagnosticSnapshot{})
		dialog.includePlugins.Set(false)
		dialog.includeFailure.Set(false)
		dialog.includeStartup.Set(false)
	})
}

func (dialog *diagnosticsUI) preview() string {
	return dialog.snapshot.Get().text(dialog.includePlugins.Get(), dialog.includeFailure.Get(), dialog.includeStartup.Get())
}

func (dialog *diagnosticsUI) confirm() {
	if dialog.scope.Disposed() || !dialog.open.GetUntracked() || dialog.saving.GetUntracked() {
		return
	}
	text := dialog.preview()
	dialog.close()
	dialog.saving.Set(true)
	dialog.scope.SaveFile(core.SaveOptions{Name: "nspark-diagnostics.txt", MIME: "text/plain", Data: []byte(text)},
		func(saved bool, _ string, err error) {
			if dialog.scope.Disposed() {
				return
			}
			dialog.saving.Set(false)
			switch {
			case err != nil:
				dialog.status.Set("诊断信息保存失败")
			case saved:
				dialog.status.Set("诊断信息已保存")
			default:
				dialog.status.Set("")
			}
		})
}

func (dialog *diagnosticsUI) dialog(colors settingsTheme) core.Node {
	return base.Dialog{
		Open: dialog.open.Get,
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				dialog.close()
			}
		},
		TestID: "app-settings-diagnostics-dialog", BackdropTestID: "app-settings-diagnostics-backdrop",
		Label: "预览诊断信息", Role: core.RoleDialog,
		BackdropStyle: core.Style{Background: core.RGBA(0x000000, 0.32)},
		LayerStyle:    core.Style{Direction: core.Row},
		Before:        []core.Node{core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}}},
		PopupStyle: core.Style{
			Direction: core.Column, Width: core.Pct(100), MaxWidth: core.Pt(pluginSettingsDialogWidth),
			MaxHeight: core.Pct(95), Padding: core.All(20), Gap: 12, Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{Content: "预览诊断信息", Style: core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: "默认只导出版本、平台与更新状态。可选择额外信息，核对下方完整内容后保存。",
				Style: core.Style{Color: colors.subtle, FontSize: 12}},
			diagnosticFieldCheckbox("app-settings-diagnostics-plugins", "包含已安装插件信息", dialog.includePlugins, colors),
			diagnosticFieldCheckbox("app-settings-diagnostics-errors", "包含最近插件错误", dialog.includeFailure, colors),
			diagnosticFieldCheckbox("app-settings-diagnostics-startup", "包含启动信息与最近崩溃类别", dialog.includeStartup, colors),
			core.Scroll{
				TestID: "app-settings-diagnostics-scroll",
				Style: core.Style{Width: core.Pct(100), Height: core.Pt(180), MinHeight: core.Pt(0), FlexShrink: core.Shrink(1),
					Padding: core.All(10), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 4},
				Children: []core.Node{core.Text{
					TestID: "app-settings-diagnostics-preview", ContentFunc: dialog.preview,
					Style: core.Style{Color: colors.text, FontSize: 12},
				}},
			},
			core.View{Style: core.Style{Direction: core.Row, JustifyContent: core.JustifySpaceBetween, Gap: 12}, Children: []core.Node{
				base.Button{
					TestID: "app-settings-diagnostics-cancel", Label: "取消诊断导出", AutoFocus: true,
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) { dialog.close() }, Children: []core.Node{core.Text{Content: "取消"}},
				},
				base.Button{
					TestID: "app-settings-diagnostics-confirm", Label: "保存预览内容", Disabled: dialog.saving.Get,
					Style:   pluginSettingsPrimaryButtonStyle(colors),
					OnPress: func(core.PressEvent) { dialog.confirm() }, Children: []core.Node{core.Text{Content: "保存"}},
				},
			}},
		},
	}
}

// diagnosticFieldCheckbox 显式驱动标记内容；base.Checkbox 不会自动隐藏未选中的 Indicator。
func diagnosticFieldCheckbox(testID, label string, selected *core.Signal[bool], colors settingsTheme) core.Node {
	return base.Checkbox{
		TestID: testID, Label: label, Checked: selected.Get, OnChange: selected.Set,
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
		IndicatorStyle: core.Style{
			Width: core.Pt(16), Height: core.Pt(16), FlexShrink: core.NoShrink,
			AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
			Background: colors.control, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 3,
		},
		Indicator: core.Text{TestID: testID + "-mark", ContentFunc: func() string {
			if selected.Get() {
				return "✓"
			}
			return ""
		}, Style: core.Style{Color: colors.text, FontSize: 12}},
		Children: []core.Node{core.Text{Content: label, Style: core.Style{Color: colors.text, FontSize: 13}}},
	}
}
