package launcher

import (
	"fmt"
	"strings"

	"github.com/ayangweb/nsgo-iconify/icons/lucide"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/search"
)

// 结果网格与搜索栏的固定尺寸，单位均为点（pt）。
const (
	searchBarHeight core.Points = 44
	sectionHeight   core.Points = 28
	gridPadTop      core.Points = 2
	gridPadBottom   core.Points = 4
	gridPadX        core.Points = 12
	tileHeight      core.Points = 86
	tileRadius      core.Points = 8
	iconTextGap     core.Points = 6
	labelFontSize   core.Points = 12
	labelLineHeight core.Points = 16
	inputFontSize   core.Points = 20
	brandSize       core.Points = 34
	windowRadius    core.Points = 8
	// cardOutlineWidth 是视觉卡片的描边宽度；描边绘制在布局之外。
	cardOutlineWidth core.Points = 1
	// cardShadowBlur 与 cardShadowOffsetY 描述透明窗口内绘制的卡片阴影，
	// 其范围需落在 PanelShadowInset 预留的留白内。
	cardShadowBlur    core.Points = 16
	cardShadowOffsetY core.Points = 6
	// errorHeight 是打开失败提示占用的高度，用于收紧结果区最大高度。
	errorHeight core.Points = 24
	// collapsedRows 是折叠时展示的行数，与 ZTools 的两行网格一致。
	collapsedRows = 2
	// maxColumns 是设计宽度下的列数上限。
	maxColumns = 9
	// minColumnWidth 是单列的最小宽度，用于按工作区宽度减少列数。
	minColumnWidth core.Points = 86
)

// palette 使用中性回退色；云母等效果的壁纸透色由系统材质提供。
type palette struct {
	background  core.Color
	text        core.Color
	subtle      core.Color
	selected    core.Color
	hover       core.Color
	placeholder core.Color
	// border 是视觉卡片的描边色，shadow 是透明窗口内绘制的阴影色。
	border core.Color
	shadow core.Color
}

// colors 按应用深浅外观选择配色；只在头栏、结果或局部样式中建立主题依赖。
func (s *state) colors() palette {
	if s.cx.Env().Dark() {
		return palette{
			background:  core.RGB(0x202020),
			text:        core.RGB(0xF2F2F2),
			subtle:      core.RGB(0xAAAAAA),
			selected:    core.RGB(0x3D3D3D),
			hover:       core.RGB(0x333333),
			placeholder: core.RGB(0x777777),
			border:      core.RGB(0x484848),
			shadow:      core.RGBA(0x000000, 0.65),
		}
	}

	return palette{
		background:  core.RGB(0xFCFCFC),
		text:        core.RGB(0x222222),
		subtle:      core.RGB(0x666666),
		selected:    core.RGB(0xE4E4E4),
		hover:       core.RGB(0xEEEEEE),
		placeholder: core.RGB(0xA7A7A7),
		border:      core.RGB(0xD6D6D6),
		shadow:      core.RGBA(0x000000, 0.30),
	}
}

// layoutMetrics 保存一次搜索布局计算需要的实际可用客户区尺寸。
type layoutMetrics struct {
	width  core.Points
	height core.Points
}

// calculateMetrics 只计算实际可用内容尺寸，WindowInsets 读取外框和客户区报告。
func (s *state) calculateMetrics() layoutMetrics {
	size := ContentSizeWithinWorkArea(s.cx, core.Size{Width: PanelWidth, Height: PanelMaxHeight})
	return layoutMetrics{width: size.Width, height: size.Height}
}

// layout 只把 memo 的实际尺寸结果应用到本次渲染的计算字段。
func (s *state) layout() {
	metrics := s.metrics.Get()
	s.width, s.maxHeight = metrics.width, metrics.height
	columns := int((metrics.width - 2*gridPadX) / minColumnWidth)
	s.columns = max(1, min(maxColumns, columns))
}

// searchBar 构建紧凑搜索栏：左侧受控输入框，右侧可选的 NSpark 品牌标识。
func (s *state) searchBar(colors palette) core.Node {
	children := make([]core.Node, 0, 4)
	// 与 ZTools 一样，在搜索框左侧显示当前剪贴板内容（图片缩略图或文件名）。
	if s.opts.ClipboardPreview != nil {
		children = append(children, core.Dynamic(func(*core.Scope) core.Node {
			return clipboardChip(s.opts.ClipboardPreview(), colors)
		}))
	}
	children = append(children,
		core.View{
			TestID:  "launcher-query-region",
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			StyleFunc: func() core.Style {
				// 与 ZTools 一样，输入仅占文字所需宽度，其余搜索栏留作原生拖动。
				// 组合文本只参与尺寸计算，不伪造已提交查询或修补后端丢失通知。
				text := s.editing.Get()
				composition := s.composition.Get()
				if text == "" && !composition.Composing {
					text = "搜索应用和设置"
				}
				font := core.Font{Size: inputFontSize}
				textWidth := core.Points(s.cx.MeasureText(text, font).Width)
				if composition.Composing {
					// Windows 编辑值已包含组合片段；不能拼接旧查询，否则替换选区会重复计宽。
					// 仅报告组合片段的路径至少容纳该片段，不猜测光标或替换范围。
					textWidth = max(textWidth, core.Points(s.cx.MeasureText(composition.Text, font).Width))
				}
				// 尺寸只更新局部样式，保留输入节点、选区与原生撤销历史。
				maximum := s.metrics.Get().width - 16
				if s.opts.Brand != nil {
					maximum -= brandSize + 8
				}
				if s.opts.ClipboardPreview != nil {
					if preview := s.opts.ClipboardPreview(); preview != nil {
						maximum -= clipboardChipWidth(preview)
					}
				}
				return core.Style{Width: core.Pt(min(maximum, max(24, textWidth+16))), Height: core.Pt(searchBarHeight)}
			},
			Children: []core.Node{core.Dynamic(func(input *core.Scope) core.Node {
				_ = s.inputGeneration.Get()
				// NSGo 0.5.0 的 Windows 输入会话隐藏后可能漏报 IME 提交。
				// 只在会话隐藏时卸载 Input，释放旧 RichEdit；最近使用、正文和预览不重建。
				if s.opts.WindowVisible != nil && !s.opts.WindowVisible() {
					return nil
				}
				input.Cleanup(func() {
					s.cancelQueryUpdate()
					// 正文切换或组合被打断时丢弃编辑；主题与显示器重建保留普通文本。
					if s.composition.GetUntracked().Composing ||
						(s.opts.SearchMode != nil && !s.opts.SearchMode()) {
						s.editing.Set(s.query.GetUntracked())
					}
					s.composition.Set(core.Composition{})
				})
				// 旧 Scope 的帧已随销毁取消；视觉重建后由新 Scope 继续发布普通编辑。
				s.scheduleQueryUpdate(input)
				field := core.Input{
					TestID: "launcher-query",
					Role:   core.RoleSearchField,
					Label:  "搜索应用和设置",
					PlaceholderFunc: func() string {
						// 与 ZTools 一样，组合期间主动清空提示，不只依赖原生镜像状态。
						if s.composition.Get().Composing {
							return ""
						}
						return "搜索应用和设置"
					},
					AutoFocus: true,
					Value:     s.editing.Get,
					// 空输入时回退键退出剪贴板粘贴态，不删除任何字符。
					OnKeyPress:          func(key string) { s.backspaceDismiss(key) },
					OnChange:            func(text string) { s.inputChanged(input, text) },
					OnCompositionChange: func(value core.Composition) { s.compositionChanged(input, value) },
					OnSubmit:            func(string) { s.openSelected() },
					SubmitBehavior:      core.SubmitBehaviorSubmit,
					Ref:                 s.queryRef,
					Style: core.Style{
						Height:           core.Pt(searchBarHeight),
						FlexGrow:         1,
						FontSize:         inputFontSize,
						Color:            colors.text,
						PlaceholderColor: colors.placeholder,
					},
				}
				s.bindPaste(&field)
				return field
			})},
		},
		core.View{TestID: "launcher-drag-space", Style: core.Style{FlexGrow: 1, Height: core.Pct(100)}},
	)

	// 品牌位于搜索栏右侧；组合根提供回调时，它同时作为设置入口。
	if s.opts.Brand != nil {
		brand := core.SVGView{
			SVG:   s.opts.Brand,
			Style: core.Style{Width: core.Pt(brandSize), Height: core.Pt(brandSize)},
		}
		if s.opts.OpenSettings == nil {
			brand.TestID = "launcher-brand"
			brand.Label = "NSpark"
			children = append(children, brand)
		} else {
			children = append(children, base.Button{
				TestID: "launcher-brand", Label: "打开 NSpark 设置",
				Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
				Style: core.Style{
					Width: core.Pt(brandSize), Height: core.Pt(brandSize),
					CornerRadius: 4,
					FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text},
				},
				OnPress:  func(core.PressEvent) { s.opts.OpenSettings() },
				Children: []core.Node{brand},
			})
		}
	}

	return core.View{
		TestID:  "launcher-header",
		Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		Style: core.Style{
			Height:     core.Pt(searchBarHeight),
			Direction:  core.Row,
			AlignItems: core.AlignCenter,
			Padding:    core.Edges{Left: 8, Right: 8},
			ColumnGap:  8,
		},
		Children: children,
	}
}

// clipboardChip 在搜索栏左侧展示剪贴板图片缩略图、文字片段或首个文件名。
func clipboardChip(preview *search.Input, colors palette) core.Node {
	if preview == nil {
		return nil
	}
	if len(preview.ImagePNG) > 0 {
		return core.View{
			TestID: "launcher-clipboard-image",
			Style: core.Style{
				Width: core.Pt(34), Height: core.Pt(34), CornerRadius: 6,
				Overflow: core.Hidden, FlexShrink: core.NoShrink,
			},
			Children: []core.Node{core.Image{
				Source: core.ImageSource{Data: preview.ImagePNG}, ResizeMode: core.Cover,
				Style: core.Style{Width: core.Pt(34), Height: core.Pt(34)},
			}},
		}
	}
	if len(preview.Files) == 0 {
		if text := strings.TrimSpace(preview.Text); text != "" {
			if len([]rune(text)) > 20 {
				text = string([]rune(text)[:20]) + "…"
			}
			return core.View{
				TestID: "launcher-clipboard-text",
				Style: core.Style{
					Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6,
					Height: core.Pt(32), Padding: core.Symmetric(0, 8), CornerRadius: 6,
					BorderWidth: 1, BorderColor: colors.border, FlexShrink: core.NoShrink,
				},
				Children: []core.Node{
					core.Text{TestID: "launcher-clipboard-text-value", Content: text, MaxLines: 1,
						Style: core.Style{Color: colors.text, FontSize: 12, MaxWidth: core.Pt(160)}},
				},
			}
		}
		return nil
	}
	children := []core.Node{
		core.Icon{SVG: lucide.File(), Style: core.Style{Width: core.Pt(15), Height: core.Pt(15), Color: colors.text, FlexShrink: core.NoShrink}},
		core.Text{TestID: "launcher-clipboard-file-name", Content: preview.Files[0].Name, MaxLines: 1,
			Style: core.Style{Color: colors.text, FontSize: 12, MaxWidth: core.Pt(150)}},
	}
	if len(preview.Files) > 1 {
		children = append(children, core.Text{
			TestID: "launcher-clipboard-file-count", Content: fmt.Sprintf("等 %d 个", len(preview.Files)),
			Style: core.Style{Color: colors.subtle, FontSize: 11, FlexShrink: core.NoShrink},
		})
	}
	return core.View{
		TestID: "launcher-clipboard-file",
		Style: core.Style{
			Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6,
			Height: core.Pt(32), Padding: core.Symmetric(0, 8), CornerRadius: 6,
			BorderWidth: 1, BorderColor: colors.border, FlexShrink: core.NoShrink,
		},
		Children: children,
	}
}

// clipboardChipWidth 返回内容缩略图在搜索栏中预留的宽度。
func clipboardChipWidth(preview *search.Input) core.Points {
	if preview == nil {
		return 0
	}
	if len(preview.ImagePNG) > 0 {
		return 42
	}
	if len(preview.Files) > 0 {
		return 210
	}
	return 180
}

// errorLine 展示打开失败提示；没有错误时不占布局空间。
func (s *state) errorLine() core.Node {
	return core.Dynamic(func(*core.Scope) core.Node {
		message := s.errMsg.Get()
		if message == "" {
			return nil
		}

		return core.View{
			TestID: "launcher-error",
			Role:   core.RoleAlert,
			Style: core.Style{
				Height:     core.Pt(errorHeight),
				Direction:  core.Row,
				AlignItems: core.AlignCenter,
				Padding:    core.Edges{Left: 12, Right: 12},
			},
			Children: []core.Node{
				core.Text{Class: "text-xs text-red-600", Content: message},
			},
		}
	})
}

// results 构建结果区：空查询展示最近使用，非空查询展示最佳搜索结果。
func (s *state) results(cx *core.Scope) core.Node {
	s.layout()
	idle := strings.TrimSpace(s.query.Get()) == ""
	items := s.items.Get()
	expanded := s.expanded.Get()
	visible := items[:s.visibleCount(len(items), expanded)]
	s.visible = visible

	// 高亮和键盘操作使用同一快照及首项回退规则。
	selection := core.NewMemo(cx, func() int { return selectedIndex(visible, s.selected.Get()) })
	// 把回退后的实际选中项写回 ID：异步数据或折叠改变可见范围后，旧 ID 不会在
	// 重新展开时复活。写回放在 effect 中，不在渲染回调里直接改状态；无匹配时清空，
	// 值相等则不写，避免多余通知。
	cx.Effect(func() {
		index := selection.Get()
		id := ""
		if index >= 0 {
			id = visible[index].ID
		}
		if id != s.selected.Get() {
			s.selected.Set(id)
		}
	})

	if len(visible) == 0 {
		if s.opts.ClipboardPending != nil && s.opts.ClipboardPending() {
			return nil
		}
		// 无历史时只显示搜索栏，不伪造最近记录。
		if idle {
			if s.opts.ClipboardActive != nil && s.opts.ClipboardActive() {
				return core.View{
					TestID: "launcher-clipboard-empty",
					Style:  core.Style{Padding: core.Symmetric(16, 20)},
					Children: []core.Node{
						core.Text{Class: "text-sm text-zinc-500", Content: "没有可处理当前剪贴板内容的插件"},
					},
				}
			}
			return nil
		}
		return s.emptyState()
	}

	refs := make([]core.Ref, len(visible))
	cx.Effect(func() {
		// 错误提示会收紧视口高度，需随 errMsg 一起重新滚动到选中项。
		_ = s.errMsg.Get()
		// 让 NSGo 按提交后的实际布局滚动，避免手算偏移与窗口尺寸脱节。
		refs[selection.Get()].Reveal(core.RevealOptions{Vertical: core.ScrollAlignNearest})
	})
	colors := s.colors()
	title, label := "最佳搜索结果", "搜索结果"
	if idle {
		title, label = "最近使用", "最近使用"
		if s.opts.ContextEntries != nil && len(s.opts.ContextEntries()) > 0 {
			title, label = "最佳匹配", "匹配剪贴板内容"
		}
	}

	return core.View{
		Style: core.Style{Direction: core.Column},
		Children: []core.Node{
			s.sectionHeader(title, len(items), expanded, colors),
			s.scroll(label, len(visible), s.grid(cx, visible, colors, selection, refs)),
		},
	}
}

// emptyState 是搜索无匹配时保留的紧凑空提示。
func (s *state) emptyState() core.Node {
	return core.View{
		TestID: "launcher-empty",
		Style:  core.Style{Padding: core.Symmetric(16, 20)},
		Children: []core.Node{
			core.Text{Class: "text-sm text-zinc-500", Content: "未找到匹配结果"},
		},
	}
}

// sectionHeader 构建分区标题与展开/收起按钮。
func (s *state) sectionHeader(title string, total int, expanded bool, colors palette) core.Node {
	children := []core.Node{
		core.Text{
			TestID:  "launcher-section-title",
			Content: title,
			Style: core.Style{
				FontSize:   14,
				FontWeight: core.FontWeightSemibold,
				LineHeight: 20,
				Color:      colors.text,
			},
		},
	}

	// 超过折叠可见数量才提供展开入口。
	if total > s.visibleCount(total, false) {
		children = append(children, s.expandButton(expanded, total, colors))
	}

	return core.View{
		Style: core.Style{
			Height:         core.Pt(sectionHeight),
			Direction:      core.Row,
			AlignItems:     core.AlignCenter,
			JustifyContent: core.JustifySpaceBetween,
			Padding:        core.Edges{Left: gridPadX, Right: gridPadX},
		},
		Children: children,
	}
}

// expandButton 是右侧的展开/收起按钮；不参与焦点，点击后搜索框仍可提交。
func (s *state) expandButton(expanded bool, total int, colors palette) core.Node {
	label := "收起"
	if !expanded {
		label = fmt.Sprintf("展开 (%d)", total)
	}

	return core.View{
		TestID:     "launcher-expand",
		Role:       core.RoleButton,
		Label:      label,
		NoFocus:    true,
		OnPress:    func(core.PressEvent) { s.toggleExpanded() },
		Expanded:   func() bool { return s.expanded.Get() },
		Expandable: func() bool { return true },
		Style: core.Style{
			Height:       core.Pt(20),
			Direction:    core.Row,
			AlignItems:   core.AlignCenter,
			Padding:      core.Edges{Left: 4, Right: 4},
			CornerRadius: 4,
		},
		Children: []core.Node{
			core.Text{
				Content: label,
				Style:   core.Style{FontSize: 13, Color: colors.subtle},
			},
		},
	}
}

// toggleExpanded 切换展开状态；收起时按折叠后的有效行列夹选。
func (s *state) toggleExpanded() {
	expanded := !s.expanded.GetUntracked()
	items := s.visible
	s.cx.Batch(func() {
		if !expanded {
			// 与上下键共用短行夹选规则：末行项数不足时落到该行最后一项。
			if index := selectedIndex(items, s.selected.GetUntracked()); index >= 0 {
				count := s.visibleCount(len(items), false)
				row := min(index/s.columns, s.rowCount(count)-1)
				s.selected.Set(items[s.clampToRow(row, index%s.columns, count)].ID)
			}
		}
		s.expanded.Set(expanded)
	})
	// 点击不抢焦点，显式交还搜索框，保证随后按 Enter 仍能打开选中项。
	s.queryRef.Focus()
}

// scroll 构建定高滚动区域，结果超过窗口高度上限后在内部滚动。
func (s *state) scroll(label string, count int, grid core.Node) core.Node {
	contentHeight := gridPadTop + core.Points(s.rowCount(count))*tileHeight + gridPadBottom

	return core.Scroll{
		TestID:        "launcher-results",
		Role:          core.RoleListbox,
		Label:         label,
		NoShrink:      true,
		HideIndicator: true,
		Style:         core.Style{Width: core.Pt(s.width)},
		StyleFunc: func() core.Style {
			// 错误提示出现时同步收紧高度，保证面板总高不超过上限。
			return core.Style{Height: core.Pt(min(contentHeight, s.maxScrollHeight()))}
		},
		Children: []core.Node{grid},
	}
}

// maxScrollHeight 返回结果区在当前状态下的最大可视高度。
func (s *state) maxScrollHeight() core.Points {
	height := s.maxHeight - searchBarHeight - sectionHeight
	if s.errMsg.Get() != "" {
		height -= errorHeight
	}
	return max(0, height)
}

// grid 把可见项排成固定行高的行，再交给滚动区域。
func (s *state) grid(cx *core.Scope, visible []search.Entry, colors palette, selection *core.Memo[int], refs []core.Ref) core.Node {
	icons := s.pluginIcons(cx, visible)
	query := s.queryToken.Get()
	rowWidth := s.width - 2*gridPadX
	tileWidth := rowWidth / core.Points(s.columns)
	rows := s.rowCount(len(visible))
	rowNodes := make([]core.Node, 0, rows)
	for row := range rows {
		start := row * s.columns
		end := min(start+s.columns, len(visible))
		tiles := make([]core.Node, 0, end-start)
		for index := start; index < end; index++ {
			entry := visible[index]
			tiles = append(tiles, s.tile(
				entry,
				entryIcon(entry, icons[entry.ID]),
				tileWidth,
				colors,
				&refs[index],
				func() bool { return selection.Get() == index },
				query,
			))
		}
		rowNodes = append(rowNodes, core.View{
			Style: core.Style{
				Width:     core.Pt(rowWidth),
				Height:    core.Pt(tileHeight),
				Direction: core.Row,
			},
			Children: tiles,
		})
	}

	return core.View{
		TestID: "launcher-grid",
		Style: core.Style{
			Width: core.Pt(s.width),
			Padding: core.Edges{
				Top: gridPadTop, Bottom: gridPadBottom, Left: gridPadX, Right: gridPadX,
			},
		},
		Children: rowNodes,
	}
}

// tile 构建单个入口块；Props.Selected 绑定选中语义，选中背景改用 AriaSelected，
// 使其在原生悬停色之上，且样式更新不触发结果树重建。
// 动态结果带副标题时标题收为一行，并压紧图标间距，避免超出固定卡片高度。
func (s *state) tile(entry search.Entry, icon core.Node, width core.Points, colors palette, ref *core.Ref, selected func() bool, query string) core.Node {
	subtitle := strings.TrimSpace(entry.Subtitle)
	titleLines := 2
	gap := iconTextGap
	if subtitle != "" {
		titleLines = 1
		gap = 3
	}
	title := core.Text{
		Content: entry.Title,
		SpansFunc: func() []core.Span {
			if strings.TrimSpace(query) == "" {
				return nil
			}
			ranges := search.MatchRanges(entry, query)
			if len(ranges) == 0 {
				return nil
			}
			range_ := ranges[0]
			spans := make([]core.Span, 0, 3)
			if range_.Start > 0 {
				spans = append(spans, core.Span{Content: entry.Title[:range_.Start]})
			}
			spans = append(spans, core.Span{Content: entry.Title[range_.Start:range_.End], Style: core.Style{Background: colors.selected, CornerRadius: 2}})
			if range_.End < len(entry.Title) {
				spans = append(spans, core.Span{Content: entry.Title[range_.End:]})
			}
			return spans
		},
		MaxLines: titleLines,
		Style: core.Style{
			Width:      core.Pt(max(0, width-8)),
			FontSize:   labelFontSize,
			FontWeight: core.FontWeightMedium,
			LineHeight: labelLineHeight,
			Color:      colors.text,
			TextAlign:  core.TextAlignCenter,
		},
	}
	children := []core.Node{icon, title}
	if subtitle != "" {
		children = append(children, core.Text{
			TestID:   "launcher-subtitle",
			Content:  subtitle,
			MaxLines: 1,
			Style: core.Style{
				Width:      core.Pt(max(0, width-8)),
				FontSize:   10,
				LineHeight: 14,
				Color:      colors.subtle,
				TextAlign:  core.TextAlignCenter,
			},
		})
	}
	return core.View{
		Ref:      ref,
		Role:     core.RoleOption,
		Label:    entry.Title,
		Selected: selected,
		NoFocus:  true,
		OnPress:  func(core.PressEvent) { s.open(entry) },
		Style: core.Style{
			Width:        core.Pt(width),
			Height:       core.Pt(tileHeight),
			Direction:    core.Column,
			AlignItems:   core.AlignCenter,
			Padding:      core.Edges{Top: 8, Bottom: 8, Left: 4, Right: 4},
			CornerRadius: tileRadius,
			RowGap:       gap,
			Hover:        &core.Style{Background: colors.hover},
			AriaSelected: &core.Style{Background: colors.selected},
		},
		Children: children,
	}
}

// visibleCount 返回展开状态下的可见数量。
func (s *state) visibleCount(total int, expanded bool) int {
	if expanded {
		return total
	}
	return min(total, s.columns*collapsedRows)
}

// rowCount 返回给定项数占用的行数。
func (s *state) rowCount(total int) int {
	return (total + s.columns - 1) / s.columns
}

// move 沿可见项线性循环移动，供 Tab / Shift+Tab 使用。
func (s *state) move(delta int) {
	items := s.currentItems()
	count := len(items)
	if count == 0 {
		return
	}

	index := selectedIndex(items, s.selected.GetUntracked())
	next := (index + delta + count) % count
	s.selected.Set(items[next].ID)
}

// moveVertical 在多行网格中按列循环移动；短末行落到该行最后一项。
func (s *state) moveVertical(delta int) {
	items := s.currentItems()
	rows := s.rowCount(len(items))
	if rows <= 1 {
		return
	}

	index := selectedIndex(items, s.selected.GetUntracked())
	row, column := index/s.columns, index%s.columns
	nextRow := (row + delta + rows) % rows
	next := s.clampToRow(nextRow, column, len(items))
	s.selected.Set(items[next].ID)
}

// clampToRow 把某行某列夹到有效项数内：短末行落到该行最后一项。
func (s *state) clampToRow(row, column, count int) int {
	return min(row*s.columns+column, count-1)
}
