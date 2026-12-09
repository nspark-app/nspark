package settings

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

const (
	// marketGridLimit 是探索发现与最新发布每栏最多展示的条目数。
	marketGridLimit = 6
	// marketCardPercent 是两列卡片在可用宽度中的占比，剩余空间留给列间距。
	marketCardPercent = 48.5
)

// marketCategoryStyle 描述一个目录分类的展示名称、说明和色块。
// 图标使用分类首字，不复制参考产品的图标素材。
type marketCategoryStyle struct {
	name    string
	summary string
	glyph   string
	color   core.Color
}

// marketCategoryStyles 与截图中的分类顺序一致；未知分类归入“其他工具”。
var marketCategoryStyles = []marketCategoryStyle{
	{name: "效率工具", summary: "提升工作学习效率", glyph: "效", color: core.RGB(0xF5A623)},
	{name: "开发工具", summary: "面向开发者的专业工具", glyph: "开", color: core.RGB(0x3B82F6)},
	{name: "系统工具", summary: "系统级实用工具", glyph: "系", color: core.RGB(0x6B7280)},
	{name: "图像媒体", summary: "图片与音视频处理", glyph: "图", color: core.RGB(0xA855F7)},
	{name: "文本处理", summary: "文本编辑与格式化工具", glyph: "文", color: core.RGB(0x22C55E)},
	{name: "游戏娱乐", summary: "休闲娱乐小游戏", glyph: "游", color: core.RGB(0xEF4444)},
	{name: "网络工具", summary: "网络相关实用工具", glyph: "网", color: core.RGB(0x06B6D4)},
	{name: "其他工具", summary: "各类实用小工具集合", glyph: "其", color: core.RGB(0xF97316)},
}

// pluginMarketView 绘制官方市场页；分类、换一批与返回都属于页面状态。
func pluginMarketView(settings Options, state installflow.State, colors settingsTheme,
	page *marketPageState,
) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		cx.OnBackPress(func() bool {
			page.open.Set(false)

			return true
		})

		return pluginMarketBody(settings, state, colors, settings.Market.State().Clone(), page)
	})
}

// pluginMarketBody 是市场页正文：分类、排行榜、探索发现与最新发布。
func pluginMarketBody(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, page *marketPageState,
) core.Node {
	parts := []core.Node{pluginMarketHeader(settings, colors, snapshot, page)}
	if snapshot.Loading {
		parts = append(parts, pluginMarketStatusView(colors, "正在获取插件目录…", false))
	}
	if snapshot.Error != "" {
		parts = append(parts, pluginMarketStatusView(colors, snapshot.Error, true))
	}
	if snapshot.FetchedAt != "" {
		status := "目录更新于 " + marketFetchedLabel(snapshot.FetchedAt)
		if snapshot.Cached {
			status += "（来自缓存，可能不是最新）"
		}
		parts = append(parts, pluginMarketStatusView(colors, status, false))
	}

	if len(snapshot.Entries) == 0 {
		if !snapshot.Loading && snapshot.Error == "" {
			parts = append(parts, pluginMarketStatusView(colors, "目录中没有可用插件", false))
		}

		return pluginMarketRoot(parts...)
	}

	if query := pluginSettingsQuery(settings); query != "" {
		matched := pluginMarketMatchEntries(snapshot.Entries, query)
		if len(matched) == 0 {
			parts = append(parts, pluginMarketStatusView(colors, "没有匹配的插件", false))

			return pluginMarketRoot(parts...)
		}
		parts = append(parts,
			pluginMarketSectionHeader(colors, fmt.Sprintf("搜索结果（%d）", len(matched)), nil),
			pluginMarketGrid(settings, state, colors, snapshot, "search", pluginMarketSorted(matched), 0),
		)

		return pluginMarketRoot(parts...)
	}

	category := page.category.Get()
	if category == "" {
		parts = append(parts, pluginMarketCategorySection(colors, snapshot.Entries, page))
		parts = append(parts, pluginMarketRankingSection(colors, snapshot.Entries))
		latest := pluginMarketSorted(snapshot.Entries)
		parts = append(parts,
			pluginMarketSectionHeader(colors, "探索发现", pluginMarketShuffleButton(colors, page)),
			pluginMarketGrid(settings, state, colors, snapshot, "explore", pluginMarketRotated(latest, page.seed.Get()), marketGridLimit),
			pluginMarketSectionHeader(colors, "最新发布", nil),
			pluginMarketGrid(settings, state, colors, snapshot, "latest", latest, marketGridLimit),
		)
	} else {
		filtered := pluginMarketCategoryEntries(snapshot.Entries, category)
		parts = append(parts, pluginMarketCategoryFilterHeader(colors, category, len(filtered), page))
		parts = append(parts, pluginMarketGrid(settings, state, colors, snapshot, "category", pluginMarketSorted(filtered), 0))
	}

	return pluginMarketRoot(parts...)
}

// pluginMarketRoot 是市场页纵向容器；各区块自行处理左右边距。
func pluginMarketRoot(children ...core.Node) core.Node {
	return core.View{
		TestID: "plugin-market",
		Style: core.Style{
			Direction: core.Column,
			Width:     core.Pct(100),
			Gap:       12,
			Padding:   core.Edges{Bottom: 24},
		},
		Children: children,
	}
}

// pluginMarketHeader 绘制返回、标题与刷新；ZTools 的搜索位于外壳标题栏，
// 本页暂以列表筛选按钮之外的固定操作保持入口清晰。
func pluginMarketHeader(settings Options, colors settingsTheme, snapshot MarketState,
	page *marketPageState,
) core.Node {
	return core.View{
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			Height: core.Pt(44), Padding: core.Symmetric(0, 10),
			Borders: core.Edges{Bottom: 1}, BorderColor: colors.border,
		},
		Children: []core.Node{
			base.Button{
				TestID: "plugin-market-back", Label: "返回插件列表",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				OnPress:   func(core.PressEvent) { page.open.Set(false) },
				Children:  []core.Node{core.Text{Content: "‹"}},
			},
			core.Text{Content: "插件市场", Style: core.Style{Color: colors.subtle, FontSize: 14}},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{
				TestID: "plugin-market-refresh", Label: "刷新插件市场",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				Disabled:  func() bool { return snapshot.Loading },
				OnPress: func(core.PressEvent) {
					if settings.Market.Refresh != nil {
						settings.Market.Refresh()
					}
				},
				Children: []core.Node{core.Text{Content: "刷新"}},
			},
		},
	}
}

// pluginMarketStatusView 是市场页的状态行；错误使用危险色。
func pluginMarketStatusView(colors settingsTheme, text string, danger bool) core.Node {
	color := colors.subtle
	if danger {
		color = colors.danger
	}

	return core.View{
		Role:  core.RoleStatus,
		Style: core.Style{Direction: core.Row, Padding: core.Edges{Right: 32, Left: 32}},
		Children: []core.Node{
			core.Text{Content: text, Style: core.Style{Color: color, FontSize: 12}},
		},
	}
}

// pluginMarketSectionHeader 绘制分区标题与右侧操作。
func pluginMarketSectionHeader(colors settingsTheme, title string, extra core.Node) core.Node {
	children := []core.Node{
		core.Text{Content: title, Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
		core.View{Style: core.Style{FlexGrow: 1}},
	}
	if extra != nil {
		children = append(children, extra)
	}

	return core.View{
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: children,
	}
}

// pluginMarketShuffleButton 轮换探索发现的条目。
func pluginMarketShuffleButton(colors settingsTheme, page *marketPageState) core.Node {
	return base.Button{
		TestID: "plugin-market-shuffle", Label: "换一批",
		Style:     pluginSettingsSecondaryButtonStyle(colors),
		StyleFunc: colors.controlStyle,
		OnPress: func(core.PressEvent) {
			page.seed.Set(page.seed.Get() + 1)
		},
		Children: []core.Node{core.Text{Content: "换一批"}},
	}
}

// pluginMarketCategorySection 展示分类卡片与条目数量。
func pluginMarketCategorySection(colors settingsTheme, entries []market.Entry,
	page *marketPageState,
) core.Node {
	counts := make(map[string]int, len(marketCategoryStyles))
	for _, entry := range entries {
		counts[pluginMarketCategory(entry)]++
	}
	selected := page.category.Get()
	cards := make([]core.Node, 0, len(marketCategoryStyles))
	for _, style := range marketCategoryStyles {
		cards = append(cards, pluginMarketCategoryCard(colors, style, counts[style.name], selected == style.name, page))
	}

	return core.View{
		Style: core.Style{
			Direction: core.Column, Gap: 10,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: []core.Node{
			pluginMarketSectionHeader(colors, "插件分类", nil),
			core.View{Style: core.Style{Direction: core.Row, Wrap: core.Wrap, ColumnGap: 12, RowGap: 12}, Children: cards},
		},
	}
}

// pluginMarketCategoryCard 是可点击的分类入口；再次点击已选分类返回全部。
func pluginMarketCategoryCard(colors settingsTheme, style marketCategoryStyle, count int,
	selected bool, page *marketPageState,
) core.Node {
	return core.View{
		TestID: "plugin-market-category-" + style.name,
		Role:   core.RoleButton,
		Label:  "插件分类：" + style.name,
		OnPress: func(core.PressEvent) {
			if page.category.Get() == style.name {
				page.category.Set("")

				return
			}
			page.category.Set(style.name)
		},
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			border := colors.border
			if selected {
				border = colors.text
			}

			return core.Style{
				Background:   current.card,
				BorderColor:  border,
				Hover:        &core.Style{Background: current.hover},
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
			}
		},
		Style: core.Style{
			Width: core.Pct(marketCardPercent), Direction: core.Row, AlignItems: core.AlignCenter,
			Gap: 10, Padding: core.All(10), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
		},
		Children: []core.Node{
			pluginMarketIconTile(style, 32, 13),
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 1, FlexGrow: 1, FlexShrink: core.Shrink(1)},
				Children: []core.Node{
					core.Text{Content: style.name, MaxLines: 1,
						Style: core.Style{Color: colors.text, FontSize: 13, FontWeight: core.FontWeightSemibold}},
					core.Text{Content: style.summary, MaxLines: 1,
						Style: core.Style{Color: colors.subtle, FontSize: 11}},
				},
			},
			core.Text{Content: fmt.Sprintf("%d", count), Style: core.Style{Color: colors.subtle, FontSize: 11}},
			core.Text{Content: "›", Style: core.Style{Color: colors.subtle, FontSize: 12}},
		},
	}
}

// pluginMarketRankingSection 展示全量条目与最近更新时间；没有虚构下载量。
func pluginMarketRankingSection(colors settingsTheme, entries []market.Entry) core.Node {
	latest := "暂无更新记录"
	if newest := pluginMarketLatest(entries); !newest.IsZero() {
		latest = "最近更新 " + newest.Local().Format("2006-01-02")
	}
	return core.View{
		Style: core.Style{
			Direction: core.Column, Gap: 10,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: []core.Node{
			pluginMarketSectionHeader(colors, "排行榜", nil),
			core.View{Style: core.Style{Direction: core.Row, ColumnGap: 12}, Children: []core.Node{
				pluginMarketRankingCard(colors, "全部插件", fmt.Sprintf("%d 个目录条目", len(entries)), "目", core.RGB(0xF5A623)),
				pluginMarketRankingCard(colors, "最近更新", latest, "新", core.RGB(0x14B8A6)),
			}},
		},
	}
}

// pluginMarketRankingCard 是静态概览卡，不绘制没有数据支撑的排名入口。
func pluginMarketRankingCard(colors settingsTheme, title, summary, glyph string, color core.Color) core.Node {
	return core.View{
		Style: core.Style{
			Width: core.Pct(marketCardPercent), Direction: core.Row, AlignItems: core.AlignCenter,
			Gap: 10, Padding: core.All(12), Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{
			pluginMarketIconTile(marketCategoryStyle{glyph: glyph, color: color}, 32, 13),
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 1, FlexGrow: 1, FlexShrink: core.Shrink(1)},
				Children: []core.Node{
					core.Text{Content: title, MaxLines: 1,
						Style: core.Style{Color: colors.text, FontSize: 13, FontWeight: core.FontWeightSemibold}},
					core.Text{Content: summary, MaxLines: 1,
						Style: core.Style{Color: colors.subtle, FontSize: 11}},
				},
			},
		},
	}
}

// pluginMarketCategoryFilterHeader 显示当前分类与返回全部入口。
func pluginMarketCategoryFilterHeader(colors settingsTheme, category string, count int,
	page *marketPageState,
) core.Node {
	return core.View{
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: []core.Node{
			core.Text{Content: "分类：" + category,
				Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: fmt.Sprintf("%d 个插件", count), Style: core.Style{Color: colors.subtle, FontSize: 12}},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{
				TestID: "plugin-market-category-clear", Label: "返回全部分类",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				OnPress:   func(core.PressEvent) { page.category.Set("") },
				Children:  []core.Node{core.Text{Content: "返回全部分类"}},
			},
		},
	}
}

// pluginMarketGrid 以两列卡片展示条目；limit 为 0 时展示全部。
func pluginMarketGrid(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, section string, entries []market.Entry, limit int,
) core.Node {
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	cards := make([]core.Node, 0, len(entries))
	for _, entry := range entries {
		cards = append(cards, pluginMarketCard(settings, state, colors, snapshot, section, entry))
	}

	return core.View{
		Style: core.Style{
			Direction: core.Row, Wrap: core.Wrap, ColumnGap: 12, RowGap: 12,
			Margin: core.Edges{Right: 32, Left: 32},
		},
		Children: cards,
	}
}

// pluginMarketCard 绘制一个插件条目，安装/更新动作放在右侧。
func pluginMarketCard(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, section string, entry market.Entry,
) core.Node {
	style := pluginMarketCategoryStyle(pluginMarketCategory(entry))
	label, enabled := pluginMarketInstallLabel(settings, state, snapshot, entry)
	summary := strings.TrimSpace(entry.Description)
	if summary == "" {
		summary = "ID：" + entry.ID
	}

	return core.View{
		TestID: "plugin-market-entry-" + section + "-" + entry.ID,
		Style: core.Style{
			Width: core.Pct(marketCardPercent), Direction: core.Column, Gap: 8,
			Padding: core.All(12), Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10},
				Children: []core.Node{
					pluginMarketIconTile(style, 40, 16),
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1, FlexShrink: core.Shrink(1)},
						Children: []core.Node{
							core.Text{Content: entry.Name, MaxLines: 1,
								Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
							core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6},
								Children: []core.Node{
									core.Text{Content: "v" + entry.Version,
										Style: core.Style{Color: colors.subtle, FontSize: 11}},
									pluginMarketSourceTag(colors, section, entry.ID),
									core.Text{Content: style.name, MaxLines: 1,
										Style: core.Style{Color: colors.subtle, FontSize: 11}},
								}},
						},
					},
					pluginMarketActionButton(settings, colors, section, entry, label, enabled),
				}},
			core.Text{Content: summary, MaxLines: 2, Style: core.Style{Color: colors.subtle, FontSize: 12}},
			core.Text{Content: "能力：" + pluginPreviewCapabilitiesLabel(entry.Permissions), MaxLines: 1,
				Style: core.Style{Color: colors.subtle, FontSize: 11}},
		},
	}
}

// pluginMarketActionButton 展示安装、更新或已安装状态。
func pluginMarketActionButton(settings Options, colors settingsTheme, section string,
	entry market.Entry, label string, enabled bool,
) core.Node {
	symbol := "↓"
	switch label {
	case "更新":
		symbol = "↑"
	case "已安装":
		symbol = "✓"
	case "下载中…":
		symbol = "…"
	}

	return base.Button{
		TestID: "plugin-market-install-" + section + "-" + entry.ID, Label: label + " " + entry.Name,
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
		Disabled: func() bool { return !enabled },
		OnPress: func(core.PressEvent) {
			if settings.Market.Install != nil {
				settings.Market.Install(entry.Clone())
			}
		},
		Children: []core.Node{core.Text{Content: symbol, Style: core.Style{Color: colors.text, FontSize: 15}}},
	}
}

// pluginMarketIconTile 使用分类色块和首字代替远程图标。
func pluginMarketIconTile(style marketCategoryStyle, size, fontSize core.Points) core.Node {
	return core.View{
		Style: core.Style{
			Width: core.Pt(size), Height: core.Pt(size), FlexShrink: core.NoShrink,
			AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
			Background: style.color, CornerRadius: size / 4,
		},
		Children: []core.Node{
			core.Text{Content: style.glyph, Style: core.Style{
				Color: core.RGB(0xFFFFFF), FontSize: fontSize, FontWeight: core.FontWeightSemibold,
			}},
		},
	}
}

// pluginMarketSourceTag 显示目录来源；当前快照只包含官方目录条目。
func pluginMarketSourceTag(colors settingsTheme, section, id string) core.Node {
	return core.View{
		TestID: "plugin-market-source-" + section + "-" + id,
		Style: core.Style{
			Padding: core.Symmetric(1, 6), BorderWidth: 1,
			BorderColor: colors.border, CornerRadius: 4,
		},
		Children: []core.Node{
			core.Text{Content: "官方", Style: core.Style{Color: colors.subtle, FontSize: 11}},
		},
	}
}

// pluginMarketCategory 返回条目的分类名；未知分类归入“其他工具”。
func pluginMarketCategory(entry market.Entry) string {
	for _, style := range marketCategoryStyles {
		if style.name == entry.Category {
			return style.name
		}
	}

	return "其他工具"
}

// pluginMarketCategoryStyle 按分类名取展示样式。
func pluginMarketCategoryStyle(name string) marketCategoryStyle {
	for _, style := range marketCategoryStyles {
		if style.name == name {
			return style
		}
	}

	return marketCategoryStyles[len(marketCategoryStyles)-1]
}

// pluginMarketMatchEntries 按名称、ID 或简介过滤条目，保持目录顺序。
func pluginMarketMatchEntries(entries []market.Entry, query string) []market.Entry {
	if query == "" {
		return entries
	}
	matched := make([]market.Entry, 0, len(entries))
	for _, entry := range entries {
		text := strings.ToLower(entry.Name + "\n" + entry.ID + "\n" + entry.Description)
		if strings.Contains(text, query) {
			matched = append(matched, entry)
		}
	}

	return matched
}

// pluginMarketCategoryEntries 按分类过滤条目。
func pluginMarketCategoryEntries(entries []market.Entry, category string) []market.Entry {
	filtered := make([]market.Entry, 0, len(entries))
	for _, entry := range entries {
		if pluginMarketCategory(entry) == category {
			filtered = append(filtered, entry)
		}
	}

	return filtered
}

// pluginMarketSorted 按更新时间倒序排列条目，时间相同按名称稳定排序。
func pluginMarketSorted(entries []market.Entry) []market.Entry {
	sorted := append([]market.Entry(nil), entries...)
	slices.SortFunc(sorted, func(left, right market.Entry) int {
		leftTime, rightTime := pluginMarketUpdatedAt(left), pluginMarketUpdatedAt(right)
		if order := rightTime.Compare(leftTime); order != 0 {
			return order
		}

		return strings.Compare(left.Name, right.Name)
	})

	return sorted
}

// pluginMarketRotated 按轮换种子旋转条目顺序，实现“换一批”。
func pluginMarketRotated(entries []market.Entry, seed uint64) []market.Entry {
	if len(entries) == 0 {
		return nil
	}
	offset := int(seed % uint64(len(entries)))
	rotated := make([]market.Entry, 0, len(entries))
	rotated = append(rotated, entries[offset:]...)
	rotated = append(rotated, entries[:offset]...)

	return rotated
}

// pluginMarketUpdatedAt 解析条目更新时间；无法解析时按零值处理。
func pluginMarketUpdatedAt(entry market.Entry) time.Time {
	parsed, err := time.Parse(time.RFC3339, entry.UpdatedAt)
	if err != nil {
		return time.Time{}
	}

	return parsed
}

// pluginMarketLatest 返回条目中最新的更新时间。
func pluginMarketLatest(entries []market.Entry) time.Time {
	var latest time.Time
	for _, entry := range entries {
		if updated := pluginMarketUpdatedAt(entry); updated.After(latest) {
			latest = updated
		}
	}

	return latest
}

// pluginMarketEntries 返回当前市场快照条目；市场未接线时为空。
func pluginMarketEntries(settings Options) []market.Entry {
	if settings.Market.State == nil {
		return nil
	}

	return settings.Market.State().Entries
}

// pluginMarketUpdateEntries 返回已安装且市场版本更高的条目。
func pluginMarketUpdateEntries(records []catalog.Record, entries []market.Entry) map[string]market.Entry {
	installed := make(map[string]string, len(records))
	for _, record := range records {
		installed[record.Manifest.ID] = record.Manifest.Version
	}
	updates := make(map[string]market.Entry)
	for _, entry := range entries {
		current, ok := installed[entry.ID]
		if ok && semver.Compare("v"+entry.Version, "v"+current) > 0 {
			updates[entry.ID] = entry
		}
	}

	return updates
}

// pluginMarketUpdateCount 统计已安装且有更高市场版本的插件数量。
func pluginMarketUpdateCount(records []catalog.Record, entries []market.Entry) int {
	return len(pluginMarketUpdateEntries(records, entries))
}

// pluginMarketUpdatesView 在插件列表上方提示可更新数量，并提供市场入口。
func pluginMarketUpdatesView(settings Options, colors settingsTheme, count int,
	page *marketPageState,
) core.Node {
	return core.View{
		TestID: "plugin-market-updates",
		Role:   core.RoleStatus,
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10,
			Padding:    core.Symmetric(8, 10),
			Margin:     core.Edges{Right: 32, Left: 32},
			Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		StyleFunc: colors.cardStyle,
		Children: []core.Node{
			core.Text{
				Content: fmt.Sprintf("发现 %d 个插件可更新", count),
				Style:   core.Style{Color: colors.text, FontSize: 12},
			},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{
				TestID: "plugin-market-updates-open", Label: "查看插件市场",
				Style:     pluginSettingsSecondaryButtonStyle(colors),
				StyleFunc: colors.controlStyle,
				OnPress:   func(core.PressEvent) { openPluginMarket(settings, page) },
				Children:  []core.Node{core.Text{Content: "查看"}},
			},
		},
	}
}

// pluginMarketInstallLabel 返回按钮文案和可用状态；已安装同版或下载中不可重复提交。
func pluginMarketInstallLabel(settings Options, state installflow.State, snapshot MarketState,
	entry market.Entry,
) (string, bool) {
	if snapshot.Installing == entry.ID {
		return "下载中…", false
	}
	for _, record := range state.Records {
		if record.Manifest.ID != entry.ID {
			continue
		}
		if sameMarketVersion(record.Manifest.Version, entry.Version) {
			return "已安装", false
		}
		if semver.Compare("v"+entry.Version, "v"+record.Manifest.Version) > 0 {
			return "更新", pluginMarketInstallAllowed(settings, state, snapshot)
		}

		return "安装", pluginMarketInstallAllowed(settings, state, snapshot)
	}

	return "安装", pluginMarketInstallAllowed(settings, state, snapshot)
}

// pluginMarketInstallAllowed 只在安装器空闲且市场接线时允许提交。
func pluginMarketInstallAllowed(settings Options, state installflow.State, snapshot MarketState) bool {
	if settings.Market.Install == nil || snapshot.Installing != "" || state.Busy() || state.Preview != nil ||
		state.RecoveryRequired || state.Phase == installflow.Unavailable || state.Phase == installflow.CleanupFailed {
		return false
	}

	return true
}

// sameMarketVersion 比较语义化版本，构建元数据差异不视为新版本。
func sameMarketVersion(current, incoming string) bool {
	return semver.Compare("v"+current, "v"+incoming) == 0
}

// marketFetchedLabel 把缓存时间转成本地可读时间；无法解析时原样显示。
func marketFetchedLabel(value string) string {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.Local().Format("2006-01-02 15:04")
	}

	return value
}
