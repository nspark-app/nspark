package app

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// 设置窗口的稳定标识、尺寸与用户可见文案。
const (
	settingsWindowKey                = "nspark-settings"
	settingsWindowTitle              = "NSpark 设置"
	settingsWindowWidth  core.Points = 520
	settingsWindowHeight core.Points = 320

	// appearanceStorageKey 是应用私有 KV 中保存主题选择的键。
	// 跟随系统不落盘，删除该键即代表恢复默认。
	appearanceStorageKey = "appearance"
	// appearanceSaveFailedMessage 是固定的保存失败提示，不包含存储细节。
	appearanceSaveFailedMessage = "设置保存失败，请稍后重试"
)

// 主题在 KV 中的持久化值；只有这些值会被识别，其余一律回到系统默认。
const (
	appearanceSystemValue = "system"
	appearanceLightValue  = "light"
	appearanceDarkValue   = "dark"
)

// appearanceOption 是主题下拉的一项：持久化值与显示名称。
type appearanceOption struct {
	value string
	title string
}

// appearanceOptions 是主题下拉的固定选项，顺序与界面展示一致。
var appearanceOptions = [...]appearanceOption{
	{value: appearanceSystemValue, title: "跟随系统"},
	{value: appearanceLightValue, title: "浅色"},
	{value: appearanceDarkValue, title: "深色"},
}

// appearanceValue 返回核心外观对应的持久化值。
func appearanceValue(appearance core.Appearance) string {
	switch appearance {
	case core.AppearanceLight:
		return appearanceLightValue
	case core.AppearanceDark:
		return appearanceDarkValue
	default:
		return appearanceSystemValue
	}
}

// parseAppearance 解析持久化值；未知或损坏的值返回系统默认和 false。
func parseAppearance(value string) (core.Appearance, bool) {
	switch value {
	case appearanceSystemValue:
		return core.AppearanceSystem, true
	case appearanceLightValue:
		return core.AppearanceLight, true
	case appearanceDarkValue:
		return core.AppearanceDark, true
	default:
		return core.AppearanceSystem, false
	}
}

// appearanceTitle 返回主题值对应的显示名称；异常值显示跟随系统。
func appearanceTitle(value string) string {
	for _, option := range appearanceOptions {
		if option.value == value {
			return option.title
		}
	}
	return appearanceOptions[0].title
}

// appearanceItems 把固定选项转换为 base.Select 需要的条目。
func appearanceItems() []base.SelectItem {
	items := make([]base.SelectItem, len(appearanceOptions))
	for index, option := range appearanceOptions {
		items[index] = base.SelectItem{Value: option.value, Title: option.title}
	}
	return items
}

// readSavedAppearance 读取已保存的主题。读取失败时 NSGo 不返回值；
// 最近一次写入失败则仍能读到原值，不能将它误当成未配置。
func readSavedAppearance(cx *core.Scope) core.Appearance {
	value, _ := cx.Storage().GetItem(appearanceStorageKey)
	appearance, _ := parseAppearance(value)
	return appearance
}

// applySavedAppearance 在启动时恢复上次的主题选择。
//
// 只调用应用作用域的 Scope.SetAppearance；不改动 Windows 全局主题。
// 缺失、读取失败或数据异常时明确回到跟随系统。
func applySavedAppearance(cx *core.Scope) {
	cx.SetAppearance(readSavedAppearance(cx))
}

// saveAppearance 把主题提交给应用私有 KV；若接口返回错误，保留原值。
// 跟随系统通过删除键表示，因而 RemoveItem 后立即检查 Err。
// NSGo 的文件后端异步落盘，落盘错误由框架日志记录，不会通过此接口回传。
func saveAppearance(cx *core.Scope, appearance core.Appearance) error {
	storage := cx.Storage()
	if appearance == core.AppearanceSystem {
		storage.RemoveItem(appearanceStorageKey)
		return storage.Err()
	}

	if err := storage.SetItem(appearanceStorageKey, appearanceValue(appearance)); err != nil {
		return err
	}
	return storage.Err()
}

// openAppSettings 打开 NSpark 通用设置窗口。
//
// Key 保证同一时间只有一个设置窗口：再次调用会显示并聚焦原窗口，
// 窗口生命周期交给 NSGo，这里不保存包级指针。
func openAppSettings(cx *core.Scope) *desktop.Window {
	return desktop.OpenWindow(cx, desktop.WindowOptions{
		Title:  settingsWindowTitle,
		Width:  settingsWindowWidth,
		Height: settingsWindowHeight,
		Key:    settingsWindowKey,
	}, appSettingsContent(cx))
}

// appSettingsContent 构建设置窗口内容。
//
// 信号只在窗口首次创建时建立，外观变化只触发 Dynamic 重绘，
// 不会反复创建或重置当前选择。
func appSettingsContent(cx *core.Scope) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		selected := core.NewSignal(view, appearanceValue(readSavedAppearance(cx)))
		saveErr := core.NewSignal(view, "")

		return core.Dynamic(func(inner *core.Scope) core.Node {
			return appSettingsView(inner, cx, selected, saveErr)
		})
	}
}

// settingsTheme 是设置窗口在当前外观下的配色。
type settingsTheme struct {
	background core.Color
	card       core.Color
	text       core.Color
	subtle     core.Color
	border     core.Color
	control    core.Color
	hover      core.Color
	selected   core.Color
	danger     core.Color
}

// settingsColorsFor 按系统或应用强制的外观选择设置窗口配色。
func settingsColorsFor(dark bool) settingsTheme {
	if dark {
		return settingsTheme{
			background: core.RGB(0x1F1B1A),
			card:       core.RGB(0x262120),
			text:       core.RGB(0xF3EDEC),
			subtle:     core.RGB(0xA79F9E),
			border:     core.RGB(0x4A403E),
			control:    core.RGB(0x2E2827),
			hover:      core.RGB(0x37302F),
			selected:   core.RGB(0x3E3534),
			danger:     core.RGB(0xF2B8B5),
		}
	}

	return settingsTheme{
		background: core.RGB(0xF3ECEB),
		card:       core.RGB(0xF9F1F0),
		text:       core.RGB(0x2D2A2A),
		subtle:     core.RGB(0x6D6665),
		border:     core.RGB(0xD8CAC7),
		control:    core.RGB(0xF9F1F0),
		hover:      core.RGB(0xF1E9E8),
		selected:   core.RGB(0xEAE3E2),
		danger:     core.RGB(0xB3261E),
	}
}

// appSettingsView 绘制一个“外观”分组和其中的主题设置行。
//
// 只呈现已有功能的控件，不铺设侧栏或占位按钮；读取 Env.Dark 让
// 主题切换后窗口自身随之重绘。
func appSettingsView(view, cx *core.Scope, selected, saveErr *core.Signal[string]) core.Node {
	colors := settingsColorsFor(view.Env().Dark())

	theme := base.Select{
		TestID: "app-settings-theme",
		Label:  "主题设置",
		Items:  appearanceItems,
		Value: func() *string {
			value := selected.Get()
			return &value
		},
		OnChange: func(next *string) {
			if next == nil {
				return
			}
			appearance, ok := parseAppearance(*next)
			if !ok {
				return
			}

			// 先提交给存储层，再应用主题；提交失败时保留原选择。
			if err := saveAppearance(cx, appearance); err != nil {
				saveErr.Set(appearanceSaveFailedMessage)
				return
			}
			view.Batch(func() {
				cx.SetAppearance(appearance)
				selected.Set(*next)
				saveErr.Set("")
			})
		},
		Trigger: core.View{
			Style: core.Style{
				Direction:      core.Row,
				AlignItems:     core.AlignCenter,
				JustifyContent: core.JustifySpaceBetween,
				FlexGrow:       1,
			},
			Children: []core.Node{
				core.Text{
					Content: appearanceTitle(selected.Get()),
					Style:   core.Style{Color: colors.text, FontSize: 13},
				},
				core.Text{
					Content: "▾",
					Style:   core.Style{Color: colors.subtle, FontSize: 11},
				},
			},
		},
		Style: core.Style{
			Width:        core.Pt(150),
			Height:       core.Pt(32),
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Padding:      core.Symmetric(0, 10),
			Background:   colors.control,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		Offset: 4,
		PopupStyle: core.Style{
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
			Padding:      core.All(4),
		},
		ListStyle: core.Style{MaxHeight: core.Pt(240)},
		ItemStyle: core.Style{
			Height:       core.Pt(30),
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Padding:      core.Symmetric(0, 10),
			CornerRadius: 4,
			Color:        colors.text,
			FontSize:     13,
			Hover:        &core.Style{Background: colors.hover},
			Focus:        &core.Style{Background: colors.hover},
			Selected:     &core.Style{Background: colors.selected},
		},
	}

	return core.View{
		TestID: "app-settings",
		Style: core.Style{
			Direction:  core.Column,
			Width:      core.Pct(100),
			Height:     core.Pct(100),
			Padding:    core.All(24),
			Gap:        18,
			Background: colors.background,
		},
		Children: []core.Node{
			core.Text{
				Content: "设置",
				Style:   core.Style{Color: colors.text, FontSize: 22, FontWeight: core.FontWeightSemibold},
			},
			core.View{
				TestID: "app-settings-appearance",
				Role:   core.RoleGroup,
				Style: core.Style{
					Direction:    core.Column,
					Gap:          12,
					Padding:      core.All(16),
					Background:   colors.card,
					BorderWidth:  1,
					BorderColor:  colors.border,
					CornerRadius: 8,
				},
				Children: []core.Node{
					core.Text{
						Content: "外观",
						Style:   core.Style{Color: colors.subtle, FontSize: 13, FontWeight: core.FontWeightSemibold},
					},
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
						Children: []core.Node{
							core.View{
								Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
								Children: []core.Node{
									core.Text{
										Content: "主题设置",
										Style:   core.Style{Color: colors.text, FontSize: 14},
									},
									core.Text{
										Content: "选择应用的主题外观",
										Style:   core.Style{Color: colors.subtle, FontSize: 12},
									},
								},
							},
							theme,
						},
					},
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				message := saveErr.Get()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID:  "app-settings-save-error",
					Role:    core.RoleAlert,
					Content: message,
					Style:   core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
		},
	}
}
