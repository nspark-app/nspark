package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	// DefaultTelemetry 表示默认允许收集必要的匿名统计。
	DefaultTelemetry = true
	// telemetryStorageKey 保存匿名统计开关；默认值通过删除键表示。
	telemetryStorageKey = "telemetry.enabled"
	// telemetrySaveFailedMessage 是固定的保存失败提示，不包含存储细节。
	telemetrySaveFailedMessage = "设置保存失败，请稍后重试"
)

// ReadSavedTelemetry 读取匿名统计开关；缺失、读取失败或异常值回到默认开启。
// 最近一次写入失败不会抹掉存储中仍可读取的旧值。
func ReadSavedTelemetry(cx *core.Scope) bool {
	value, _ := cx.Storage().GetItem(telemetryStorageKey)
	switch value {
	case "0":
		return false
	case "1", "":
		return DefaultTelemetry
	default:
		return DefaultTelemetry
	}
}

// SaveTelemetry 提交匿名统计开关，失败时由调用方保留当前值。
// 默认开启通过删除键表示；NSGo 文件后端的落盘错误由 Storage.Err 返回。
func SaveTelemetry(cx *core.Scope, enabled bool) error {
	storage := cx.Storage()
	if enabled == DefaultTelemetry {
		storage.RemoveItem(telemetryStorageKey)
		return storage.Err()
	}
	if err := storage.SetItem(telemetryStorageKey, "0"); err != nil {
		return err
	}
	return storage.Err()
}

// telemetryRow 绘制匿名统计开关；关闭后由宿主立即停止后续事件入队和上报。
// 宿主未注入完整动作时保留可发现但禁用的入口，不伪造可用状态。
func telemetryRow(scope *core.Scope, options TelemetryOptions, colors settingsTheme) core.Node {
	available := options.Value != nil && options.Change != nil
	saveErr := core.NewSignal(scope, "")

	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 6},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
						Children: []core.Node{
							core.Text{Content: "匿名统计", Style: core.Style{Color: colors.text, FontSize: 14}},
							core.Text{Content: "仅收集必要的安装、更新和使用统计，可随时关闭",
								Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
					base.Switch{
						TestID: "app-settings-telemetry", Label: "匿名统计",
						Checked:  func() bool { return available && options.Value() },
						Disabled: func() bool { return !available },
						OnChange: func(next bool) {
							if !available {
								return
							}
							if err := SaveTelemetry(scope, next); err != nil {
								saveErr.Set(telemetrySaveFailedMessage)
								return
							}
							scope.Batch(func() {
								options.Change(next)
								saveErr.Set("")
							})
						},
						Style: core.Style{
							FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2},
						},
						TrackStyleFunc: func() core.Style {
							current := colors.surfaceColors()
							if available && options.Value() {
								return core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd}
							}
							return core.Style{Background: current.control, BorderColor: current.border}
						},
						TrackStyle: core.Style{
							Width: core.Pt(36), Height: core.Pt(20), Direction: core.Row, AlignItems: core.AlignCenter,
							CornerRadius: 10, Background: colors.control, BorderWidth: 1, BorderColor: colors.border,
							Checked: &core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd},
						},
						ThumbStyle: core.Style{
							Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8, Background: colors.subtle,
							Checked: &core.Style{Background: colors.card},
						},
					},
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				if !available {
					return core.Text{
						TestID: "app-settings-telemetry-status", Content: "匿名统计设置不可用",
						Style: core.Style{Color: colors.subtle, FontSize: 12},
					}
				}
				message := saveErr.Get()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-telemetry-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
			telemetryResetIDRow(scope, options.ResetID, colors),
			telemetryPrivacy(scope, options.SenderConfigured, colors),
		},
	}
}

// 隐私说明可离线查看，不读取安装标识、端点或其他用户配置。
func telemetryPrivacy(scope *core.Scope, configured bool, colors settingsTheme) core.Node {
	open := core.NewSignal(scope, false)
	label := func() string {
		if open.Get() {
			return "收起统计隐私说明"
		}
		return "查看统计隐私说明"
	}
	status := "当前未配置统计服务，开启开关也不会上报。"
	if configured {
		status = "当前已配置统计服务。开启统计后，客户端通过 HTTPS 发送报告。"
	}
	return base.Collapsible{
		Open: open.Get, Style: core.Style{Direction: core.Column, Gap: 6},
		Children: []core.Node{base.Button{
			TestID: "app-settings-telemetry-privacy", LabelFunc: label, Expanded: open.Get,
			Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
			OnPress:  func(core.PressEvent) { open.Set(!open.Get()) },
			Children: []core.Node{core.Text{ContentFunc: label}},
		}},
		Content: core.Text{
			TestID: "app-settings-telemetry-policy",
			Content: status + "\n\n" +
				"匿名统计默认开启，用于了解插件的安装、更新和使用情况。每份报告包含事件类型、随机生成的匿名安装 ID、操作系统、系统大版本、处理器架构、插件 ID 和插件版本。\n\n" +
				"报告不包含搜索词、插件输入、剪贴板正文、文件内容、账号凭据或设备指纹。\n\n" +
				"统计服务按收到报告的 UTC 日期汇总，在内存中用匿名安装 ID 为当天的安装事件去重。统计表只保存汇总计数和统计维度，默认保留 90 天，不保存原始报告或安装 ID。\n\n" +
				"关闭统计会停止后续上报并清空待发送事件。重置匿名标识会更换本机保存的 ID。两项操作都无法撤回已接收的报告或删除历史汇总。",
			Style: core.Style{Color: colors.subtle, FontSize: 12},
		},
	}
}

// telemetryResetIDRow 只请求宿主更换匿名标识，不把标识或存储错误正文展示到界面。
func telemetryResetIDRow(scope *core.Scope, reset func() error, colors settingsTheme) core.Node {
	status := core.NewSignal(scope, "")
	failed := core.NewSignal(scope, false)
	return core.View{Style: core.Style{Direction: core.Column, Gap: 6}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16}, Children: []core.Node{
			core.Text{Content: "更换后续统计使用的匿名标识；不会开启统计或删除历史聚合数据",
				Style: core.Style{Color: colors.subtle, FontSize: 12, FlexGrow: 1}},
			base.Button{
				TestID: "app-settings-telemetry-reset", Label: "重置匿名统计标识",
				Disabled: func() bool { return reset == nil },
				Style:    pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
				OnPress: func(core.PressEvent) {
					if reset == nil {
						return
					}
					if err := reset(); err != nil {
						failed.Set(true)
						status.Set("匿名标识重置失败，请稍后重试")
						return
					}
					failed.Set(false)
					status.Set("匿名标识已重置；统计开关保持不变")
				},
				Children: []core.Node{core.Text{Content: "重置匿名标识"}},
			},
		}},
		core.Dynamic(func(*core.Scope) core.Node {
			if status.Get() == "" {
				return nil
			}
			text := core.Text{TestID: "app-settings-telemetry-reset-status", Content: status.Get(),
				Style: core.Style{Color: colors.subtle, FontSize: 12}}
			if failed.Get() {
				text.Role = core.RoleAlert
				text.Style.Color = colors.danger
			}
			return text
		}),
	}}
}
