// Package settings 提供宿主设置视图与偏好持久化，不拥有插件安装事务或全局快捷键。
package settings

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// 设置正文的设计尺寸与用户可见文案；窗口与共享顶部栏由应用组合层拥有。
const (
	// Title 是设置入口的用户可见名称。
	Title = "NSpark 设置"
	// Width 是参考 ZTools 的正文宽度，嵌入时可随主面板工作区约束缩小。
	Width core.Points = 800
	// Height 对应 ZTools 600 高主窗口扣除当前 44 高顶部栏后的正文高度。
	Height core.Points = 556

	// SidebarWidth 是左侧分组菜单宽度，右侧内容占据剩余空间。
	SidebarWidth core.Points = 200

	// appearanceStorageKey 是应用私有 KV 中保存主题选择的键。
	// 跟随系统不落盘，删除该键即代表恢复默认。
	appearanceStorageKey = "appearance"
	// appearanceSaveFailedMessage 是固定的保存失败提示，不包含存储细节。
	appearanceSaveFailedMessage = "设置保存失败，请稍后重试"
)

// 设置分组标识。插件分组的应用作用域 Section 由组合根注入，
// 文件交付会先把 Section 切到 plugins 再打开窗口。
const (
	// SectionGeneral 标识通用设置分组，当前提供全局呼出快捷键设置。
	SectionGeneral = "general"
	// SectionAppearance 标识外观设置分组。
	SectionAppearance = "appearance"
	// SectionPlugins 标识本地插件安装管理分组。
	SectionPlugins = "plugins"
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

// ApplySavedAppearance 在启动时恢复上次的主题选择。
//
// 只调用应用作用域的 Scope.SetAppearance；不改动 Windows 全局主题。
// 缺失、读取失败或数据异常时明确回到跟随系统。
func ApplySavedAppearance(cx *core.Scope) {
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

// Content 构建可嵌入主面板的设置正文，不创建或聚焦任何窗口。
// 主题、分组、保存错误和风险弹层信号属于内容的稳定 Scope；宿主通过
// Holder 保留内容时，返回搜索或隐藏面板不会取消预览或重置设置。
func Content(cx *core.Scope, options ...Options) func(*core.Scope) core.Node {
	settings := Options{}
	if len(options) > 0 {
		settings = options[0]
	}

	return func(view *core.Scope) core.Node {
		// Section 属于应用作用域时直接复用；未给出时建立窗口内稳定信号。
		section := settings.Section
		if section == nil {
			section = core.NewSignal(view, SectionAppearance)
		}
		selected := core.NewSignal(view, appearanceValue(readSavedAppearance(cx)))
		// 主题是应用级数据；另一实例保存后同步选择值，不重建正文或触发取消。
		view.Effect(func() {
			selected.Set(appearanceValue(readSavedAppearance(cx)))
		})
		saveErr := core.NewSignal(view, "")
		riskOpen := core.NewSignal(view, false)
		// 详情选择可显式跨 Tree 重挂；菜单与风险确认仍属于当前可见正文。
		page := settings.Page
		if page == nil {
			page = NewPageState(view)
		}
		detail := &pluginDetailState{
			selectedID:    page.selectedID,
			settingsOpen:  core.NewSignal(view, false),
			uninstallOpen: core.NewSignal(view, false),
		}
		if settings.Back != nil {
			// 顶栏每次重挂都会重新登记返回，必须主动转交内层导航而非依赖登记先后。
			settings.Back.Set(func() bool {
				if section.Get() != SectionPlugins || settings.Plugins.State == nil {
					return false
				}
				state := settings.Plugins.State()
				if _, ok := detail.record(state); !ok || !pluginDetailVisible(state) {
					return false
				}
				detail.close()
				return true
			})
			view.Cleanup(settings.Back.Clear)
		}

		// 跨窗重挂由宿主转移取消责任；普通独立使用仍在正文真正销毁时取消。
		if settings.OnDispose != nil {
			view.Cleanup(settings.OnDispose)
		} else if settings.Plugins.Cancel != nil {
			view.Cleanup(settings.Plugins.Cancel)
		}
		if settings.Plugins.State != nil {
			view.Effect(func() {
				// 离开预览阶段时撤销风险弹层；主题切换不改变阶段，弹层保留。
				if settings.Plugins.State().Phase != installflow.Previewing && riskOpen.GetUntracked() {
					riskOpen.Set(false)
				}
			})
		}

		return core.Dynamic(func(inner *core.Scope) core.Node {
			return settingsView(inner, cx, view, settings, section, selected, saveErr, riskOpen, detail)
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

// settingsView 绘制左侧分组菜单与右侧滚动内容。
//
// content 只在 Dynamic 内跟随主题、分组和插件快照重建；窗口作用域的
// 稳定 Scope 另行传入，供文件选择器等长生命周期操作使用。
func settingsView(view, cx, window *core.Scope, settings Options,
	section, selected, saveErr *core.Signal[string], riskOpen *core.Signal[bool], detail *pluginDetailState,
) core.Node {
	colors := settingsColorsFor(view.Env().Dark())
	size := core.Size{Width: Width, Height: Height}
	if settings.Size != nil {
		size = settings.Size()
	}

	var content core.Node
	switch section.Get() {
	case SectionGeneral:
		// 独立页面 Scope 保留按键节点；局部反馈不重跑外层 Dynamic，离页则取消录入。
		content = core.Func(func(scope *core.Scope) core.Node {
			return generalSettingsPage(scope, settings, colors)
		})
	case SectionPlugins:
		content = pluginSettingsPage(window, settings, colors, riskOpen, detail)
	default:
		content = appearanceSettingsPage(view, cx, colors, selected, saveErr, settings)
	}

	return core.View{
		TestID: "app-settings",
		Style: core.Style{
			Direction:  core.Row,
			Width:      core.Pt(size.Width),
			Height:     core.Pt(size.Height),
			Background: colors.background,
		},
		Children: []core.Node{
			settingsSidebar(colors, section, settings),
			core.Scroll{
				TestID: "app-settings-content",
				Style:  core.Style{FlexGrow: 1, Height: core.Pct(100)},
				Children: []core.Node{
					content,
				},
			},
		},
	}
}

// settingsSidebar 只呈现已实现的设置分组；返回入口在宿主共用的顶部栏。
func settingsSidebar(colors settingsTheme, section *core.Signal[string], settings Options) core.Node {
	return core.View{
		TestID: "app-settings-sidebar",
		Style: core.Style{
			Width:       core.Pt(SidebarWidth),
			Height:      core.Pct(100),
			Direction:   core.Column,
			Gap:         8,
			Padding:     core.Symmetric(20, 16),
			Background:  colors.card,
			Borders:     core.Edges{Right: 1},
			BorderColor: colors.border,
		},
		Children: []core.Node{
			core.Text{
				Content: "设置",
				Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
			},
			settingsNavButton(colors, section, settings, SectionGeneral, "通用", "app-settings-nav-general"),
			settingsNavButton(colors, section, settings, SectionAppearance, "外观", "app-settings-nav-appearance"),
			settingsNavButton(colors, section, settings, SectionPlugins, "插件", "app-settings-nav-plugins"),
			core.View{Style: core.Style{FlexGrow: 1}},
		},
	}
}

// settingsNavButton 绘制一个分组按钮，并保留选中、悬停、焦点层级。
func settingsNavButton(colors settingsTheme, section *core.Signal[string], settings Options,
	value, title, testID string,
) base.Button {
	style := core.Style{
		Height:       core.Pt(38),
		Direction:    core.Row,
		AlignItems:   core.AlignCenter,
		Padding:      core.Symmetric(0, 12),
		CornerRadius: 6,
		Background:   colors.card,
		Color:        colors.text,
		FontSize:     14,
		Hover:        &core.Style{Background: colors.hover},
		Pressed:      &core.Style{Background: colors.selected},
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
	}
	if section.Get() == value {
		style.Background = colors.selected
		style.FontWeight = core.FontWeightSemibold
	}

	return base.Button{
		TestID: testID,
		Role:   core.RoleButton,
		Style:  style,
		OnPress: func(core.PressEvent) {
			section.Set(value)
			if value == SectionPlugins {
				RefreshPluginsOnSection(settings.Plugins)
			}
		},
		Children: []core.Node{
			core.Text{Content: title},
		},
	}
}

// RefreshPluginsOnSection 在导航到插件分组后刷新列表；托盘与侧栏共用同一规则，
// 忙碌或已有预览时不重置正在进行的安装快照。
func RefreshPluginsOnSection(plugins InstallViewOptions) {
	if plugins.State == nil || plugins.Refresh == nil {
		return
	}
	state := plugins.State()
	if state.Busy() || state.Preview != nil {
		return
	}
	plugins.Refresh()
}

// appearanceSettingsPage 绘制“外观”分组和主题设置行。
func appearanceSettingsPage(view, cx *core.Scope, colors settingsTheme,
	selected, saveErr *core.Signal[string], settings Options,
) core.Node {
	theme := appearanceSelect(view, cx, colors, selected, saveErr, settings.Plugins.Touch)

	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 20, Padding: core.All(32)},
		Children: []core.Node{
			core.Text{
				Content: "外观",
				Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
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

// appearanceSelect 构造主题下拉；保存失败保留原选择，成功后才应用主题。
func appearanceSelect(view, cx *core.Scope, colors settingsTheme,
	selected, saveErr *core.Signal[string], touch func(),
) base.Select {
	return base.Select{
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
			// 主题切换不结束预览会话，只续期已有操作。
			if touch != nil {
				touch()
			}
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
}
