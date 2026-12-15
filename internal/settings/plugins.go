package settings

import (
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// 插件安装界面沿用的参考尺寸；points 与 ZTools 的 CSS px 接近但不声称已实测。
const (
	pluginSettingsContentWidth core.Points = 480
	pluginSettingsIconSize     core.Points = 64
	pluginSettingsDialogWidth  core.Points = 420
)

// pluginSettingsPage 绘制插件分组：左侧导航之外的右侧内容。
//
// State、Notice 等闭包只提供展示快照与用户动作；这里不打开 Store/Session，
// 也不执行任何磁盘 I/O。window 是窗口首次 content 的稳定 Scope，交给文件
// 选择器，避免把 Dynamic 重绘产生的短命 Scope 用于异步答复。
func pluginSettingsPage(window *core.Scope, settings Options, colors settingsTheme,
	riskOpen *core.Signal[bool], detail *pluginDetailState, filter *core.Signal[string],
) core.Node {
	available := settings.Plugins.State != nil
	var state installflow.State
	if available {
		state = settings.Plugins.State()
	}

	// 详情覆盖右侧内容区；状态写入或恢复提示不会把当前详情替换成安装进度页。
	if record, ok := detail.record(state); ok && pluginDetailVisible(state) {
		return pluginSettingsDetailView(settings.Plugins, state, colors, record, detail)
	}

	parts := []core.Node{pluginSettingsHeader(window, settings, state, colors, available)}

	if settings.Plugins.Notice != nil {
		if notice := settings.Plugins.Notice(); notice != "" {
			parts = append(parts, pluginSettingsNoticeView(colors, notice))
		}
	}
	if available {
		if status := pluginSettingsStatusText(state); status != "" {
			parts = append(parts, pluginSettingsStatusView(colors, state, status))
		}
	}

	if !available {
		parts = append(parts, pluginSettingsStatusView(colors, installflow.State{}, installflow.MessageInstallConfig))
		parts = append(parts, pluginSettingsUnavailableView(colors, installflow.MessageInstallConfig))
		return pluginSettingsRoot(parts...)
	}

	// 自动检查结果只提示可更新数量；安装仍需用户进入市场并确认。
	if settings.Market.State != nil && pluginDetailVisible(state) {
		if updates := pluginMarketUpdateCount(state.Records, settings.Market.State().Entries); updates > 0 {
			parts = append(parts, pluginMarketUpdatesView(settings, colors, updates, func() {
				if settings.Section != nil {
					settings.Section.Set(SectionMarket)
				}
				if settings.Market.Refresh != nil {
					settings.Market.Refresh()
				}
			}))
		}
	}

	switch {
	case state.RecoveryRequired:
		// 恢复状态优先于任何操作，停止安装并保留证据。
		parts = append(parts, pluginSettingsRecoveryView(colors))
	case state.Phase == installflow.Unavailable:
		if state.MissingResource != nil && settings.Plugins.Uninstall != nil {
			parts = append(parts, pluginMissingResourceView(colors, settings.Plugins, *state.MissingResource))
		} else {
			parts = append(parts, pluginSettingsUnavailableView(colors, state.Message))
		}
	case state.Busy():
		parts = append(parts, pluginSettingsBusyView(colors, settings.Plugins, state))
	case state.Phase == installflow.Previewing && state.Preview != nil:
		parts = append(parts, pluginPreviewBody(window, settings.Plugins, colors, state, riskOpen))
	case state.Phase == installflow.CleanupFailed:
		parts = append(parts, pluginSettingsCleanupFailedView(colors, settings.Plugins))
	case state.Phase == installflow.Complete:
		parts = append(parts, pluginSettingsCompleteView(colors, settings.Plugins, state))
	default:
		updates := pluginMarketUpdateEntries(state.Records, pluginMarketEntries(settings))
		active := "all"
		if filter != nil {
			active = filter.Get()
		}
		query := pluginSettingsQuery(settings)
		records := state.Records
		if active == "updates" {
			records = pluginSettingsUpdatedRecords(state.Records, updates)
		}
		if query != "" {
			records = pluginSettingsMatchRecords(records, query)
		}
		parts = append(parts,
			pluginSettingsFilterView(colors, state.Records, updates, filter),
			pluginSettingsRecordsView(settings, colors, records, detail, updates, active == "updates", query != ""),
		)
	}

	root := pluginSettingsRoot(parts...)
	if settings.Plugins.Drop != nil && pluginImportAllowed(state) {
		root.OnFileDrop = func(uris []string) {
			settings.Plugins.Drop(window, uris, settings.Activate)
		}
		// 列表为空时，内容区下方的留白也能接收拖放。
		root.StyleFunc = func() core.Style {
			height := core.Points(Height)
			if settings.Size != nil {
				height = settings.Size().Height
			}
			return core.Style{MinHeight: core.Pt(height)}
		}
	}
	return root
}

// pluginSettingsRoot 是插件页的纵向容器；各区块自行处理左右内边距，
// 预览区块才能保持 480 points 的最大内容宽度。
func pluginSettingsRoot(children ...core.Node) core.View {
	return core.View{
		TestID: "plugin-settings-page",
		Style: core.Style{
			Direction: core.Column,
			Width:     core.Pct(100),
			Gap:       12,
		},
		Children: children,
	}
}

// pluginSettingsHeader 绘制标题、刷新与右上角“更多 → 导入本地插件”。
func pluginSettingsHeader(window *core.Scope, settings Options, state installflow.State,
	colors settingsTheme, available bool,
) core.Node {
	plugins := settings.Plugins
	children := []core.Node{
		core.Text{
			Content: "插件",
			Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
		},
		core.View{Style: core.Style{FlexGrow: 1}},
	}
	if available {
		refreshDisabled := state.Busy() || state.Preview != nil ||
			state.RecoveryRequired || (state.Phase == installflow.Unavailable && state.MissingResource == nil)
		children = append(children, base.Button{
			TestID:    "plugin-refresh",
			Style:     pluginSettingsSecondaryButtonStyle(colors),
			StyleFunc: colors.controlStyle,
			Disabled:  func() bool { return refreshDisabled },
			OnPress: func(core.PressEvent) {
				if plugins.Refresh != nil {
					plugins.Refresh()
				}
			},
			Children: []core.Node{core.Text{Content: "刷新"}},
		})
		children = append(children, pluginSettingsImportMenu(window, settings, state, colors))
	}

	return core.View{
		Style: core.Style{
			Direction:  core.Row,
			AlignItems: core.AlignCenter,
			Gap:        10,
			Padding:    core.Edges{Top: 24, Right: 32, Left: 32},
		},
		Children: children,
	}
}

func pluginImportAllowed(state installflow.State) bool {
	return !state.Busy() && state.Preview == nil && !state.RecoveryRequired &&
		state.Phase != installflow.Unavailable && state.Phase != installflow.CleanupFailed && state.Phase != installflow.Closed
}

// pluginSettingsImportMenu 提供“更多 → 导入本地插件”。
//
// base.Menu 没有禁用字段；忙碌、已有预览或需要恢复时退化为禁用的只读
// 按钮，避免出现看起来可用却不会导入的菜单。
func pluginSettingsImportMenu(window *core.Scope, settings Options,
	state installflow.State, colors settingsTheme,
) core.Node {
	if settings.Plugins.Import == nil || !pluginImportAllowed(state) {
		return base.Button{
			TestID:    "plugin-import-more",
			Style:     pluginSettingsSecondaryButtonStyle(colors),
			StyleFunc: colors.controlStyle,
			Disabled:  func() bool { return true },
			Children:  []core.Node{core.Text{Content: "更多"}},
		}
	}

	return base.Menu{
		TestID:    "plugin-import-more",
		Style:     pluginSettingsSecondaryButtonStyle(colors),
		StyleFunc: colors.controlStyle,
		Align:     core.AlignEnd,
		Offset:    4,
		PopupStyle: core.Style{
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
			Padding:      core.All(4),
		},
		PopupStyleFunc: colors.popupStyle,
		Trigger: core.Text{
			Content: "更多",
			Style:   core.Style{Color: colors.text, FontSize: 13},
		},
		Children: pluginSettingsMoreItems(window, settings, colors),
	}
}

// pluginSettingsMoreItems 只提供本地导入，市场使用独立的一级菜单。
func pluginSettingsMoreItems(window *core.Scope, settings Options, colors settingsTheme) []core.Node {
	items := []core.Node{
		base.MenuItem{
			TestID:    "plugin-import-local",
			Style:     pluginSettingsMenuItemStyle(colors),
			StyleFunc: colors.itemStyle,
			OnSelect: func() {
				// 始终使用窗口首次创建的稳定 Scope，而不是本次重绘的范围。
				settings.Plugins.Import(window, settings.Activate)
			},
			Children: []core.Node{core.Text{Content: "导入本地插件"}},
		},
	}
	return items
}

// pluginSettingsMenuItemStyle 是“更多”菜单项的默认、悬停、焦点与按下层级。
func pluginSettingsMenuItemStyle(colors settingsTheme) core.Style {
	return core.Style{
		Height:       core.Pt(32),
		Direction:    core.Row,
		AlignItems:   core.AlignCenter,
		Padding:      core.Symmetric(0, 10),
		CornerRadius: 4,
		Color:        colors.text,
		FontSize:     13,
		Hover:        &core.Style{Background: colors.hover},
		Focus:        &core.Style{Background: colors.hover},
		Pressed:      &core.Style{Background: colors.selected},
	}
}

// pluginSettingsNoticeView 是固定动作提示，独立于当前安装快照展示，
// 不会覆盖列表或预览。
func pluginSettingsNoticeView(colors settingsTheme, notice string) core.Node {
	return core.View{
		TestID:    "plugin-notice",
		Role:      core.RoleAlert,
		StyleFunc: colors.cardStyle,
		Style: core.Style{
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Padding:      core.Symmetric(8, 10),
			Margin:       core.Edges{Right: 32, Left: 32},
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.danger,
			CornerRadius: 6,
		},
		Children: []core.Node{
			core.Text{
				Content: notice,
				Style:   core.Style{Color: colors.danger, FontSize: 12},
			},
		},
	}
}

// pluginSettingsStatusView 展示 state.Message 或阶段说明；错误与恢复
// 使用危险色，但仍保留当前列表/预览快照。
func pluginSettingsStatusView(colors settingsTheme, state installflow.State, status string) core.Node {
	color := colors.subtle
	if state.Error || state.RecoveryRequired {
		color = colors.danger
	}
	return core.View{
		TestID: "plugin-status",
		Role:   core.RoleStatus,
		Style: core.Style{
			Direction: core.Row,
			Padding:   core.Edges{Right: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{
				Content: status,
				Style:   core.Style{Color: color, FontSize: 13},
			},
		},
	}
}

// pluginSettingsStatusText 把快照映射为简短中文说明；Message 优先，
// 其余按阶段给出不涉及运行或授权的进度描述。
func pluginSettingsStatusText(state installflow.State) string {
	if state.Message != "" {
		return state.Message
	}
	if state.RecoveryRequired {
		return "安装状态需要恢复，已停止继续安装"
	}

	switch state.Phase {
	case installflow.Opening:
		return "正在打开本地插件安装位置…"
	case installflow.Preparing:
		return "正在准备插件包…"
	case installflow.Committing:
		return "正在登记安装记录…"
	case installflow.Removing:
		return "正在卸载插件…"
	case installflow.Cleaning:
		return "正在清理临时文件…"
	case installflow.CleanupFailed:
		return "临时文件清理失败"
	case installflow.Complete:
		return "安装登记已完成"
	case installflow.Unavailable:
		return "本地插件安装不可用"
	case installflow.Previewing:
		return "请确认插件包信息"
	case installflow.Closed:
		return "安装会话已关闭"
	case installflow.Idle:
		// 空闲态也给出稳定状态，供列表页确认当前真实记录数量。
		if len(state.Records) == 0 {
			return "尚未安装插件"
		}
		return "已安装 " + strconv.Itoa(len(state.Records)) + " 个插件"
	default:
		return ""
	}
}

// pluginSettingsUnavailableHint 只按固定分类给出建议，不推断未知原因或提供破坏性修复。
func pluginSettingsUnavailableHint(message string) string {
	switch message {
	case installflow.MessageInstallConfig:
		return "当前未配置完整的本地安装依赖或策略；请使用配置完整的 NSpark 版本。导入与预览已停用。"
	case installflow.MessageInstallPlatform:
		return "当前系统缺少本地安装所需的支持；请使用受支持的 Windows 版本，不要手动复制文件绕过检查。"
	case installflow.MessageInstallDirectory:
		return "请检查应用数据目录是否存在、是否为普通目录，以及当前账户的读写权限；不要通过删除安装目录绕过检查。"
	case installflow.MessageInstallLocked:
		return "请正常退出占用同一安装目录的其他 NSpark 实例，再重新启动当前应用；不要手动删除锁文件。"
	case installflow.MessageInstallClosed:
		return "请重新启动 NSpark 后再试；关闭的安装会话不会继续接收插件包。"
	case installflow.MessageInstallRecovery:
		return "现有安装记录或文件未能通过恢复检查；这不是重新选择插件包可以解决的预览冲突。请退出应用并备份安装数据，再核对一致性；不要手动删除版本目录或事务日志，当前没有自动修复入口。"
	case installflow.MessageInstallMetadata:
		return "安装记录、事务日志或其路径形态未通过检查。请退出应用并备份安装数据后核对；不要删除记录或版本目录来强行导入，当前没有自动修复入口。"
	default:
		return "尚未确定具体原因，请先查看上方状态。重新启动仍不可用时请保留现有安装数据，不要直接删除安装目录。"
	}
}

// pluginSettingsUnavailableView 明确说明本地安装不可用，不显示导入按钮，
// 也不假装可以通过其他入口完成安装。
func pluginSettingsUnavailableView(colors settingsTheme, message string) core.Node {
	return core.View{
		TestID: "plugin-unavailable",
		Style: core.Style{
			Direction: core.Column,
			Gap:       8,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{
				Content: "无法导入本地插件",
				Style:   core.Style{Color: colors.text, FontSize: 15, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				TestID:  "plugin-unavailable-hint",
				Content: pluginSettingsUnavailableHint(message),
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
		},
	}
}

// 恢复页仅提供刷新和卸载。弹窗的状态与当前记录一起销毁，避免复用上次的删除选择。
func pluginMissingResourceView(colors settingsTheme, plugins InstallViewOptions, record catalog.Record) core.Node {
	return core.Func(func(scope *core.Scope) core.Node {
		detail := &pluginDetailState{
			uninstallOpen: core.NewSignal(scope, false),
			deleteData:    core.NewSignal(scope, false),
		}
		return core.View{
			TestID: "plugin-missing-resource",
			Style: core.Style{
				Direction: core.Column, Gap: 8, AlignItems: core.AlignStart,
				Padding: core.Edges{Right: 32, Bottom: 32, Left: 32},
			},
			Children: []core.Node{
				core.Text{
					Content: record.Manifest.Name + "  " + record.Manifest.Version,
					Style:   core.Style{Color: colors.text, FontSize: 15, FontWeight: core.FontWeightSemibold},
				},
				core.Text{Content: record.Manifest.ID, Style: core.Style{Color: colors.subtle, FontSize: 13}},
				core.Text{
					Content: "插件缺少入口文件或图标。恢复文件后点击刷新，或卸载这个插件后重新安装。卸载默认保留插件数据。",
					Style:   core.Style{Color: colors.subtle, FontSize: 13},
				},
				base.Button{
					TestID: "plugin-missing-uninstall", Label: "卸载缺少文件的插件",
					Style:    pluginSettingsDangerButtonStyle(colors),
					OnPress:  func(core.PressEvent) { detail.uninstallOpen.Set(true) },
					Children: []core.Node{core.Text{Content: "卸载插件"}},
				},
				pluginUninstallDialog(colors, plugins, record, detail),
			},
		}
	})
}

// pluginSettingsQuery 返回当前标题栏搜索词（小写）；未接线时为空。
func pluginSettingsQuery(settings Options) string {
	if settings.TitleSearch == nil {
		return ""
	}

	return strings.ToLower(settings.TitleSearch.Query())
}

// pluginSettingsMatchRecords 匹配名称、ID、简介与分类，不把提示中的来源当作搜索词。
func pluginSettingsMatchRecords(records []catalog.Record, query string) []catalog.Record {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return records
	}
	matched := make([]catalog.Record, 0, len(records))
	for _, record := range records {
		value := record.Manifest
		searchable := strings.ToLower(value.Name + "\n" + value.ID + "\n" + value.Description + "\n" + value.Category)
		if strings.Contains(searchable, query) {
			matched = append(matched, record)
		}
	}

	return matched
}

// pluginSettingsUpdatedRecords 只保留有市场更新的记录，保持原列表顺序。
func pluginSettingsUpdatedRecords(records []catalog.Record, updates map[string]market.Entry) []catalog.Record {
	filtered := make([]catalog.Record, 0, len(updates))
	for _, record := range records {
		if _, ok := updates[record.Manifest.ID]; ok {
			filtered = append(filtered, record)
		}
	}

	return filtered
}

// pluginSettingsFilterView 绘制“全部/更新”筛选，数量来自当前快照。
func pluginSettingsFilterView(colors settingsTheme, records []catalog.Record,
	updates map[string]market.Entry, filter *core.Signal[string],
) core.Node {
	tab := func(value, label string, count int) core.Node {
		selected := func() bool { return filter != nil && filter.Get() == value }
		return base.Button{
			TestID: "plugin-filter-" + value, Label: label,
			Selected: selected,
			StyleFunc: func() core.Style {
				current := colors.surfaceColors()
				style := core.Style{
					Height: core.Pt(30), Direction: core.Row, AlignItems: core.AlignCenter,
					Padding: core.Symmetric(0, 12), CornerRadius: 15,
					Background: colors.card, BorderWidth: 1, BorderColor: colors.border,
					Color: colors.subtle, Hover: &core.Style{Background: current.hover},
					FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
				}
				if selected() {
					style.Background, style.Color, style.BorderColor = colors.selected, colors.text, colors.text
				}

				return style
			},
			OnPress: func(core.PressEvent) {
				if filter != nil {
					filter.Set(value)
				}
			},
			Children: []core.Node{core.Text{Content: label + " " + strconv.Itoa(count)}},
		}
	}

	return core.View{
		TestID: "plugin-filters",
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: []core.Node{tab("all", "全部", len(records)), tab("updates", "更新", len(updates))},
	}
}

// pluginSettingsRecordsView 绘制紧凑的已安装记录；操作按钮互为独立命中目标。
func pluginSettingsRecordsView(settings Options, colors settingsTheme, records []catalog.Record,
	detail *pluginDetailState, updates map[string]market.Entry, updatesOnly, searching bool,
) core.Node {
	children := make([]core.Node, 0, len(records))
	if len(records) == 0 {
		children = append(children, core.Text{
			TestID:  "plugin-list-empty",
			Content: pluginSettingsEmptyMessage(settings, updatesOnly, searching),
			Style:   core.Style{Color: colors.subtle, FontSize: 13},
		})
	} else {
		for _, record := range records {
			update, hasUpdate := updates[record.Manifest.ID]
			children = append(children, pluginSettingsRecordRow(settings, colors, record, detail, update, hasUpdate))
		}
	}

	return core.View{
		TestID:   "plugin-list",
		Style:    core.Style{Direction: core.Column, Gap: 8, Padding: core.Edges{Right: 32, Bottom: 32, Left: 32}},
		Children: children,
	}
}

// pluginSettingsEmptyMessage 只在成功取得目录且没有错误时确认“最新”。
func pluginSettingsEmptyMessage(settings Options, updatesOnly, searching bool) string {
	if searching {
		return "没有匹配的插件。"
	}
	if !updatesOnly {
		if settings.Plugins.Drop != nil {
			return "拖入一个 .nspp 插件包，或通过右上角“更多”菜单导入。"
		}
		return "使用右上角“更多”菜单导入 .nspp 本地插件包。"
	}
	if settings.Market.State == nil {
		return "尚未检查更新。"
	}
	snapshot := settings.Market.State()
	switch {
	case snapshot.Refreshing():
		return "正在加载插件目录，暂时无法确认最新状态。"
	case snapshot.Error != "" || snapshot.ThirdPartyError != "":
		return "插件目录加载失败，暂时无法确认最新状态。"
	case snapshot.Cached || snapshot.ThirdPartyCached:
		return "插件目录来自缓存，暂时无法确认最新状态。"
	case snapshot.FetchedAt == "" && snapshot.ThirdPartyFetchedAt == "":
		return "尚未检查更新。"
	case snapshot.FetchedAt == "" || snapshot.ThirdPartyFetchedAt == "":
		return "尚未完成全部插件目录的更新检查。"
	default:
		return "未发现可用更新。"
	}
}

// pluginSettingsRecordRow 的普通行容器没有点击处理，详情与更新按钮平级独立。
// 三个区域各绘制一次卡片底色，不重复叠加材质；图标和两行摘要属于详情命中区。
func pluginSettingsRecordRow(settings Options, colors settingsTheme, record catalog.Record,
	detail *pluginDetailState, update market.Entry, hasUpdate bool,
) core.Node {
	name := strings.TrimSpace(record.Manifest.Name)
	if name == "" {
		name = record.Manifest.ID
	}
	iconChildren := []core.Node{pluginSettingsInstalledIcon(settings, record)}
	if hasUpdate {
		iconChildren = append(iconChildren, core.View{
			TestID:                      "plugin-record-update-dot-" + record.Manifest.ID,
			AccessibilityElementsHidden: func() bool { return true },
			Style: core.Style{
				Position: core.Absolute, Top: core.Pt(0), Left: core.Pt(0),
				Width: core.Pt(8), Height: core.Pt(8), CornerRadius: 4,
				Background: core.RGB(0xE5484D),
			},
		})
	}
	children := []core.Node{
		base.Button{
			TestID: "plugin-record-" + record.Manifest.ID,
			Label:  "查看插件详情：" + name,
			Hint: "插件 ID：" + record.Manifest.ID + "；" + pluginPreviewSourceLabel(record.Source) +
				"；发布者：" + pluginPublisherLabel(record.Source) +
				"；声明能力：" + pluginPreviewCapabilitiesLabel(record.Manifest.Capabilities),
			Style: core.Style{
				Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10,
				Height: core.Pct(100), FlexGrow: 1, Padding: core.All(10),
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: -2},
			},
			StyleFunc: func() core.Style {
				current := colors.surfaceColors()
				return core.Style{
					Background: current.card,
					Hover:      &core.Style{Background: current.hover},
					Pressed:    &core.Style{Background: current.selected},
				}
			},
			OnPress: func(core.PressEvent) { detail.open(record.Manifest.ID) },
			Children: []core.Node{
				core.View{
					Style: core.Style{
						Width: core.Pt(40), Height: core.Pt(40),
						Position: core.Relative, FlexShrink: core.NoShrink,
					},
					Children: iconChildren,
				},
				pluginSettingsRecordSummary(colors, record, name),
			},
		},
	}
	if hasUpdate {
		children = append(children, pluginSettingsUpdateButton(settings, colors, update, name))
	}
	children = append(children, core.View{
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Height: core.Pct(100),
			Padding: core.Edges{Right: 10, Left: 6}, FlexShrink: core.NoShrink,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{core.Text{
			TestID: "plugin-record-status-" + record.Manifest.ID,
			// 只表示安装记录状态，不把“已启用”伪装为“正在运行”。
			Content: pluginEnabledLabel(record.Enabled),
			Style:   core.Style{Color: colors.subtle, FontSize: 11},
		}},
	})

	return core.View{
		TestID: "plugin-record-row-" + record.Manifest.ID,
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Height: core.Pt(70),
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8, Overflow: core.Hidden,
		},
		Children: children,
	}
}

// pluginSettingsRecordSummary 保留单行名称、版本、发布者与单行摘要；摘要末尾追加声明能力，
// 让列表同时展示权限来源，不把“已声明”说成“已授权”。
func pluginSettingsRecordSummary(colors settingsTheme, record catalog.Record, name string) core.Node {
	description := strings.TrimSpace(record.Manifest.Description)
	if description == "" {
		description = "未提供简介"
	}
	capabilities := pluginPreviewCapabilitiesLabel(record.Manifest.Capabilities)
	summary := description + "  ·  能力：" + capabilities
	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 3, FlexGrow: 1},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8},
				Children: []core.Node{
					core.Text{
						TestID: "plugin-record-name-" + record.Manifest.ID, Content: name, MaxLines: 1,
						Style: core.Style{
							Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold,
							FlexShrink: core.Shrink(1),
						},
					},
					core.Text{
						TestID:  "plugin-record-version-" + record.Manifest.ID,
						Content: "v" + record.Manifest.Version, MaxLines: 1,
						Style: core.Style{Color: colors.subtle, FontSize: 11, FlexShrink: core.NoShrink},
					},
					core.Text{
						TestID:  "plugin-record-publisher-" + record.Manifest.ID,
						Content: "发布者：" + pluginPublisherLabel(record.Source), MaxLines: 1,
						Style: core.Style{Color: colors.subtle, FontSize: 11, FlexShrink: core.Shrink(1)},
					},
				},
			},
			core.Text{
				TestID: "plugin-record-description-" + record.Manifest.ID, Content: summary, MaxLines: 1,
				Style: core.Style{Color: colors.subtle, FontSize: 12},
			},
		},
	}
}

// pluginSettingsUpdateButton 复查即时许可，图标继承禁用色，不自行确认或运行插件。
func pluginSettingsUpdateButton(settings Options, colors settingsTheme, update market.Entry, name string) core.Node {
	return base.Button{
		TestID: "plugin-record-update-" + update.ID,
		Label:  "更新 " + name,
		Hint:   "更新到 v" + update.Version + "；能力：" + pluginPreviewCapabilitiesLabel(update.Permissions),
		Style: core.Style{
			Width: core.Pt(38), Height: core.Pct(100), FlexShrink: core.NoShrink,
			Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
			Color:        colors.text,
			FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: -2},
		},
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			return core.Style{
				Background: current.card,
				Hover:      &core.Style{Background: current.hover},
				Pressed:    &core.Style{Background: current.selected},
				Disabled:   &core.Style{Background: current.card, Color: colors.subtle},
			}
		},
		Disabled: func() bool { return !pluginSettingsUpdateAllowed(settings, update) },
		OnPress: func(core.PressEvent) {
			if pluginSettingsUpdateAllowed(settings, update) {
				settings.Market.Install(update.Clone())
			}
		},
		Children: []core.Node{core.Icon{
			SVG: lucide.Upload(), Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)},
		}},
	}
}

// pluginSettingsUpdateAllowed 复用市场许可，忙碌、下载中和预览期间禁止重复提交。
func pluginSettingsUpdateAllowed(settings Options, update market.Entry) bool {
	if settings.Market.Install == nil || settings.Market.State == nil || settings.Plugins.State == nil {
		return false
	}
	snapshot := settings.Market.State()
	state := settings.Plugins.State()
	label, allowed := pluginMarketInstallLabel(settings, state, snapshot, update)

	return label == "更新" && allowed
}

// pluginSettingsInstalledIcon 用行 Scope 拥有 Resource，离页或记录替换会取消旧请求。
// 宿主只交付有界重编码 PNG；原生解码仍失败时也回退，绝不把 URL/file 路径交给原生。
func pluginSettingsInstalledIcon(settings Options, record catalog.Record) core.Node {
	fallback := pluginSettingsInstalledIconFallback(record)
	if settings.Plugins.LoadIcon == nil || record.Manifest.Icon == "" {
		return fallback
	}
	return core.Func(func(cx *core.Scope) core.Node {
		resource := core.NewResource(
			cx,
			func() (catalog.Record, bool) { return record.Clone(), true },
			settings.Plugins.LoadIcon,
		)
		return core.Dynamic(func(render *core.Scope) core.Node {
			uri, ok := resource.Get()
			if !ok || resource.Err() != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
				return fallback
			}
			failed := core.NewSignal(render, false)
			return core.Dynamic(func(*core.Scope) core.Node {
				if failed.Get() {
					return fallback
				}
				return core.Image{
					TestID: "plugin-record-icon-" + record.Manifest.ID, ElementsHidden: true,
					Source: core.Src(uri), ResizeMode: core.Contain,
					Style: core.Style{
						Width: core.Pt(40), Height: core.Pt(40), CornerRadius: 8, FlexShrink: core.NoShrink,
					},
					OnError: func(error) { failed.Set(true) },
				}
			})
		})
	})
}

// pluginSettingsInstalledIconFallback 只按已安装清单分类选 Lucide，不借用市场更新分类。
func pluginSettingsInstalledIconFallback(record catalog.Record) core.Node {
	category := strings.TrimSpace(record.Manifest.Category)
	if category == "" {
		category = "未分类"
	}
	tile := pluginMarketCategoryStyle(category)
	return core.View{
		TestID:                      "plugin-record-icon-fallback-" + record.Manifest.ID,
		AccessibilityElementsHidden: func() bool { return true },
		Style:                       core.Style{Width: core.Pt(40), Height: core.Pt(40), FlexShrink: core.NoShrink},
		Children:                    []core.Node{pluginMarketIconTile(tile, 40, 22)},
	}
}

// pluginSettingsBusyView 显示不确定进度；只有提交点之前才提供取消。
func pluginSettingsBusyView(colors settingsTheme, plugins InstallViewOptions,
	state installflow.State,
) core.Node {
	children := []core.Node{
		core.Text{
			Content: pluginSettingsBusyText(state),
			Style:   core.Style{Color: colors.subtle, FontSize: 13},
		},
		base.Progress{
			TestID: "plugin-progress",
			Indeterminate: func() bool {
				return true
			},
			Style: core.Style{Width: core.Pct(100), Height: core.Pt(4)},
			TrackStyle: core.Style{
				Direction:    core.Row,
				Width:        core.Pct(100),
				Height:       core.Pt(4),
				Background:   colors.border,
				CornerRadius: 2,
			},
			// 不确定进度条由应用给出宽度；本组件不显示虚假的百分比数值。
			IndicatorStyle: core.Style{
				Width:        core.Pct(36),
				Height:       core.Pct(100),
				Background:   colors.text,
				CornerRadius: 2,
			},
		},
	}

	// 提交点之后取消不保证能停止已开始的磁盘操作，因此不提供取消按钮。
	if state.Phase == installflow.Opening || state.Phase == installflow.Preparing {
		children = append(children, base.Button{
			TestID:    "plugin-busy-cancel",
			Style:     pluginSettingsSecondaryButtonStyle(colors),
			StyleFunc: colors.controlStyle,
			OnPress: func(core.PressEvent) {
				if plugins.Cancel != nil {
					plugins.Cancel()
				}
			},
			Children: []core.Node{core.Text{Content: "取消准备"}},
		})
	}

	return core.View{
		Style: core.Style{
			Direction: core.Column,
			Gap:       12,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: children,
	}
}

// pluginSettingsBusyText 按阶段给出进度说明。
func pluginSettingsBusyText(state installflow.State) string {
	if state.Message != "" {
		return state.Message
	}
	switch state.Phase {
	case installflow.Opening:
		return "正在打开本地插件安装位置…"
	case installflow.Preparing:
		return "正在校验并准备插件包…"
	case installflow.Committing:
		return "正在登记安装记录，请稍候…"
	case installflow.Removing:
		return "正在卸载插件，请稍候…"
	case installflow.Cleaning:
		return "正在清理临时文件…"
	default:
		return "正在处理本地插件…"
	}
}

// pluginSettingsCompleteView 只给出完成说明与返回插件管理，不出现当前
// 无法执行的“打开插件”。提交后错误明确说明不会自动回滚。
func pluginSettingsCompleteView(colors settingsTheme, plugins InstallViewOptions,
	state installflow.State,
) core.Node {
	note := "新装插件默认启用，更新保留原启用状态和持续声明的权限决定。新增基础权限随安装确认，新增敏感权限在首次调用时单独确认。可在插件详情中管理权限。"
	if state.Error {
		note = "安装登记已提交，但收尾未完成；已提交的安装记录不会自动回滚。"
	}

	return core.View{
		TestID: "plugin-install-complete",
		Style: core.Style{
			Direction: core.Column,
			Gap:       12,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{
				Content: "完成",
				Style:   core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				Content: note,
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			base.Button{
				TestID: "plugin-install-done",
				Style:  pluginSettingsPrimaryButtonStyle(colors),
				OnPress: func(core.PressEvent) {
					// 返回插件管理：重新读取真实记录并离开完成页。
					if plugins.Refresh != nil {
						plugins.Refresh()
					}
				},
				Children: []core.Node{core.Text{Content: "返回插件管理"}},
			},
		},
	}
}

// pluginSettingsCleanupFailedView 提供重试清理；重试动作复用 Cancel，
// 不触发新的安装确认。
func pluginSettingsCleanupFailedView(colors settingsTheme, plugins InstallViewOptions) core.Node {
	return core.View{
		Style: core.Style{
			Direction: core.Column,
			Gap:       12,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{
				Content: "清理未完成",
				Style:   core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				Content: "本次暂存目录仍未清理成功；重试清理前不会继续新的安装。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			base.Button{
				TestID: "plugin-retry-cleanup",
				Style:  pluginSettingsPrimaryButtonStyle(colors),
				OnPress: func(core.PressEvent) {
					if plugins.Cancel != nil {
						plugins.Cancel()
					}
				},
				Children: []core.Node{core.Text{Content: "重试清理"}},
			},
		},
	}
}

// pluginSettingsRecoveryView 要求停止安装并保留证据；不提供任何会写入
// 版本目录或猜测清理的动作。
func pluginSettingsRecoveryView(colors settingsTheme) core.Node {
	return core.View{
		Style: core.Style{
			Direction: core.Column,
			Gap:       8,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{
				Content: "安装状态需要恢复",
				Style:   core.Style{Color: colors.danger, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				Content: "已停止继续安装。请重新启动 NSpark 后按恢复流程处理，并保留现有安装证据，不要手动删除安装目录。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
		},
	}
}

// pluginPreviewBody 绘制插件预览、安装入口和风险确认弹层。
func pluginPreviewBody(window *core.Scope, plugins InstallViewOptions, colors settingsTheme,
	state installflow.State, riskOpen *core.Signal[bool],
) core.Node {
	preview := state.Preview.Clone()
	action, effect, blocked := pluginPreviewAction(preview)

	children := []core.Node{
		pluginPreviewHeader(colors, preview),
		pluginPreviewInfoCard(colors, preview),
	}
	if preview.SourceChanged {
		children = append(children, core.Text{
			TestID:  "plugin-preview-source-changed",
			Content: "来源记录发生变化；这只表示记录的来源不同，不能证明发布者身份已得到验证。",
			Style:   core.Style{Color: colors.subtle, FontSize: 12},
		})
	}
	effectText := core.Text{
		TestID: "plugin-preview-effect", Content: effect,
		Style: core.Style{Color: colors.subtle, FontSize: 12},
	}
	if blocked {
		effectText.Style.Color = colors.danger
		if pluginPreviewSameVersion(preview) {
			effectText.TestID = "plugin-preview-same-version"
		}
	}
	children = append(children, effectText)

	installStyle := pluginSettingsPrimaryButtonStyle(colors)
	installStyle.FlexGrow = 1
	actions := []core.Node{
		base.Button{
			TestID:    "plugin-preview-cancel",
			Style:     pluginSettingsSecondaryButtonStyle(colors),
			StyleFunc: colors.controlStyle,
			OnPress: func(core.PressEvent) {
				// 预览取消才清理本次会话资源。
				if plugins.Cancel != nil {
					plugins.Cancel()
				}
			},
			Children: []core.Node{core.Text{Content: "取消"}},
		},
		base.Button{
			TestID:   "plugin-risk-open",
			Style:    installStyle,
			Disabled: func() bool { return blocked },
			OnPress: func(core.PressEvent) {
				// 只打开风险确认，不在这里调用 Confirm。
				riskOpen.Set(true)
			},
			Children: []core.Node{core.Text{Content: action}},
		},
	}
	children = append(children, core.View{
		Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12},
		Children: actions,
	})
	if !blocked {
		children = append(children, pluginRiskDialog(colors, plugins, preview, state.Revision, action, effect, riskOpen))
	}

	return core.View{
		TestID:    "plugin-preview",
		StyleFunc: colors.cardStyle,
		Style: core.Style{
			Direction:    core.Column,
			Width:        core.Pct(100),
			MaxWidth:     core.Pt(pluginSettingsContentWidth),
			Padding:      core.All(32),
			Margin:       core.Edges{Right: 32, Bottom: 32, Left: 32},
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 8,
			Gap:          16,
		},
		Children: children,
	}
}

// pluginPreviewHeader 显示 64 图标、名称与最多两行简介。
func pluginPreviewHeader(colors settingsTheme, preview install.Preview) core.Node {
	description := strings.TrimSpace(preview.Manifest.Description)
	if description == "" {
		description = "未提供简介"
	}

	return core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
		Children: []core.Node{
			pluginPreviewIcon(colors, preview),
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 6, FlexGrow: 1},
				Children: []core.Node{
					core.Text{
						TestID:  "plugin-preview-name",
						Content: pluginPreviewDisplayName(preview),
						Style:   core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold},
					},
					core.Text{
						Content:  description,
						MaxLines: 2,
						Style:    core.Style{Color: colors.subtle, FontSize: 13},
					},
				},
			},
		},
	}
}

// pluginPreviewIcon 优先使用会话生成的 data URI；缺失时使用中性字母/方块
// 标记，不加载外部图片、不复制品牌图标。
func pluginPreviewIcon(colors settingsTheme, preview install.Preview) core.Node {
	if preview.IconDataURI != "" {
		return core.Image{
			TestID:     "plugin-preview-icon",
			Source:     core.Src(preview.IconDataURI),
			ResizeMode: core.Cover,
			Style: core.Style{
				Width:        core.Pt(pluginSettingsIconSize),
				Height:       core.Pt(pluginSettingsIconSize),
				CornerRadius: 12,
			},
		}
	}

	return core.View{
		TestID: "plugin-preview-icon",
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.surfaceColors().control}
		},
		Style: core.Style{
			Width:          core.Pt(pluginSettingsIconSize),
			Height:         core.Pt(pluginSettingsIconSize),
			Direction:      core.Row,
			AlignItems:     core.AlignCenter,
			JustifyContent: core.JustifyCenter,
			Background:     colors.control,
			BorderWidth:    1,
			BorderColor:    colors.border,
			CornerRadius:   12,
		},
		Children: []core.Node{
			core.Text{
				Content: pluginPreviewInitial(preview),
				Style:   core.Style{Color: colors.subtle, FontSize: 24, FontWeight: core.FontWeightSemibold},
			},
		},
	}
}

// pluginPreviewInfoCard 展示 ID、当前/待装版本、实际来源与声明能力。
func pluginPreviewInfoCard(colors settingsTheme, preview install.Preview) core.Node {
	currentVersion := "未安装"
	if preview.Current != nil {
		currentVersion = preview.Current.Manifest.Version
	}
	rows := []core.Node{
		pluginPreviewInfoRow(colors, "插件 ID", preview.Manifest.ID, "plugin-preview-id"),
		pluginPreviewInfoRow(colors, "当前版本", currentVersion, "plugin-preview-current-version"),
		pluginPreviewInfoRow(colors, "待装版本", preview.Manifest.Version, "plugin-preview-version"),
		pluginPreviewInfoRow(colors, "来源", pluginPreviewSourceLabel(preview.Source), "plugin-preview-source"),
	}
	if preview.Current != nil {
		current := preview.Current.Manifest
		rows = append(rows, pluginPreviewInfoRow(colors, "当前能力",
			pluginPreviewCapabilitiesLabel(current.Capabilities), "plugin-preview-current-capabilities"))
		if added := pluginAddedCapabilities(current.Capabilities, preview.Manifest.Capabilities); len(added) > 0 {
			rows = append(rows, pluginPreviewInfoRow(colors, "新增能力",
				pluginPreviewCapabilitiesLabel(added), "plugin-preview-added-capabilities"))
		}
		if removed := pluginRemovedCapabilities(current.Capabilities, preview.Manifest.Capabilities); len(removed) > 0 {
			rows = append(rows, pluginPreviewInfoRow(colors, "移除能力",
				pluginPreviewCapabilitiesLabel(removed), "plugin-preview-removed-capabilities"))
		}
		if current.DataSchemaVersion != preview.Manifest.DataSchemaVersion {
			rows = append(rows, pluginPreviewInfoRow(colors, "数据版本",
				pluginPreviewDataSchemaLabel(current.DataSchemaVersion, preview.Manifest.DataSchemaVersion),
				"plugin-preview-data-schema"))
		}
	}
	rows = append(rows, pluginPreviewInfoRow(colors, "能力",
		pluginPreviewCapabilitiesLabel(preview.Manifest.Capabilities), "plugin-preview-capabilities"))
	if notice := pluginCapabilityNotice(preview.Manifest.Capabilities); notice != "" {
		rows = append(rows, core.Text{TestID: "plugin-preview-capability-notice", Content: notice,
			Style: core.Style{Color: colors.subtle, FontSize: 12}})
	}
	if len(preview.Manifest.Capabilities) > 0 {
		rows = append(rows, core.Text{Content: "请核对声明的能力。可在插件详情中查看和撤销授权。",
			Style: core.Style{Color: colors.subtle, FontSize: 12}})
	}

	return core.View{
		TestID: "plugin-preview-info",
		StyleFunc: func() core.Style {
			background := colors.background
			if current := colors.surfaceColors(); current.background == core.Transparent {
				background = current.card
			}
			return core.Style{Background: background}
		},
		Style: core.Style{
			Direction:    core.Column,
			Gap:          12,
			Padding:      core.All(16),
			Background:   colors.background,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		Children: rows,
	}
}

// pluginPreviewInfoRow 是信息卡中的一行：固定标签列 + 可换行的值。
func pluginPreviewInfoRow(colors settingsTheme, label, value, testID string) core.Node {
	return core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignStart, Gap: 12},
		Children: []core.Node{
			core.Text{
				Content: label,
				Style:   core.Style{Color: colors.subtle, FontSize: 12, Width: core.Pt(64)},
			},
			core.Text{
				TestID:  testID,
				Content: value,
				Style:   core.Style{Color: colors.text, FontSize: 13, FlexGrow: 1},
			},
		},
	}
}

// pluginPreviewAction 与提交阶段使用同一份迁移规则，预览本身不运行迁移入口。
func pluginPreviewAction(preview install.Preview) (action, effect string, blocked bool) {
	if preview.Current == nil {
		return "安装", "安装后默认启用，可在启动器中搜索。", false
	}
	if pluginPreviewSameVersion(preview) {
		return "更新", "已安装相同版本，无法重复安装。", true
	}
	plan, err := manifest.PlanMigration(preview.Current.Manifest, preview.Manifest)
	if err == manifest.ErrMigrationDowngrade {
		return "更新", "插件数据版本低于当前版本，无法更新。", true
	}
	if err != nil {
		return "更新", installflow.MessageMigrationRequired, true
	}
	effect = "更新后保持启用。"
	if !preview.Current.Enabled {
		effect = "更新后保持禁用。"
	}
	if plan.Required {
		effect += "确认后将关闭该插件的运行实例，并在数据副本上运行新版插件的迁移入口。"
	}
	return "更新", effect, false
}

// pluginRiskSummary 同时提供给弹层和辅助功能，来源只取宿主记录。
func pluginRiskSummary(preview install.Preview, effect string) string {
	source := "来源：" + pluginPreviewSourceLabel(preview.Source)
	version := "版本：" + preview.Manifest.Version
	permissions := "声明能力：" + pluginPreviewCapabilitiesLabel(preview.Manifest.Capabilities)
	if current := preview.Current; current != nil {
		version = "版本：" + current.Manifest.Version + " → " + preview.Manifest.Version
		if preview.SourceChanged {
			source = "来源已变更：" + pluginPreviewSourceLabel(current.Source) + " → " + pluginPreviewSourceLabel(preview.Source)
		}
		permissions = "未新增声明能力"
		if added := pluginAddedCapabilities(current.Manifest.Capabilities, preview.Manifest.Capabilities); len(added) > 0 {
			permissions = "新增能力：" + pluginPreviewCapabilitiesLabel(added)
		}
		if removed := pluginRemovedCapabilities(current.Manifest.Capabilities, preview.Manifest.Capabilities); len(removed) > 0 {
			if permissions == "未新增声明能力" {
				permissions = "移除能力：" + pluginPreviewCapabilitiesLabel(removed)
			} else {
				permissions += "；移除能力：" + pluginPreviewCapabilitiesLabel(removed)
			}
		}
	}
	lines := []string{version, source, permissions}
	if current := preview.Current; current != nil {
		added := pluginAddedCapabilities(current.Manifest.Capabilities, preview.Manifest.Capabilities)
		if slices.ContainsFunc(added, func(name string) bool { return !capability.NeedsConfirmation(name) }) {
			lines = append(lines, "确认更新即同意新增基础能力，已撤销的原有能力保持关闭。")
		}
		if slices.ContainsFunc(added, capability.NeedsConfirmation) {
			lines = append(lines, "新增敏感能力将在插件首次调用时重新确认。")
		}
	} else if len(preview.Manifest.Capabilities) > 0 {
		lines = append(lines, "确认安装即同意基础能力，敏感能力将在首次调用时单独确认。")
	}
	if current := preview.Current; current != nil && current.Manifest.DataSchemaVersion != preview.Manifest.DataSchemaVersion {
		lines = append(lines, "数据版本："+pluginPreviewDataSchemaLabel(current.Manifest.DataSchemaVersion, preview.Manifest.DataSchemaVersion))
	}
	if notice := pluginCapabilityNotice(preview.Manifest.Capabilities); notice != "" {
		lines = append(lines, notice)
	}
	lines = append(lines, effect, "发布者身份未经验证。仅在信任该插件及其来源时继续。")
	return strings.Join(lines, "\n")
}

// pluginRiskDialog 是覆盖右内容区的安装风险确认。
//
// 不设置 OnConfirm：Return 不会默认安装。只有右侧真实确认按钮才关闭弹层
// 并调用 Confirm；取消、遮罩和 Esc 只关闭本弹层，预览仍然保留。
func pluginRiskDialog(colors settingsTheme, plugins InstallViewOptions,
	preview install.Preview, revision uint64, action, effect string, riskOpen *core.Signal[bool],
) core.Node {
	warning := pluginRiskSummary(preview, effect)
	title := "确认" + action + "「" + pluginPreviewDisplayName(preview) + "」"

	return base.Dialog{
		Open: riskOpen.Get,
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				riskOpen.Set(false)
			}
		},
		TestID:                   "plugin-risk-dialog",
		BackdropTestID:           "plugin-risk-backdrop",
		Role:                     core.RoleAlertDialog,
		Label:                    title,
		AccessibilityDescription: warning,
		BackdropStyle:            core.Style{Background: core.RGBA(0x000000, 0.32)},
		// 右侧内容从 200 points 处开始；左侧同宽占位让弹层在右侧视口居中。
		LayerStyle: core.Style{Direction: core.Row},
		Before: []core.Node{
			core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}},
		},
		PopupStyle: core.Style{
			Direction:    core.Column,
			Width:        core.Pct(100),
			MaxWidth:     core.Pt(pluginSettingsDialogWidth),
			MaxHeight:    core.Pct(95),
			Padding:      core.All(20),
			Gap:          14,
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{
				Content:  title,
				MaxLines: 2,
				Style:    core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Scroll{
				Style: core.Style{Width: core.Pct(100), MaxHeight: core.Pt(240), MinHeight: core.Pt(0), FlexShrink: core.Shrink(1)},
				Children: []core.Node{core.Text{
					TestID: "plugin-risk-summary", Content: warning,
					Style: core.Style{Color: colors.subtle, FontSize: 13},
				}},
			},
			core.View{
				Style: core.Style{
					Direction:      core.Row,
					AlignItems:     core.AlignCenter,
					JustifyContent: core.JustifySpaceBetween,
					Gap:            12,
					Margin:         core.Edges{Top: 4},
				},
				Children: []core.Node{
					base.Button{
						TestID:    "plugin-risk-cancel",
						Style:     pluginSettingsSecondaryButtonStyle(colors),
						StyleFunc: colors.controlStyle,
						AutoFocus: true,
						OnPress: func(core.PressEvent) {
							riskOpen.Set(false)
						},
						Children: []core.Node{core.Text{Content: "取消"}},
					},
					base.Button{
						TestID: "plugin-risk-confirm",
						Style:  pluginSettingsDangerButtonStyle(colors),
						OnPress: func(core.PressEvent) {
							// 真实确认按钮才关闭弹层并提交会话。
							riskOpen.Set(false)
							if plugins.Confirm != nil {
								plugins.Confirm(revision)
							}
						},
						Children: []core.Node{core.Text{Content: "已知风险，继续" + action}},
					},
				},
			},
		},
	}
}

// pluginSettingsSecondaryButtonStyle 是次级按钮的基础、悬停、焦点与禁用层级。
// 禁用用文字和边框表达，不以整控件 Opacity 降低文字、焦点或危险状态的可读性。
func pluginSettingsSecondaryButtonStyle(colors settingsTheme) core.Style {
	return core.Style{
		Height:         core.Pt(34),
		Direction:      core.Row,
		AlignItems:     core.AlignCenter,
		JustifyContent: core.JustifyCenter,
		Padding:        core.Symmetric(0, 14),
		CornerRadius:   6,
		Background:     colors.control,
		BorderWidth:    1,
		BorderColor:    colors.border,
		Color:          colors.text,
		FontSize:       13,
		Hover:          &core.Style{Background: colors.hover},
		Pressed:        &core.Style{Background: colors.selected},
		FocusVisible:   &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
		Disabled: &core.Style{
			Color:       colors.subtle,
			Background:  colors.control,
			BorderColor: colors.border,
		},
	}
}

// pluginSettingsPrimaryButtonStyle 是主要动作按钮的层级。
func pluginSettingsPrimaryButtonStyle(colors settingsTheme) core.Style {
	return core.Style{
		Height:         core.Pt(36),
		Direction:      core.Row,
		AlignItems:     core.AlignCenter,
		JustifyContent: core.JustifyCenter,
		Padding:        core.Symmetric(0, 16),
		CornerRadius:   6,
		Background:     colors.text,
		Color:          colors.background,
		FontSize:       13,
		FontWeight:     core.FontWeightSemibold,
		Hover:          &core.Style{Background: colors.subtle},
		Pressed:        &core.Style{Background: colors.subtle},
		FocusVisible:   &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2},
		Disabled: &core.Style{
			Background: colors.border,
			Color:      colors.subtle,
		},
	}
}

// pluginSettingsDangerButtonStyle 是风险确认按钮的危险层级。
func pluginSettingsDangerButtonStyle(colors settingsTheme) core.Style {
	style := pluginSettingsPrimaryButtonStyle(colors)
	style.Background = colors.danger
	style.Color = colors.background
	// 重要/危险动作保留实色；只向更高对比度的方向改变底色，不淡化文字和焦点。
	overlay := core.RGB(0x000000)
	if colors.background.Dark() {
		overlay = core.RGB(0xFFFFFF)
	}
	style.Hover = &core.Style{Background: overlay.Faded(0.10).Over(colors.danger)}
	style.Pressed = &core.Style{Background: overlay.Faded(0.20).Over(colors.danger)}
	style.FocusVisible = &core.Style{OutlineWidth: 2, OutlineColor: colors.danger, OutlineOffset: 2}

	return style
}

// pluginPreviewSameVersion 报告待装版本是否与当前记录相同。
//
// 清单版本由安装预检校验为语义化版本；有效时按 semver 比较，避免构建
// 元数据差异被误判为可重复安装。
func pluginPreviewSameVersion(preview install.Preview) bool {
	if preview.Current == nil {
		return false
	}
	current := preview.Current.Manifest.Version
	incoming := preview.Manifest.Version
	if current == incoming {
		return true
	}
	// 安装清单保存不带 v 前缀的语义化版本；x/mod/semver 需要显式前缀。
	if semver.IsValid("v"+current) && semver.IsValid("v"+incoming) {
		return semver.Compare("v"+current, "v"+incoming) == 0
	}

	return false
}

// pluginPreviewSourceLabel 显示受检来源标识，不暴露本地路径或远程 URL。
func pluginPreviewSourceLabel(source catalog.Source) string {
	name := strings.TrimSpace(source.Name)
	switch source.Kind {
	case catalog.SourceOfficial:
		if name == "" {
			return "官方目录"
		}
		return "官方目录 · " + name
	case catalog.SourceThirdParty:
		if name == "" {
			return "第三方 · 未验证"
		}
		return "第三方 · 未验证 · " + name
	default:
		if name == "" {
			return "本地文件"
		}
		return "本地文件 · " + name
	}
}

// 市场安装记录保存实际 Release 仓库。仅展示其所有者，不从本地文件名或插件 ID 推断身份。
func pluginPublisherLabel(source catalog.Source) string {
	if (source.Kind == catalog.SourceOfficial || source.Kind == catalog.SourceThirdParty) && catalog.ValidateSource(source) == nil {
		owner, _, _ := strings.Cut(source.Name, "/")
		return "@" + owner + "（仓库所有者，未验证）"
	}
	return "未知"
}

// pluginCapabilityNotice 按清单披露能力范围，不推断插件实际使用了什么权限。
func pluginCapabilityNotice(declared []string) string {
	var notes []string
	if slices.Contains(declared, capability.ClipboardRead) || slices.Contains(declared, capability.ClipboardWrite) {
		notes = append(notes, "NSGo 0.5.0 将剪贴板读写作为一项运行时权限；插件需同时声明并授权读取和写入，才可使用剪贴板 API。")
	}
	if slices.Contains(declared, capability.Network) {
		notes = append(notes, "插件声明会访问网络。宿主不代理网络请求，关闭授权也无法保证阻止插件联网。")
	}
	if slices.Contains(declared, capability.FilesystemRead) || slices.Contains(declared, capability.FilesystemWrite) {
		notes = append(notes, "文件权限按声明允许读取或写入当前用户可访问的普通文件，范围不限于手动选择的文件。")
	}
	if slices.Contains(declared, capability.Resource) {
		notes = append(notes, "包内资源权限只允许读取插件自身当前已安装版本中的资源，不访问用户指定文件。")
	}
	if slices.Contains(declared, capability.ProcessLaunch) || slices.Contains(declared, capability.ProcessQuery) {
		notes = append(notes, "随包辅助程序以当前用户权限运行。撤销插件授权无法收回辅助程序已取得的系统权限。")
	}
	if slices.Contains(declared, capability.BackgroundRunning) {
		notes = append(notes, "内嵌页面隐藏后可继续运行定时任务，恢复期结束时仍会关闭。")
	}
	return strings.Join(notes, "\n")
}

// pluginCapabilityLabel 返回已知能力的中文展示名；未知名称原样返回，
// 避免协议扩展的能力在设置界面中被隐藏或误标。
func pluginCapabilityLabel(name string) string {
	switch name {
	case capability.Storage:
		return "持久化存储"
	case capability.Resource:
		return "读取包内资源"
	case capability.Network:
		return "访问网络"
	case capability.OpenURL:
		return "打开系统链接"
	case capability.ClipboardRead:
		return "读取剪贴板"
	case capability.ClipboardWrite:
		return "写入剪贴板"
	case capability.FilesystemRead:
		return "读取文件"
	case capability.FilesystemWrite:
		return "写入文件"
	case capability.WindowCreateManage:
		return "创建和管理子窗口"
	case capability.ProcessLaunch:
		return "启动辅助程序"
	case capability.ProcessQuery:
		return "查询辅助程序（含主搜索联想）"
	case capability.BackgroundRunning:
		return "隐藏期间后台运行"
	default:
		return name
	}
}

// pluginPreviewCapabilitiesLabel 把声明能力转换为展示文本；空集合必须
// 写成“未声明能力”，不能暗示已经授权。
func pluginPreviewCapabilitiesLabel(capabilities []string) string {
	cleaned := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		if value := strings.TrimSpace(capability); value != "" {
			cleaned = append(cleaned, pluginCapabilityLabel(value))
		}
	}
	if len(cleaned) == 0 {
		return "未声明能力"
	}

	return strings.Join(cleaned, "、")
}

// pluginAddedCapabilities 返回待装版本新增、当前版本未声明的能力，
// 保留待装清单顺序并忽略空白项；用于更新前提示需要重新确认的权限。
func pluginAddedCapabilities(current, next []string) []string {
	existing := make(map[string]struct{}, len(current))
	for _, capability := range current {
		if value := strings.TrimSpace(capability); value != "" {
			existing[value] = struct{}{}
		}
	}
	added := make([]string, 0, len(next))
	for _, capability := range next {
		value := strings.TrimSpace(capability)
		if value == "" {
			continue
		}
		if _, ok := existing[value]; ok {
			continue
		}
		existing[value] = struct{}{}
		added = append(added, value)
	}

	return added
}

// pluginRemovedCapabilities 返回更新后不再声明的能力，保留当前清单顺序。
func pluginRemovedCapabilities(current, next []string) []string {
	declared := make(map[string]struct{}, len(next))
	for _, capability := range next {
		value := strings.TrimSpace(capability)
		if value != "" {
			declared[value] = struct{}{}
		}
	}
	removed := make([]string, 0, len(current))
	for _, capability := range current {
		value := strings.TrimSpace(capability)
		if value == "" || slices.Contains(removed, value) {
			continue
		}
		if _, ok := declared[value]; !ok {
			removed = append(removed, value)
		}
	}

	return removed
}

// pluginPreviewDataSchemaLabel 用统一格式披露更新前后的数据 schema 版本。
func pluginPreviewDataSchemaLabel(current, next uint32) string {
	return strconv.FormatUint(uint64(current), 10) + " → " + strconv.FormatUint(uint64(next), 10)
}

// pluginPreviewDisplayName 返回展示名称；清单没有名称时退回技术 ID。
func pluginPreviewDisplayName(preview install.Preview) string {
	if name := strings.TrimSpace(preview.Manifest.Name); name != "" {
		return name
	}
	return preview.Manifest.ID
}

// pluginPreviewInitial 取名称的首个字符作为中性占位标记。
func pluginPreviewInitial(preview install.Preview) string {
	for _, char := range pluginPreviewDisplayName(preview) {
		return string(char)
	}

	return "?"
}
