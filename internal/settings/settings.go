// Package settings 提供宿主设置视图与偏好持久化，不拥有插件安装事务或全局快捷键。
package settings

import (
	"errors"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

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
	// SectionSync 标识同步目标设置分组。
	SectionSync = "sync"
	// SectionCustomData 标识自定义指令、别名和秘密管理分组。
	SectionCustomData = "custom-data"
	// SectionAppearance 标识外观设置分组。
	SectionAppearance = "appearance"
	// SectionPlugins 标识已安装插件分组。
	SectionPlugins = "plugins"
	// SectionMarket 标识与已安装插件平级的插件市场。
	SectionMarket = "market"
	// SectionAbout 标识关于与更新检查分组。
	SectionAbout = "about"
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
	value, _ := preferenceValue(cx, appearanceStorageKey)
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

// saveAppearance 先保存偏好再发布主题；默认值通过删除键表示。
// 正式宿主使用受检快照存储，未绑定的独立视图沿用 NSGo KV 的原有语义。
func saveAppearance(cx *core.Scope, appearance core.Appearance) error {
	return savePreferenceValue(cx, appearanceStorageKey, appearanceValue(appearance), appearance == core.AppearanceSystem)
}

// windowMaterialStorageKey 保存应用的窗口材质；默认无材质通过删除键表示。
const windowMaterialStorageKey = "appearance.material"

// errInvalidWindowMaterial 拒绝下拉之外的材质，不把视图级效果当作窗口材质。
var errInvalidWindowMaterial = errors.New("settings: invalid window material")

// windowMaterialOption 仅对应 NSGo 原有的 Windows 窗口材质，不自行实现效果。
type windowMaterialOption struct {
	material desktop.WindowMaterial
	value    string
	title    string
}

// windowMaterialOptions 的顺序与外观下拉一致；Tabbed 即 Windows 的 Mica Alt。
var windowMaterialOptions = [...]windowMaterialOption{
	{material: desktop.WindowMaterialNone, value: "none", title: "默认"},
	{material: desktop.WindowMaterialMica, value: "mica", title: "云母"},
	{material: desktop.WindowMaterialAcrylic, value: "acrylic", title: "亚克力"},
	{material: desktop.WindowMaterialTabbed, value: "tabbed", title: "云母（Mica Alt）"},
}

// windowMaterialValue 返回固定材质的持久化值；非下拉选项返回 false。
func windowMaterialValue(material desktop.WindowMaterial) (string, bool) {
	for _, option := range windowMaterialOptions {
		if option.material == material {
			return option.value, true
		}
	}
	return "", false
}

// parseWindowMaterial 只识别固定值，未知或损坏数据安全回到无材质。
func parseWindowMaterial(value string) (desktop.WindowMaterial, bool) {
	for _, option := range windowMaterialOptions {
		if option.value == value {
			return option.material, true
		}
	}
	return desktop.WindowMaterialNone, false
}

// windowMaterialTitle 返回用户可见名称；异常值显示默认。
func windowMaterialTitle(value string) string {
	for _, option := range windowMaterialOptions {
		if option.value == value {
			return option.title
		}
	}
	return windowMaterialOptions[0].title
}

// windowMaterialItems 把固定窗口材质转换为 base.Select 条目。
func windowMaterialItems() []base.SelectItem {
	items := make([]base.SelectItem, len(windowMaterialOptions))
	for index, option := range windowMaterialOptions {
		items[index] = base.SelectItem{Value: option.value, Title: option.title}
	}
	return items
}

// ReadSavedWindowMaterial 读取应用偏好，缺失、读取失败或异常值返回无材质。
// 读取会跟踪同应用的偏好变更；上次写入失败不影响仍可显示的旧值。
// 本函数不改变窗口，实际绑定与 Windows 的底材初始化由应用组合层负责。
func ReadSavedWindowMaterial(cx *core.Scope) desktop.WindowMaterial {
	value, _ := preferenceValue(cx, windowMaterialStorageKey)
	material, _ := parseWindowMaterial(value)
	return material
}

// SaveWindowMaterial 提交固定材质选项，确认保存后才发布；默认删除本键。
// 正式宿主使用受检快照存储，保存不证明窗口实际显示了该材质。
func SaveWindowMaterial(cx *core.Scope, material desktop.WindowMaterial) error {
	value, ok := windowMaterialValue(material)
	if !ok {
		return errInvalidWindowMaterial
	}
	return savePreferenceValue(cx, windowMaterialStorageKey, value, material == desktop.WindowMaterialNone)
}

// Content 构建可嵌入主面板的设置正文，不创建或聚焦任何窗口。
// 主题、材质、分组、保存错误和风险弹层信号属于内容的稳定 Scope；宿主通过
// Holder 保留内容时，返回搜索或隐藏面板不会取消预览或重置设置。
func Content(cx *core.Scope, options ...Options) func(*core.Scope) core.Node {
	settings := Options{}
	if len(options) > 0 {
		settings = options[0]
	}

	return func(view *core.Scope) core.Node {
		// 同一构建函数可能挂载到不同正文；各自持有任务所有者，不共享临时 UI 控制器。
		settings := settings
		// Section 属于应用作用域时直接复用；未给出时建立窗口内稳定信号。
		section := settings.Section
		if section == nil {
			section = core.NewSignal(view, SectionAppearance)
		}
		// 所有一级导航共用这一分组信号，包括更新提示和市场入口。
		settings.Section = section
		settings.backup = newBackupUI(view)
		settings.backup.apply = settings.ApplyPreferences
		diagnostics := newDiagnosticsUI(view, section)
		view.Effect(func() {
			if section.Get() != SectionGeneral {
				settings.backup.cancel()
			}
			if section.Get() != SectionAbout {
				diagnostics.close()
			}
		})
		selected := core.NewSignal(view, appearanceValue(readSavedAppearance(cx)))
		// 主题是应用级数据；另一实例保存后同步选择值，不重建正文或触发取消。
		view.Effect(func() {
			selected.Set(appearanceValue(readSavedAppearance(cx)))
		})
		materialValue, _ := windowMaterialValue(ReadSavedWindowMaterial(cx))
		materialSelected := core.NewSignal(view, materialValue)
		// 材质选择与主题一样属于应用级 KV；只更新下拉，不重挂正文或预览。
		view.Effect(func() {
			value, _ := windowMaterialValue(ReadSavedWindowMaterial(cx))
			materialSelected.Set(value)
		})
		saveErr := core.NewSignal(view, "")
		riskOpen := core.NewSignal(view, false)
		// 详情选择与市场页可显式跨 Tree 重挂；菜单与风险确认仍属于当前可见正文。
		page := settings.Page
		if page == nil {
			page = NewPageState(view)
		}
		detail := &pluginDetailState{
			selectedID:     page.selectedID,
			settingsOpen:   core.NewSignal(view, false),
			uninstallOpen:  core.NewSignal(view, false),
			deleteData:     core.NewSignal(view, false),
			clearDataOpen:  core.NewSignal(view, false),
			grantsRevision: core.NewSignal(view, uint64(0)),
		}
		market := &page.market
		filter := page.pluginFilter
		if settings.Back != nil {
			// 顶栏每次重挂都会重新登记返回，必须主动转交内层导航而非依赖登记先后。
			settings.Back.Set(func() bool {
				if section.Get() == SectionMarket {
					if clearTitleSearch(settings.TitleSearch) {
						return true
					}
					return market.back()
				}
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
				state := settings.Plugins.State()
				// 市场下载进入安装/预览后转到已安装插件分组，避免确认页被一级导航遮住。
				if installationNeedsPage(state) && section.GetUntracked() == SectionMarket {
					section.Set(SectionPlugins)
				}
				// 离开预览阶段时撤销风险弹层；主题切换不改变阶段，弹层保留。
				if state.Phase != installflow.Previewing && riskOpen.GetUntracked() {
					riskOpen.Set(false)
				}
			})
		}
		if settings.TitleSearch != nil {
			// 只有当前正文确实可筛选时显示搜索；普通快照/主题/尺寸变化不清输入。
			view.Effect(func() {
				placeholder, visible := "", false
				switch section.Get() {
				case SectionPlugins:
					placeholder = "搜索已安装插件…"
					if settings.Plugins.State != nil {
						state := settings.Plugins.State()
						_, showingDetail := detail.record(state)
						visible = pluginListSearchVisible(state) && !showingDetail
					}
				case SectionMarket:
					placeholder, visible = "搜索插件市场…", settings.Market.State != nil
				}
				_ = settings.TitleSearch.SetPage(placeholder, visible)
			})
		}

		return core.Dynamic(func(inner *core.Scope) core.Node {
			return settingsView(
				inner, cx, view, settings, section, selected, materialSelected, saveErr, riskOpen, detail, market, filter, diagnostics,
			)
		})
	}
}

// installationNeedsPage 只针对安装阶段转交确认页，不因普通目录刷新改变一级导航。
func installationNeedsPage(state installflow.State) bool {
	switch state.Phase {
	case installflow.Preparing, installflow.Previewing, installflow.Committing, installflow.Complete:
		return true
	default:
		return false
	}
}

// pluginListSearchVisible 仅在实际列表阶段显示筛选输入，错误、预览与进度页不放空搜索。
func pluginListSearchVisible(state installflow.State) bool {
	if state.Busy() || state.Preview != nil || state.RecoveryRequired {
		return false
	}
	switch state.Phase {
	case installflow.Unavailable, installflow.CleanupFailed, installflow.Closed, installflow.Complete:
		return false
	default:
		return true
	}
}

// settingsTheme 保留中性实色基线；view 只供局部样式读取实际材质，不参与正文重建。
type settingsTheme struct {
	view       *core.Scope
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
			background: core.RGB(0x202020),
			card:       core.RGB(0x282828),
			text:       core.RGB(0xF2F2F2),
			subtle:     core.RGB(0xAAAAAA),
			border:     core.RGB(0x484848),
			control:    core.RGB(0x282828),
			hover:      core.RGB(0x333333),
			selected:   core.RGB(0x3D3D3D),
			danger:     core.RGB(0xF2B8B5),
		}
	}

	// 参考图中的暖红来自云母透过壁纸，不作为应用基础底色。
	return settingsTheme{
		background: core.RGB(0xF5F5F5),
		card:       core.RGB(0xFCFCFC),
		text:       core.RGB(0x222222),
		subtle:     core.RGB(0x666666),
		border:     core.RGB(0xD6D6D6),
		control:    core.RGB(0xFCFCFC),
		hover:      core.RGB(0xEEEEEE),
		selected:   core.RGB(0xE4E4E4),
		danger:     core.RGB(0xB3261E),
	}
}

// surfaceColors 只在 StyleFunc 等局部回调内调用，材质/高对比度变化不重挂控件。
// 叠色参考 ZTools 设置的浅色 50%/60% 白底与深色 4%/6% 白底；文字保持实色。
func (colors settingsTheme) surfaceColors() settingsTheme {
	if colors.view == nil {
		return colors
	}
	if colors.view.Env().IncreaseContrast() || !desktop.ShowsMaterial(colors.view) {
		return colors
	}

	dark := colors.background.Dark()
	colors.background = core.Transparent
	if dark {
		colors.card = core.RGBA(0xFFFFFF, 0.04)
		colors.control = core.RGBA(0xFFFFFF, 0.06)
		colors.hover = core.RGBA(0xFFFFFF, 0.09)
		colors.selected = core.RGBA(0xFFFFFF, 0.14)
	} else {
		colors.card = core.RGBA(0xFFFFFF, 0.50)
		colors.control = core.RGBA(0xFFFFFF, 0.60)
		// 状态色先叠到控件底上，避免悬停/选中时丢掉保障文字可读的白色底层。
		colors.hover = core.RGBA(0x000000, 0.04).Over(core.RGB(0xFFFFFF)).Faded(0.64)
		colors.selected = core.RGBA(0x000000, 0.06).Over(core.RGB(0xFFFFFF)).Faded(0.70)
	}
	return colors
}

// cardStyle 仅返回卡片局部底色，不改变布局或文字透明度。
func (colors settingsTheme) cardStyle() core.Style {
	return core.Style{Background: colors.surfaceColors().card}
}

// controlStyle 保持普通按钮与下拉的底色、按下和禁用状态原位响应。
func (colors settingsTheme) controlStyle() core.Style {
	current := colors.surfaceColors()
	return core.Style{
		Background: current.control,
		Hover:      &core.Style{Background: current.hover},
		Pressed:    &core.Style{Background: current.selected},
		Disabled:   &core.Style{Background: current.control, Color: colors.subtle, BorderColor: colors.border},
	}
}

// itemStyle 在已打开的菜单/下拉中原位更新状态色，焦点仍由实色描边辅助区分。
func (colors settingsTheme) itemStyle() core.Style {
	current := colors.surfaceColors()
	return core.Style{
		Hover:        &core.Style{Background: current.hover},
		Focus:        &core.Style{Background: current.hover},
		Pressed:      &core.Style{Background: current.selected},
		Selected:     &core.Style{Background: current.selected},
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: -2},
	}
}

// popupStyle 给悬浮层更实的叠色，避免菜单或确认文字和下层正文混在一起。
// 不给弹层叠加第二个材质，也不靠整个控件的 Opacity 淡化文字。
func (colors settingsTheme) popupStyle() core.Style {
	current := colors.surfaceColors()
	background := current.card
	if current.background == core.Transparent {
		background = colors.background.Faded(0.96)
	}
	return core.Style{Background: background}
}

// settingsView 绘制左侧分组菜单与右侧滚动内容。
//
// content 只在 Dynamic 内跟随主题、分组和插件快照重建；窗口作用域的
// 稳定 Scope 另行传入，供文件选择器等长生命周期操作使用。
func settingsView(view, cx, window *core.Scope, settings Options,
	section, selected, materialSelected, saveErr *core.Signal[string],
	riskOpen *core.Signal[bool], detail *pluginDetailState, market *marketPageState,
	filter *core.Signal[string], diagnostics *diagnosticsUI,
) core.Node {
	colors := settingsColorsFor(view.Env().Dark())
	colors.view = view
	var content core.Node
	switch section.Get() {
	case SectionGeneral:
		// 独立页面 Scope 保留按键节点；局部反馈不重跑外层 Dynamic，离页则取消录入。
		content = core.Func(func(scope *core.Scope) core.Node {
			return generalSettingsPage(scope, settings, colors)
		})
	case SectionSync:
		content = core.Func(func(scope *core.Scope) core.Node {
			return syncTargetPage(scope, settings.SyncTarget, colors)
		})
	case SectionCustomData:
		content = core.Func(func(scope *core.Scope) core.Node {
			return customDataPage(scope, settings.CustomData, colors)
		})
	case SectionPlugins:
		content = core.Func(func(page *core.Scope) core.Node {
			colors.view = page
			return core.Dynamic(func(*core.Scope) core.Node {
				return pluginSettingsPage(window, settings, colors, riskOpen, detail, filter)
			})
		})
	case SectionMarket:
		content = pluginMarketView(settings, colors, market)
	case SectionAbout:
		content = aboutSettingsPage(view, settings, colors, diagnostics)
	default:
		content = appearanceSettingsPage(
			view, cx, colors, selected, materialSelected, saveErr, settings,
		)
	}

	return core.View{
		TestID: "app-settings",
		Style:  core.Style{Direction: core.Row},
		// 尺寸与底材仅更新布局，不因独立窗口缩放而重挂页面、菜单或输入。
		StyleFunc: func() core.Style {
			size := core.Size{Width: Width, Height: Height}
			if settings.Size != nil {
				size = settings.Size()
			}
			return core.Style{Width: core.Pt(size.Width), Height: core.Pt(size.Height),
				Background: colors.surfaceColors().background}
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
			Borders:     core.Edges{Right: 1},
			BorderColor: colors.border,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{
			core.Text{
				Content: "设置",
				Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
			},
			settingsNavButton(colors, section, settings, SectionGeneral, "通用设置", "app-settings-nav-general"),
			core.Show{When: func() bool { return settings.SyncTarget.State != nil }, Then: func(*core.Scope) core.Node {
				return settingsNavButton(colors, section, settings, SectionSync, "同步", "app-settings-nav-sync")
			}},
			core.Show{When: func() bool { return settings.CustomData.State != nil }, Then: func(*core.Scope) core.Node {
				return settingsNavButton(colors, section, settings, SectionCustomData, "自定义数据", "app-settings-nav-custom-data")
			}},
			settingsNavButton(colors, section, settings, SectionAppearance, "外观", "app-settings-nav-appearance"),
			settingsNavButton(colors, section, settings, SectionPlugins, "已安装插件", "app-settings-nav-plugins"),
			core.Show{When: func() bool { return settings.Market.State != nil }, Then: func(*core.Scope) core.Node {
				return settingsNavButton(colors, section, settings, SectionMarket, "插件市场", "app-settings-nav-market")
			}},
			core.View{Style: core.Style{FlexGrow: 1}},
			settingsNavButton(colors, section, settings, SectionAbout, "关于", "app-settings-nav-about"),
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
		ColumnGap:    10,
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
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			background := current.card
			if section.Get() == value {
				background = current.selected
			}
			return core.Style{
				Background: background,
				Hover:      &core.Style{Background: current.hover},
				Pressed:    &core.Style{Background: current.selected},
			}
		},
		OnPress: func(core.PressEvent) {
			section.Set(value)
			if value == SectionPlugins {
				RefreshPluginsOnSection(settings.Plugins)
			} else if value == SectionMarket && settings.Market.Refresh != nil {
				settings.Market.Refresh()
			}
		},
		Children: []core.Node{
			core.Icon{SVG: settingsNavigationIcon(value), Style: core.Style{Width: core.Pt(17), Height: core.Pt(17)}},
			core.Text{Content: title},
		},
	}
}

// settingsNavigationIcon 只使用通用 Lucide 图标，不复制参考产品的品牌素材。
func settingsNavigationIcon(section string) *core.SVG {
	switch section {
	case SectionSync:
		return lucide.CloudSync()
	case SectionPlugins:
		return lucide.Puzzle()
	case SectionMarket:
		return lucide.ShoppingBag()
	case SectionAbout:
		return lucide.Info()
	case SectionCustomData:
		return lucide.Settings()
	case SectionAppearance:
		return lucide.Palette()
	default:
		return lucide.Settings()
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

// appearanceSettingsPage 绘制“外观”分组、主题和窗口材质设置行。
func appearanceSettingsPage(view, cx *core.Scope, colors settingsTheme,
	selected, materialSelected, saveErr *core.Signal[string], settings Options,
) core.Node {
	theme := appearanceSelect(view, cx, colors, selected, saveErr, settings.Plugins.Touch)
	material := windowMaterialSelect(view, cx, colors, materialSelected, saveErr, settings.Plugins.Touch)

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
				StyleFunc: colors.cardStyle,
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
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
						Children: []core.Node{
							core.View{
								Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
								Children: []core.Node{
									core.Text{
										Content: "窗口材质",
										Style:   core.Style{Color: colors.text, FontSize: 14},
									},
									core.Text{
										Content: "选择系统窗口材质，默认不使用材质",
										Style:   core.Style{Color: colors.subtle, FontSize: 12},
									},
								},
							},
							material,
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
	control := settingsSelect(colors)
	control.TestID = "app-settings-theme"
	control.Label = "主题设置"
	control.Items = appearanceItems
	control.Value = func() *string {
		value := selected.Get()
		return &value
	}
	control.OnChange = func(next *string) {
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
	}
	control.Trigger = settingsSelectTrigger(colors, "app-settings-theme-value", func() string {
		return appearanceTitle(selected.Get())
	})
	return control
}

// windowMaterialSelect 只保存材质选择；应用组合层将已保存值绑定到实际窗口。
// 选中值和触发器在局部绑定中读取信号，不让材质切换重挂设置正文。
func windowMaterialSelect(view, cx *core.Scope, colors settingsTheme,
	selected, saveErr *core.Signal[string], touch func(),
) base.Select {
	control := settingsSelect(colors)
	control.TestID = "app-settings-window-material"
	control.Label = "窗口材质"
	control.Items = windowMaterialItems
	control.Value = func() *string {
		value := selected.Get()
		return &value
	}
	control.OnChange = func(next *string) {
		if next == nil {
			return
		}
		material, ok := parseWindowMaterial(*next)
		if !ok {
			return
		}
		// 先提交存储，失败不乐观改变选中项，也不通知已有预览续期。
		if err := SaveWindowMaterial(cx, material); err != nil {
			saveErr.Set(appearanceSaveFailedMessage)
			return
		}
		view.Batch(func() {
			selected.Set(*next)
			saveErr.Set("")
		})
		if touch != nil {
			touch()
		}
	}
	control.Trigger = settingsSelectTrigger(colors, "app-settings-window-material-value", func() string {
		return windowMaterialTitle(selected.Get())
	})
	return control
}

// settingsSelectTrigger 绑定下拉显示名称，保持控件焦点和展开状态。
func settingsSelectTrigger(colors settingsTheme, testID string, title func() string) core.Node {
	return core.View{
		Style: core.Style{
			Direction:      core.Row,
			AlignItems:     core.AlignCenter,
			JustifyContent: core.JustifySpaceBetween,
			FlexGrow:       1,
		},
		Children: []core.Node{
			core.Text{
				TestID:      testID,
				ContentFunc: title,
				Style:       core.Style{Color: colors.text, FontSize: 13},
			},
			core.Text{
				Content: "▾",
				Style:   core.Style{Color: colors.subtle, FontSize: 11},
			},
		},
	}
}

// settingsSelect 复用外观卡片的下拉样式；各行仅绑定自己的值和保存动作。
func settingsSelect(colors settingsTheme) base.Select {
	return base.Select{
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
			FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
		},
		StyleFunc: colors.controlStyle,
		Offset:    4,
		PopupStyle: core.Style{
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
			Padding:      core.All(4),
		},
		PopupStyleFunc: colors.popupStyle,
		ListStyle:      core.Style{MaxHeight: core.Pt(240)},
		ItemStyleFunc:  colors.itemStyle,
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
