package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// launchAtLoginRow 绘制“开机自动启动”开关；状态由宿主的系统查询确认，页面不乐观翻转。
// 进入通用页时请求一次刷新；宿主未注入完整动作时保留可发现但禁用的入口。
func launchAtLoginRow(scope *core.Scope, options LaunchAtLoginOptions, colors settingsTheme) core.Node {
	available := options.Value != nil && options.Known != nil && options.Busy != nil &&
		options.Change != nil && options.Refresh != nil
	// 延迟到本次构建结束后查询；无头宿主的同步答复也不会在渲染中改写响应式状态。
	if available {
		scope.Post(func() {
			if !scope.Disposed() {
				options.Refresh()
			}
		})
	}
	checked := func() bool { return available && options.Value() }
	disabled := func() bool { return !available || options.Busy() }

	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 6},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
						Children: []core.Node{
							core.Text{Content: "开机自动启动", Style: core.Style{Color: colors.text, FontSize: 14}},
							core.Text{Content: "登录系统时自动启动 NSpark", Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
					base.Switch{
						TestID: "app-settings-launch-at-login", Label: "开机自动启动",
						Checked: checked, Disabled: disabled,
						OnChange: func(next bool) {
							if available {
								options.Change(next)
							}
						},
						Style: core.Style{
							FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2},
						},
						TrackStyleFunc: func() core.Style {
							current := colors.surfaceColors()
							if checked() {
								return core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd}
							}
							return core.Style{Background: current.control, BorderColor: current.border}
						},
						TrackStyle: core.Style{
							Width: core.Pt(36), Height: core.Pt(20), Direction: core.Row, AlignItems: core.AlignCenter, CornerRadius: 10,
							Background: colors.control, BorderWidth: 1, BorderColor: colors.border,
							Checked: &core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd},
						},
						ThumbStyle: core.Style{
							Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8,
							Background: colors.subtle,
							Checked:    &core.Style{Background: colors.card},
						},
					},
				},
			},
			core.Text{
				TestID:      "app-settings-launch-at-login-status",
				ContentFunc: func() string { return launchAtLoginStatus(options, available) },
				Style:       core.Style{Color: colors.subtle, FontSize: 12},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				if !available || options.Problem == nil {
					return nil
				}
				message := options.Problem()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-launch-at-login-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
		},
	}
}

// launchAtLoginStatus 只描述系统已确认的状态；未知状态与忙碌各自说明。
func launchAtLoginStatus(options LaunchAtLoginOptions, available bool) string {
	if !available {
		return "开机启动设置不可用"
	}
	if options.Busy() {
		return "正在更新开机启动…"
	}
	if !options.Known() {
		return "正在读取开机启动状态…"
	}
	if options.Value() {
		return "登录系统后将自动启动 NSpark"
	}
	return "登录系统时不会自动启动 NSpark"
}
