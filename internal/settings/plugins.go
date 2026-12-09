package settings

import (
	"strconv"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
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
	riskOpen *core.Signal[bool], detail *pluginDetailState, market *marketPageState,
	filter *core.Signal[string],
) core.Node {
	available := settings.Plugins.State != nil
	var state installflow.State
	if available {
		state = settings.Plugins.State()
	}

	// 市场页覆盖右侧内容区；安装预览或忙碌阶段仍回到原有进度页。
	if settings.Market.State != nil && market.open.Get() && pluginDetailVisible(state) {
		return pluginMarketView(settings, state, colors, market)
	}

	// 详情覆盖右侧内容区；状态写入或恢复提示不会把当前详情替换成安装进度页。
	if record, ok := detail.record(state); ok && pluginDetailVisible(state) {
		return pluginSettingsDetailView(settings.Plugins, state, colors, record, detail)
	}

	parts := []core.Node{pluginSettingsHeader(window, settings, state, colors, available, market)}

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
	if settings.Market.State != nil && !market.open.Get() && pluginDetailVisible(state) {
		if updates := pluginMarketUpdateCount(state.Records, settings.Market.State().Entries); updates > 0 {
			parts = append(parts, pluginMarketUpdatesView(settings, colors, updates, market))
		}
	}

	switch {
	case state.RecoveryRequired:
		// 恢复状态优先于任何操作，停止安装并保留证据。
		parts = append(parts, pluginSettingsRecoveryView(colors))
	case state.Phase == installflow.Unavailable:
		parts = append(parts, pluginSettingsUnavailableView(colors, state.Message))
	case state.Busy():
		parts = append(parts, pluginSettingsBusyView(colors, settings.Plugins, state))
	case state.Phase == installflow.Previewing && state.Preview != nil:
		preview := state.Preview.Clone()
		parts = append(parts, pluginPreviewBody(window, settings.Plugins, colors, preview, riskOpen))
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

	return pluginSettingsRoot(parts...)
}

// pluginSettingsRoot 是插件页的纵向容器；各区块自行处理左右内边距，
// 预览区块才能保持 480 points 的最大内容宽度。
func pluginSettingsRoot(children ...core.Node) core.Node {
	return core.View{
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
	colors settingsTheme, available bool, market *marketPageState,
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
			state.RecoveryRequired || state.Phase == installflow.Unavailable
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
		children = append(children, pluginSettingsImportMenu(window, settings, state, colors, market))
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

// pluginSettingsImportMenu 提供“更多 → 导入本地插件”。
//
// base.Menu 没有禁用字段；忙碌、已有预览或需要恢复时退化为禁用的只读
// 按钮，避免出现看起来可用却不会导入的菜单。
func pluginSettingsImportMenu(window *core.Scope, settings Options,
	state installflow.State, colors settingsTheme, market *marketPageState,
) core.Node {
	plugins := settings.Plugins
	importAllowed := plugins.Import != nil && !state.Busy() && state.Preview == nil &&
		!state.RecoveryRequired && state.Phase != installflow.Unavailable &&
		state.Phase != installflow.CleanupFailed
	if !importAllowed {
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
		Children: pluginSettingsMoreItems(window, settings, colors, market),
	}
}

// pluginSettingsMoreItems 组合“更多”菜单；市场未接线时不显示市场入口。
func pluginSettingsMoreItems(window *core.Scope, settings Options, colors settingsTheme,
	market *marketPageState,
) []core.Node {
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
	if settings.Market.State != nil {
		items = append(items, base.MenuItem{
			TestID:    "plugin-market-open",
			Style:     pluginSettingsMenuItemStyle(colors),
			StyleFunc: colors.itemStyle,
			OnSelect:  func() { openPluginMarket(settings, market) },
			Children:  []core.Node{core.Text{Content: "插件市场"}},
		})
	}

	return items
}

// openPluginMarket 打开市场页并请求宿主刷新目录；重复点击不会重建页面。
func openPluginMarket(settings Options, market *marketPageState) {
	if settings.Market.State == nil || market == nil || market.open == nil {
		return
	}
	market.open.Set(true)
	if settings.Market.Refresh != nil {
		settings.Market.Refresh()
	}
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
		return "请确认本地插件包信息"
	case installflow.Closed:
		return "安装会话已关闭"
	case installflow.Idle:
		// 空闲态也给出稳定状态，供列表页确认当前真实记录数量。
		if len(state.Records) == 0 {
			return "尚未安装本地插件"
		}
		return "已安装 " + strconv.Itoa(len(state.Records)) + " 个本地插件"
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

// pluginSettingsQuery 返回当前标题栏搜索词（小写）；未接线时为空。
func pluginSettingsQuery(settings Options) string {
	if settings.TitleSearch == nil {
		return ""
	}

	return strings.ToLower(settings.TitleSearch.Query())
}

// pluginSettingsMatchRecords 按名称或插件 ID 过滤记录，保持原列表顺序。
func pluginSettingsMatchRecords(records []catalog.Record, query string) []catalog.Record {
	if query == "" {
		return records
	}
	matched := make([]catalog.Record, 0, len(records))
	for _, record := range records {
		name := strings.ToLower(record.Manifest.Name)
		id := strings.ToLower(record.Manifest.ID)
		if strings.Contains(name, query) || strings.Contains(id, query) {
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

// pluginSettingsRecordsView 展示真实安装记录；点击进入详情，更新动作留在列表行。
func pluginSettingsRecordsView(settings Options, colors settingsTheme, records []catalog.Record,
	detail *pluginDetailState, updates map[string]market.Entry, updatesOnly, searching bool,
) core.Node {
	children := []core.Node{}
	if len(records) == 0 {
		message := "使用右上角“更多”菜单导入 .nspp 本地插件包。"
		if searching {
			message = "没有匹配的插件。"
		} else if updatesOnly {
			message = "所有已安装插件都是最新的。"
		}
		children = append(children, core.Text{
			Content: message,
			Style:   core.Style{Color: colors.subtle, FontSize: 13},
		})
	} else {
		for _, record := range records {
			update, hasUpdate := updates[record.Manifest.ID]
			children = append(children, pluginSettingsRecordRow(settings, colors, record, detail, update, hasUpdate))
		}
	}

	return core.View{
		TestID: "plugin-list",
		Style: core.Style{
			Direction: core.Column,
			Gap:       10,
			Padding:   core.Edges{Right: 32, Bottom: 32, Left: 32},
		},
		Children: children,
	}
}

// pluginSettingsRecordRow 沿用 ZTools 的可点击插件列表行，展示静态信息和启用状态。
// 有更新时在图标上显示红点，并提供不进入详情的更新快捷入口。
func pluginSettingsRecordRow(settings Options, colors settingsTheme, record catalog.Record,
	detail *pluginDetailState, update market.Entry, hasUpdate bool,
) core.Node {
	name := strings.TrimSpace(record.Manifest.Name)
	if name == "" {
		name = record.Manifest.ID
	}
	tile := marketCategoryStyle{name: "其他工具", glyph: firstTextRune(name), color: core.RGB(0x6B7280)}
	if hasUpdate {
		tile = pluginMarketCategoryStyle(pluginMarketCategory(update))
	}
	iconChildren := []core.Node{pluginMarketIconTile(tile, 40, 16)}
	if hasUpdate {
		iconChildren = append(iconChildren, core.View{
			TestID: "plugin-record-update-dot-" + record.Manifest.ID,
			Style: core.Style{
				Position: core.Absolute, Top: core.Pt(0), Right: core.Pt(0),
				Width: core.Pt(8), Height: core.Pt(8), CornerRadius: 4,
				Background: core.RGB(0xE5484D),
			},
		})
	}
	rowChildren := []core.Node{
		core.View{
			Style: core.Style{
				Width: core.Pt(40), Height: core.Pt(40),
				Position: core.Relative, FlexShrink: core.NoShrink,
			},
			Children: iconChildren,
		},
		core.View{
			Style: core.Style{Direction: core.Column, Gap: 4, FlexGrow: 1, FlexShrink: core.Shrink(1)},
			Children: []core.Node{
				core.View{
					Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8},
					Children: []core.Node{
						core.Text{
							Content: name, MaxLines: 1,
							Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold},
						},
						core.Text{
							Content: record.Manifest.Version,
							Style:   core.Style{Color: colors.subtle, FontSize: 12},
						},
					},
				},
				core.Text{
					Content: record.Manifest.ID, MaxLines: 1,
					Style: core.Style{Color: colors.subtle, FontSize: 12},
				},
				core.Text{
					Content: pluginPreviewSourceLabel(record.Source),
					Style:   core.Style{Color: colors.subtle, FontSize: 12},
				},
			},
		},
	}
	if hasUpdate {
		rowChildren = append(rowChildren, base.Button{
			TestID: "plugin-record-update-" + record.Manifest.ID,
			Label:  "更新 " + name,
			StyleFunc: func() core.Style {
				current := colors.surfaceColors()

				return core.Style{
					Background: current.control,
					Hover:      &core.Style{Background: current.hover},
				}
			},
			Style: core.Style{
				Width: core.Pt(30), Height: core.Pt(30), FlexShrink: core.NoShrink,
				Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
				CornerRadius: 15, BorderWidth: 1, BorderColor: colors.border,
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text},
			},
			OnPress: func(core.PressEvent) {
				if settings.Market.Install != nil {
					settings.Market.Install(update.Clone())
				}
			},
			Children: []core.Node{core.Text{Content: "↑", Style: core.Style{Color: colors.text, FontSize: 15}}},
		})
	}
	rowChildren = append(rowChildren, core.View{
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.surfaceColors().control}
		},
		Style: core.Style{
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Padding:      core.Symmetric(2, 8),
			Background:   colors.control,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 10,
		},
		Children: []core.Node{
			core.Text{
				TestID: "plugin-record-status-" + record.Manifest.ID,
				// 只有安装记录状态；面板内是否正在运行由运行会话单独决定。
				Content: pluginEnabledLabel(record.Enabled),
				Style:   core.Style{Color: colors.subtle, FontSize: 11},
			},
		},
	})

	return base.Button{
		TestID: "plugin-record-" + record.Manifest.ID,
		Label:  "查看插件详情：" + name,
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			return core.Style{
				Background: current.card,
				Hover:      &core.Style{Background: current.hover},
				Pressed:    &core.Style{Background: current.selected},
			}
		},
		OnPress: func(core.PressEvent) {
			detail.open(record.Manifest.ID)
		},
		Style: core.Style{
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Gap:          12,
			Padding:      core.All(14),
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 8,
			Hover:        &core.Style{Background: colors.hover},
			FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
		},
		Children: rowChildren,
	}
}

// firstTextRune 返回文本的第一个字符，用作占位图标。
func firstTextRune(text string) string {
	for _, char := range text {
		return string(char)
	}

	return "?"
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
	note := "安装已完成，新装插件默认启用并可在搜索中使用；更新保留原启用状态。安装过程不会运行插件，也不会授予任何能力。"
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

// pluginPreviewBody 绘制本地插件预览、安装入口和风险确认弹层。
func pluginPreviewBody(window *core.Scope, plugins InstallViewOptions, colors settingsTheme,
	preview install.Preview, riskOpen *core.Signal[bool],
) core.Node {
	sameVersion := pluginPreviewSameVersion(preview)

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
	if sameVersion {
		children = append(children, core.Text{
			TestID:  "plugin-preview-same-version",
			Content: "已安装相同版本，无法重复安装。",
			Style:   core.Style{Color: colors.danger, FontSize: 12},
		})
	}
	children = append(children, core.Text{
		Content: "新装插件默认启用并可在搜索中使用；更新保留原启用状态。安装过程不会运行插件，也不会授予任何能力。",
		Style:   core.Style{Color: colors.subtle, FontSize: 12},
	})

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
			Disabled: func() bool { return sameVersion },
			OnPress: func(core.PressEvent) {
				// 只打开风险确认，不在这里调用 Confirm。
				riskOpen.Set(true)
			},
			Children: []core.Node{core.Text{Content: "安装"}},
		},
	}
	children = append(children, core.View{
		Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12},
		Children: actions,
	})
	children = append(children, pluginRiskDialog(colors, plugins, preview, riskOpen))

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

// pluginPreviewInfoCard 展示 ID、当前/待装版本、实际本地来源与声明能力。
func pluginPreviewInfoCard(colors settingsTheme, preview install.Preview) core.Node {
	currentVersion := "未安装"
	if preview.Current != nil {
		currentVersion = preview.Current.Manifest.Version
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
		Children: []core.Node{
			pluginPreviewInfoRow(colors, "插件 ID", preview.Manifest.ID, "plugin-preview-id"),
			pluginPreviewInfoRow(colors, "当前版本", currentVersion, "plugin-preview-current-version"),
			pluginPreviewInfoRow(colors, "待装版本", preview.Manifest.Version, "plugin-preview-version"),
			pluginPreviewInfoRow(colors, "来源", pluginPreviewSourceLabel(preview.Source), "plugin-preview-source"),
			pluginPreviewInfoRow(colors, "能力", pluginPreviewCapabilitiesLabel(preview.Manifest.Capabilities), "plugin-preview-capabilities"),
			core.Text{
				Content: "声明能力不代表已授权；本轮不会授予任何能力。",
				Style:   core.Style{Color: colors.subtle, FontSize: 12},
			},
		},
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

// pluginRiskDialog 是覆盖右内容区的本地安装风险确认。
//
// 不设置 OnConfirm：Return 不会默认安装。只有右侧真实确认按钮才关闭弹层
// 并调用 Confirm；取消、遮罩和 Esc 只关闭本弹层，预览仍然保留。
func pluginRiskDialog(colors settingsTheme, plugins InstallViewOptions,
	preview install.Preview, riskOpen *core.Signal[bool],
) core.Node {
	warning := "仅当你信任这个本地插件包时才继续。来源未认证：不能根据文件名或清单确认发布者身份。" +
		"本次安装不会运行插件，也不会授予任何能力；安装后默认启用并可在搜索中使用。"
	title := "确认安装「" + pluginPreviewDisplayName(preview) + "」"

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
		Label:                    "确认安装本地插件",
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
				Content: title,
				Style:   core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				Content: "仅当你信任这个本地插件包时才继续。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			core.Text{
				Content: "来源未认证：不能根据文件名、清单或图标确认发布者身份。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			core.Text{
				Content: "本次安装不会运行插件，也不会授予任何能力；安装后默认启用并可在搜索中使用。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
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
								plugins.Confirm()
							}
						},
						Children: []core.Node{core.Text{Content: "已知风险，继续安装"}},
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

// pluginPreviewSourceLabel 只显示本地来源与包文件名，不暴露完整路径。
func pluginPreviewSourceLabel(source catalog.Source) string {
	name := strings.TrimSpace(source.Name)
	if name == "" {
		return "本地文件"
	}

	return "本地文件 · " + name
}

// pluginPreviewCapabilitiesLabel 把声明能力转换为展示文本；空集合必须
// 写成“未声明能力”，不能暗示已经授权。
func pluginPreviewCapabilitiesLabel(capabilities []string) string {
	cleaned := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		if value := strings.TrimSpace(capability); value != "" {
			cleaned = append(cleaned, value)
		}
	}
	if len(cleaned) == 0 {
		return "未声明能力"
	}

	return strings.Join(cleaned, "、")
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
