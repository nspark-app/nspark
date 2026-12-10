package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	// DefaultPluginUpdateCheck 表示默认在启动后自动检查插件更新。
	DefaultPluginUpdateCheck = true
	// pluginUpdateCheckStorageKey 保存自动检查开关；默认值通过删除键表示。
	pluginUpdateCheckStorageKey = "plugin.update-check"
	// pluginUpdateCheckSaveFailedMessage 是固定的保存失败提示，不包含存储细节。
	pluginUpdateCheckSaveFailedMessage = "设置保存失败，请稍后重试"
)

// ReadSavedPluginUpdateCheck 读取自动检查开关；缺失、读失败或数据异常回到默认开启。
// 最近一次写失败不会抹掉可读的旧值。
func ReadSavedPluginUpdateCheck(cx *core.Scope) bool {
	value, _ := cx.Storage().GetItem(pluginUpdateCheckStorageKey)
	switch value {
	case "0":
		return false
	case "1", "":
		return true
	default:
		return DefaultPluginUpdateCheck
	}
}

// SavePluginUpdateCheck 将开关提交给应用私有 KV，失败保留旧值。
// 默认开启通过删除键表示；NSGo 的文件后端异步落盘，接口接受不等于已验证同步持久化。
func SavePluginUpdateCheck(cx *core.Scope, enabled bool) error {
	storage := cx.Storage()
	if enabled == DefaultPluginUpdateCheck {
		storage.RemoveItem(pluginUpdateCheckStorageKey)

		return storage.Err()
	}
	if err := storage.SetItem(pluginUpdateCheckStorageKey, "0"); err != nil {
		return err
	}

	return storage.Err()
}

// pluginUpdateCheckRow 绘制“自动检查插件更新”开关；只提示更新，不自动安装。
// 宿主未注入动作时保留可发现但禁用的入口。
func pluginUpdateCheckRow(scope *core.Scope, options PluginUpdateOptions, colors settingsTheme) core.Node {
	available := options.Value != nil && options.Change != nil
	saveErr := core.NewSignal(scope, "")
	disabled := func() bool { return !available }

	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 6},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
						Children: []core.Node{
							core.Text{Content: "自动检查插件更新", Style: core.Style{Color: colors.text, FontSize: 14}},
							core.Text{Content: "启动后在后台检查插件目录，仅提示可更新，不自动安装",
								Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
					base.Switch{
						TestID: "app-settings-plugin-update-check", Label: "自动检查插件更新",
						Checked:  func() bool { return available && options.Value() },
						Disabled: disabled,
						OnChange: func(next bool) {
							if !available {
								return
							}
							// 先提交存储；失败时不改变宿主读取到的开关。
							if err := SavePluginUpdateCheck(scope, next); err != nil {
								saveErr.Set(pluginUpdateCheckSaveFailedMessage)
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
			core.Dynamic(func(*core.Scope) core.Node {
				if !available {
					return core.Text{
						TestID: "app-settings-plugin-update-check-status", Content: "插件更新检查设置不可用",
						Style: core.Style{Color: colors.subtle, FontSize: 12},
					}
				}
				message := saveErr.Get()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-plugin-update-check-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
		},
	}
}
