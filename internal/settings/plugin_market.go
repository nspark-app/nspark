package settings

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

const marketGridLimit = 12

// 分类图标使用已有 Lucide 素材，名称沿用参考截图；不改变清单的自定义分类。
type marketCategoryStyle struct {
	name, summary string
	icon          *core.SVG
	color         core.Color
}

var marketCategoryStyles = [...]marketCategoryStyle{
	{name: "效率工具", summary: "提升工作学习效率", icon: lucide.Zap(), color: core.RGB(0xF5A623)},
	{name: "开发工具", summary: "面向开发者的专业工具", icon: lucide.CodeXml(), color: core.RGB(0x168BFF)},
	{name: "系统工具", summary: "系统级实用工具", icon: lucide.Settings(), color: core.RGB(0x818B99)},
	{name: "图像媒体", summary: "图片与音视频处理", icon: lucide.Play(), color: core.RGB(0xA14DE1)},
	{name: "文本处理", summary: "文本编辑与格式化工具", icon: lucide.TextCursor(), color: core.RGB(0x35B46D)},
	{name: "游戏娱乐", summary: "休闲娱乐小游戏", icon: lucide.Gamepad_2(), color: core.RGB(0xEC4870)},
	{name: "网络工具", summary: "网络相关实用工具", icon: lucide.Globe(), color: core.RGB(0x19B5C4)},
	{name: "其他工具", summary: "各类实用小工具集合，包含暂未归类的插件", icon: lucide.Box(), color: core.RGB(0xF59A1C)},
}

// pluginMarketView 是独立设置分组。Esc 只退回当前分类/列表的首页，
// 不用市场 open 状态覆盖已安装插件，也不创建另一扇窗口。
func pluginMarketView(settings Options, colors settingsTheme, page *marketPageState) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		colors.view = cx
		cx.OnBackPress(func() bool {
			if clearTitleSearch(settings.TitleSearch) {
				return true
			}
			return page.back()
		})
		var state installflow.State
		if settings.Plugins.State != nil {
			state = settings.Plugins.State()
		}
		snapshot := MarketState{Error: "插件市场暂不可用"}
		if settings.Market.State != nil {
			snapshot = settings.Market.State().Clone()
		}
		if id := page.detailID.Get(); id != "" {
			if entry, ok := marketEntryByID(snapshot.Entries, id); ok {
				return pluginMarketDetailView(settings, state, colors, snapshot, entry, page)
			}
			page.closeDetail()
		}
		return pluginMarketBody(settings, state, colors, snapshot, page)
	})
}

func pluginMarketBody(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, page *marketPageState,
) core.Node {
	parts := []core.Node{pluginMarketHeader(settings, colors, snapshot)}
	parts = append(parts, pluginMarketBanner(snapshot, page, colors))
	if snapshot.Refreshing() {
		message := "正在加载插件市场…"
		if snapshot.ThirdPartyLoading && !snapshot.Loading {
			message = "正在发现 GitHub 社区插件…"
		}
		parts = append(parts, core.View{TestID: "plugin-market-loading", Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10}, Children: []core.Node{
			base.Progress{TestID: "plugin-market-loading-progress", Label: message, Indeterminate: func() bool { return true }, Style: core.Style{Width: core.Pt(120), Height: core.Pt(5)}},
			core.Text{Content: message, Style: core.Style{Color: colors.subtle, FontSize: 12}},
		}})
	}
	if snapshot.Error != "" {
		parts = append(parts, pluginMarketStatusView(colors, snapshot.Error, true))
	}
	if snapshot.ThirdPartyError != "" {
		parts = append(parts, pluginMarketStatusView(colors, snapshot.ThirdPartyError, true))
	}
	if snapshot.DownloadError != "" {
		parts = append(parts, pluginMarketStatusView(colors, snapshot.DownloadError, true))
	}
	if snapshot.ThirdPartyCached && snapshot.ThirdPartyFetchedAt != "" {
		parts = append(parts, pluginMarketStatusView(colors, "第三方发现缓存于 "+marketFetchedLabel(snapshot.ThirdPartyFetchedAt)+"（可能不是最新）", false))
	}
	if len(snapshot.Entries) == 0 {
		if !snapshot.Refreshing() && snapshot.Error == "" && snapshot.ThirdPartyError == "" {
			parts = append(parts, pluginMarketStatusView(colors, "目录中没有可用插件", false))
		}
		return pluginMarketRoot(parts...)
	}

	category, query := page.category.Get(), pluginSettingsQuery(settings)
	entries := snapshot.Entries
	if category != "" {
		entries = pluginMarketCategoryEntries(entries, category)
	}
	if query != "" {
		entries = pluginMarketMatchEntries(entries, query)
	}
	if category != "" || query != "" || page.list.Get() != "" {
		title := "全部插件"
		switch {
		case query != "":
			title = "搜索结果"
		case category != "":
			title = "分类：" + category
		case page.list.Get() == "recent":
			title = "最近更新"
		}
		parts = append(parts, pluginMarketSectionHeader(colors, fmt.Sprintf("%s（%d）", title, len(entries)),
			base.Button{TestID: "plugin-market-category-clear", Label: "返回全部分类",
				Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
				OnPress: func(core.PressEvent) {
					page.reset()
					if settings.TitleSearch != nil {
						_ = settings.TitleSearch.SetText("")
					}
				}, Children: []core.Node{core.Text{Content: "返回首页"}}}))
		if len(entries) == 0 {
			parts = append(parts, pluginMarketStatusView(colors, "没有匹配的插件", false))
		} else {
			parts = append(parts, pluginMarketGrid(settings, state, colors, snapshot, page, "category", pluginMarketSorted(entries), 0))
		}
		return pluginMarketRoot(parts...)
	}

	latest := pluginMarketSorted(entries)
	parts = append(parts,
		pluginMarketCategorySection(settings, colors, entries, page),
		pluginMarketSectionHeader(colors, "浏览插件", nil),
		pluginMarketBrowseSection(settings, colors, entries, page),
		pluginMarketSectionHeader(colors, "探索发现", pluginMarketShuffleButton(colors, page, len(entries))),
		pluginMarketGrid(settings, state, colors, snapshot, page, "explore", pluginMarketRotated(latest, page.seed.Get()), marketGridLimit),
		pluginMarketSectionHeader(colors, "最新发布", nil),
		pluginMarketGrid(settings, state, colors, snapshot, page, "latest", latest, marketGridLimit),
	)
	return pluginMarketRoot(parts...)
}

func pluginMarketRoot(children ...core.Node) core.Node {
	return core.View{TestID: "plugin-market", Style: core.Style{
		Direction: core.Column, Gap: 16, Padding: core.Edges{Top: 20, Right: 24, Bottom: 24, Left: 24},
	}, Children: children}
}

// 目录时间与刷新集中在一行，不在正文重复增加标题栏、返回条或另一份搜索框。
func pluginMarketHeader(settings Options, colors settingsTheme, snapshot MarketState) core.Node {
	timestamp := ""
	if snapshot.ThirdPartyFetchedAt != "" {
		timestamp = "第三方发现于 " + marketFetchedLabel(snapshot.ThirdPartyFetchedAt)
		if snapshot.ThirdPartyCached {
			timestamp += "（可能不是最新）"
		}
	}
	if snapshot.FetchedAt != "" {
		if timestamp != "" {
			timestamp += " · "
		}
		timestamp += "目录更新于 " + marketFetchedLabel(snapshot.FetchedAt)
		if snapshot.Cached {
			timestamp += "（来自缓存，可能不是最新）"
		}
	}
	return core.View{TestID: "plugin-market-status", Style: core.Style{
		Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
	}, Children: []core.Node{
		core.Text{TestID: "plugin-market-timestamp", Content: timestamp, MaxLines: 2, Style: core.Style{Color: colors.subtle, FontSize: 11, FlexGrow: 1}},
		base.Button{TestID: "plugin-market-refresh", Label: "刷新插件市场",
			Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
			Disabled: func() bool { return snapshot.Refreshing() || settings.Market.Refresh == nil },
			OnPress: func(core.PressEvent) {
				if settings.Market.Refresh != nil {
					settings.Market.Refresh()
				}
			},
			Children: []core.Node{core.Icon{SVG: lucide.RefreshCw(), Style: core.Style{Width: core.Pt(14), Height: core.Pt(14)}}, core.Text{Content: "刷新"}},
		},
	}}
}

func pluginMarketStatusView(colors settingsTheme, text string, danger bool) core.Node {
	color, role := colors.subtle, core.RoleStatus
	if danger {
		color, role = colors.danger, core.RoleAlert
	}
	return core.View{Role: role, Style: core.Style{Direction: core.Row}, Children: []core.Node{
		core.Text{Content: text, Style: core.Style{Color: color, FontSize: 12}},
	}}
}

func pluginMarketSectionHeader(colors settingsTheme, title string, extra core.Node) core.Node {
	return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
		core.Text{Content: title, Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
		core.View{Style: core.Style{FlexGrow: 1}}, extra,
	}}
}

func pluginMarketShuffleButton(colors settingsTheme, page *marketPageState, count int) core.Node {
	return base.Button{TestID: "plugin-market-shuffle", Label: "换一批",
		Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
		Disabled: func() bool { return count <= 1 },
		OnPress:  func(core.PressEvent) { page.seed.Set(page.seed.GetUntracked() + 1) },
		Children: []core.Node{core.Icon{SVG: lucide.RefreshCw(), Style: core.Style{Width: core.Pt(13), Height: core.Pt(13)}}, core.Text{Content: "换一批"}},
	}
}

// 用 Grid 扣除固定间距后等分列，窄窗口改为一列，避免百分比卡片与 gap 相加溢出。
func pluginMarketGridStyle(settings Options) core.Style {
	width := Width
	if settings.Size != nil {
		width = settings.Size().Width
	}
	columns := "repeat(2, minmax(0, 1fr))"
	if width-SidebarWidth < 480 {
		columns = "minmax(0, 1fr)"
	}
	return core.Style{Display: core.DisplayGrid, GridTemplateColumns: core.GridTracks(columns), Gap: 8}
}

func pluginMarketCategorySection(settings Options, colors settingsTheme, entries []market.Entry, page *marketPageState) core.Node {
	counts := make(map[string]int)
	for _, entry := range entries {
		counts[pluginMarketCategory(entry)]++
	}
	counts["其他工具"] += counts["未分类"]
	styles := slices.Clone(marketCategoryStyles[:])
	custom := make([]string, 0)
	for name, count := range counts {
		if name == "未分类" && count > 0 {
			for index := range styles {
				if styles[index].name == "其他工具" {
					styles[index].summary = fmt.Sprintf("%s · %d 个未分类", styles[index].summary, count)
					break
				}
			}
			continue
		}
		if !slices.ContainsFunc(styles, func(style marketCategoryStyle) bool { return style.name == name }) {
			custom = append(custom, name)
		}
	}
	slices.Sort(custom)
	for _, name := range custom {
		styles = append(styles, pluginMarketCategoryStyle(name))
	}
	cards := make([]core.Node, 0, len(styles))
	for _, style := range styles {
		cards = append(cards, pluginMarketCategoryCard(colors, style, counts[style.name], page))
	}
	return core.View{Style: core.Style{Direction: core.Column, Gap: 10}, Children: []core.Node{
		pluginMarketSectionHeader(colors, "插件分类", nil),
		core.View{TestID: "plugin-market-categories", StyleFunc: func() core.Style { return pluginMarketGridStyle(settings) }, Children: cards},
	}}
}

func pluginMarketCategoryCard(colors settingsTheme, style marketCategoryStyle, count int, page *marketPageState) core.Node {
	return base.Button{TestID: "plugin-market-category-" + style.name, Label: "插件分类：" + style.name,
		Style: core.Style{Height: core.Pt(68), Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12,
			Padding: core.Symmetric(10, 16), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
			FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text}},
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			return core.Style{Background: current.card, Hover: &core.Style{Background: current.hover}}
		},
		OnPress: func(core.PressEvent) { page.category.Set(style.name) },
		Children: []core.Node{
			pluginMarketIconTile(style, 36, 20),
			core.View{Style: core.Style{Direction: core.Column, Gap: 3, FlexGrow: 1}, Children: []core.Node{
				core.Text{Content: style.name, MaxLines: 1, Style: core.Style{Color: colors.text, FontSize: 13, FontWeight: core.FontWeightSemibold}},
				core.Text{Content: style.summary, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 11}},
			}},
			core.Text{Content: fmt.Sprint(count), Style: core.Style{Color: colors.subtle, FontSize: 11}},
			core.Icon{SVG: lucide.ChevronRight(), Style: core.Style{Width: core.Pt(13), Height: core.Pt(13), Color: colors.subtle}},
		},
	}
}

// 没有下载排名数据时只提供真实浏览入口，不把总数或日期称作“排行榜”。
func pluginMarketBrowseSection(settings Options, colors settingsTheme, entries []market.Entry, page *marketPageState) core.Node {
	card := func(id, title, description string, icon *core.SVG, color core.Color) core.Node {
		return base.Button{TestID: "plugin-market-browse-" + id, Label: title,
			Style: core.Style{Height: core.Pt(64), Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12,
				Padding: core.Symmetric(10, 16), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text}},
			StyleFunc: colors.controlStyle,
			OnPress:   func(core.PressEvent) { page.list.Set(id) },
			Children: []core.Node{pluginMarketIconTile(marketCategoryStyle{icon: icon, color: color}, 36, 20),
				core.View{Style: core.Style{Direction: core.Column, Gap: 3, FlexGrow: 1}, Children: []core.Node{
					core.Text{Content: title, Style: core.Style{Color: colors.text, FontSize: 13, FontWeight: core.FontWeightSemibold}},
					core.Text{Content: description, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 11}},
				}}, core.Icon{SVG: lucide.ChevronRight(), Style: core.Style{Width: core.Pt(13), Height: core.Pt(13), Color: colors.subtle}}},
		}
	}
	return core.View{StyleFunc: func() core.Style { return pluginMarketGridStyle(settings) }, Children: []core.Node{
		card("all", "全部插件", fmt.Sprintf("浏览 %d 个目录插件", len(entries)), lucide.LayoutGrid(), core.RGB(0xF59A1C)),
		card("recent", "最近更新", "按发布时间查看最新版本", lucide.Clock(), core.RGB(0x19B59E)),
	}}
}

func pluginMarketGrid(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, page *marketPageState, section string, entries []market.Entry, limit int,
) core.Node {
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	cards := make([]core.Node, 0, len(entries))
	for _, entry := range entries {
		cards = append(cards, pluginMarketCard(settings, state, colors, snapshot, page, section, entry))
	}
	return core.View{TestID: "plugin-market-grid-" + section,
		StyleFunc: func() core.Style { return pluginMarketGridStyle(settings) }, Children: cards}
}

// 只有明确来自官方目录的条目才展示官方标签，与安装器的来源判定保持一致。
func marketSourceLabel(entry market.Entry) string {
	if entry.Source == market.SourceOfficial {
		return "官方目录"
	}
	return "第三方 · 未验证"
}

// 紧凑横向卡片与参考截图保持同样的信息层级：图标、名称/简介、右侧动作。
// 版本与权限留在可访问说明中，不把每张卡片堆成多层表单。
func pluginMarketCard(settings Options, state installflow.State, colors settingsTheme,
	snapshot MarketState, page *marketPageState, section string, entry market.Entry,
) core.Node {
	label, enabled := pluginMarketInstallLabel(settings, state, snapshot, entry)
	style := pluginMarketCategoryStyle(pluginMarketCategory(entry))
	sourceLabel := marketSourceLabel(entry)
	return core.View{TestID: "plugin-market-entry-" + section + "-" + entry.ID,
		Role:  core.RoleButton,
		Label: "查看插件详情：" + entry.Name,
		Hint:  "v" + entry.Version + "；" + sourceLabel,
		Style: core.Style{Height: core.Pt(74), Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12,
			Padding: core.Symmetric(10, 12), BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8},
		StyleFunc: colors.cardStyle,
		OnPress:   func(core.PressEvent) { page.openDetail(entry.ID) },
		Children: []core.Node{
			pluginMarketEntryIcon(settings, entry, style, "plugin-market-icon-"+section+"-"+entry.ID),
			core.View{Style: core.Style{Direction: core.Column, Gap: 3, FlexGrow: 1}, Children: []core.Node{
				core.Text{Content: entry.Name, MaxLines: 1, Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightMedium}},
				core.Text{Content: entry.Description, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 12}},
				core.Text{TestID: "plugin-market-source-" + section + "-" + entry.ID, Content: "v" + entry.Version + "  " + sourceLabel, MaxLines: 1, Style: core.Style{Color: colors.subtle, FontSize: 10}},
			}},
			pluginMarketActionButton(settings, colors, section, entry, label, enabled),
		},
	}
}

func pluginMarketActionButton(settings Options, colors settingsTheme, section string,
	entry market.Entry, label string, enabled bool,
) core.Node {
	icon := lucide.Download()
	switch label {
	case "更新":
		icon = lucide.Upload()
	case "已安装", "已安装较新版本":
		icon = lucide.Check()
	case "下载中…":
		icon = lucide.Clock()
	}
	return base.Button{TestID: "plugin-market-install-" + section + "-" + entry.ID,
		Label: label + " " + entry.Name, Hint: "能力：" + pluginPreviewCapabilitiesLabel(entry.Permissions),
		Style: core.Style{Width: core.Pt(28), Height: core.Pt(30), FlexShrink: core.NoShrink,
			Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
			CornerRadius: 4, Color: settingsAccent(colors), FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text}},
		StyleFunc: colors.itemStyle, Disabled: func() bool { return !enabled },
		OnPress: func(core.PressEvent) {
			if enabled && settings.Market.Install != nil {
				settings.Market.Install(entry.Clone())
			}
		},
		Children: []core.Node{core.Icon{SVG: icon, Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}},
	}
}

func settingsAccent(colors settingsTheme) core.Color {
	if colors.background.Dark() {
		return core.RGB(0x76B9FF)
	}
	return core.RGB(0x006BE0)
}

func pluginMarketIconTile(style marketCategoryStyle, size, iconSize core.Points) core.Node {
	icon := style.icon
	if icon == nil {
		icon = lucide.Puzzle()
	}
	return core.View{Style: core.Style{Width: core.Pt(size), Height: core.Pt(size), FlexShrink: core.NoShrink,
		AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Background: style.color, CornerRadius: 8},
		Children: []core.Node{core.Icon{SVG: icon, Style: core.Style{Color: core.RGB(0xFFFFFF), Width: core.Pt(iconSize), Height: core.Pt(iconSize)}}},
	}
}

// 只把经过宿主有界读取/解码的 PNG data URI 交给原生图像组件，失败回退 Lucide。
func pluginMarketEntryIcon(settings Options, entry market.Entry, style marketCategoryStyle, testID string) core.Node {
	fallback := pluginMarketIconTile(style, 40, 22)
	if settings.Market.LoadIcon == nil || entry.IconURL == "" {
		return fallback
	}
	return core.Func(func(cx *core.Scope) core.Node {
		image := core.NewResource(cx, func() (string, bool) { return entry.IconURL, true }, settings.Market.LoadIcon)
		return core.Dynamic(func(render *core.Scope) core.Node {
			uri, ok := image.Get()
			if !ok || image.Err() != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
				return fallback
			}
			failed := core.NewSignal(render, false)
			return core.Dynamic(func(*core.Scope) core.Node {
				if failed.Get() {
					return fallback
				}
				return core.Image{TestID: testID, ElementsHidden: true, Source: core.Src(uri),
					Style:   core.Style{Width: core.Pt(40), Height: core.Pt(40), CornerRadius: 8, FlexShrink: core.NoShrink},
					OnError: func(error) { failed.Set(true) }}
			})
		})
	})
}

func pluginMarketCategory(entry market.Entry) string {
	if category := strings.TrimSpace(entry.Category); category != "" {
		return category
	}
	return "其他工具"
}

func pluginMarketCategoryStyle(name string) marketCategoryStyle {
	for _, style := range marketCategoryStyles {
		if style.name == name {
			return style
		}
	}
	return marketCategoryStyle{name: name, summary: "自定义插件分类", icon: lucide.Box(), color: core.RGB(0x818B99)}
}

func pluginMarketMatchEntries(entries []market.Entry, query string) []market.Entry {
	matched := make([]market.Entry, 0, len(entries))
	for _, entry := range entries {
		if strings.Contains(strings.ToLower(entry.Name+"\n"+entry.ID+"\n"+entry.Description+"\n"+entry.Category), query) {
			matched = append(matched, entry)
		}
	}
	return matched
}

func pluginMarketCategoryEntries(entries []market.Entry, category string) []market.Entry {
	filtered := make([]market.Entry, 0, len(entries))
	for _, entry := range entries {
		entryCategory := pluginMarketCategory(entry)
		if entryCategory == category || category == "其他工具" && entryCategory == "未分类" {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func pluginMarketSorted(entries []market.Entry) []market.Entry {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(left, right market.Entry) int {
		leftTime, _ := time.Parse(time.RFC3339, left.UpdatedAt)
		rightTime, _ := time.Parse(time.RFC3339, right.UpdatedAt)
		if order := rightTime.Compare(leftTime); order != 0 {
			return order
		}
		return strings.Compare(left.Name, right.Name)
	})
	return sorted
}

func pluginMarketRotated(entries []market.Entry, seed uint64) []market.Entry {
	if len(entries) == 0 {
		return nil
	}
	offset := int((seed % uint64(len(entries))) * uint64(min(marketGridLimit, max(1, len(entries)-1))) % uint64(len(entries)))
	rotated := slices.Clone(entries[offset:])
	return append(rotated, entries[:offset]...)
}

func pluginMarketEntries(settings Options) []market.Entry {
	if settings.Market.State == nil {
		return nil
	}
	return settings.Market.State().Entries
}

func pluginMarketUpdateEntries(records []catalog.Record, entries []market.Entry) map[string]market.Entry {
	installed := make(map[string]string, len(records))
	for _, record := range records {
		installed[record.Manifest.ID] = record.Manifest.Version
	}
	updates := make(map[string]market.Entry)
	for _, entry := range entries {
		current, ok := installed[entry.ID]
		if ok && marketInstallStatus(entry, current) == marketUpdate {
			updates[entry.ID] = entry
		}
	}
	return updates
}

func pluginMarketUpdateCount(records []catalog.Record, entries []market.Entry) int {
	return len(pluginMarketUpdateEntries(records, entries))
}

func pluginMarketUpdatesView(settings Options, colors settingsTheme, count int, openMarket func()) core.Node {
	return core.View{TestID: "plugin-market-updates", Role: core.RoleStatus,
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10,
			Margin: core.Edges{Right: 24, Left: 24}},
		Children: []core.Node{
			core.Text{Content: fmt.Sprintf("发现 %d 个插件可更新", count), Style: core.Style{Color: colors.subtle, FontSize: 12}},
			core.View{Style: core.Style{FlexGrow: 1}},
			base.Button{TestID: "plugin-market-updates-open", Label: "查看插件市场",
				Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
				OnPress: func(core.PressEvent) {
					if openMarket != nil {
						openMarket()
					}
				}, Children: []core.Node{core.Text{Content: "查看"}}},
		}}
}

const (
	marketInstall     = "安装"
	marketUpdate      = "更新"
	marketUnsupported = "暂不支持"
	marketInstalled   = "已安装"
	marketLocalNewer  = "已安装较新版本"
)

// marketInstallStatus 让更新数量、详情说明和操作按钮使用相同的平台与版本规则。
func marketInstallStatus(entry market.Entry, current string) string {
	if !entry.SupportsPlatform("windows") {
		return marketUnsupported
	}
	if current == "" {
		return marketInstall
	}
	switch semver.Compare("v"+entry.Version, "v"+current) {
	case 0:
		return marketInstalled
	case -1:
		return marketLocalNewer
	default:
		return marketUpdate
	}
}

func pluginMarketInstallLabel(settings Options, state installflow.State, snapshot MarketState, entry market.Entry) (string, bool) {
	if snapshot.Installing == entry.ID {
		return "下载中…", false
	}
	record, _ := marketInstalledRecord(state, entry.ID)
	status := marketInstallStatus(entry, record.Manifest.Version)
	return status, (status == marketInstall || status == marketUpdate) && pluginMarketInstallAllowed(settings, state, snapshot)
}

func pluginMarketInstallAllowed(settings Options, state installflow.State, snapshot MarketState) bool {
	return settings.Plugins.State != nil && settings.Market.Install != nil && !snapshot.Refreshing() && snapshot.Installing == "" &&
		!state.Busy() && state.Preview == nil && !state.RecoveryRequired &&
		state.Phase != installflow.Unavailable && state.Phase != installflow.CleanupFailed && state.Phase != installflow.Closed
}

func marketFetchedLabel(value string) string {
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.Local().Format("2006-01-02 15:04")
	}
	return value
}
