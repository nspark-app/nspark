package launcher

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/search"
)

const (
	// PanelWidth 是启动器视觉内容的设计宽度；宿主按实际卡片尺寸约束客户区。
	PanelWidth core.Points = 800
	// PanelMaxHeight 是启动器视觉内容的最大高度；超过后结果区在内部滚动。
	PanelMaxHeight core.Points = 520
	// PanelShadowInset 是使用软件阴影的透明卡片所需的四周留白。
	// Windows 正式启动器使用系统阴影，不在客户区预留或显示这层空白。
	PanelShadowInset core.Points = 28
	// PanelOuterWidth 是视觉宽度加上两侧阴影留白后的实际窗口宽度。
	PanelOuterWidth core.Points = PanelWidth + 2*PanelShadowInset
	// PanelOuterMaxHeight 是视觉最大高度加上两侧阴影留白后的实际窗口最大高度。
	PanelOuterMaxHeight core.Points = PanelMaxHeight + 2*PanelShadowInset
	// openFailedMessage 是打开失败时的固定提示，不包含错误详情或路径。
	openFailedMessage = "打开失败，请稍后重试"
	// pluginUnavailableMessage 表示条目已不在可运行的已启用快照中。
	pluginUnavailableMessage = "插件不可用，请稍后重试"
)

// Options 是启动器视图所需的入口数据与宿主回调。
type Options struct {
	// Index 返回已构建的搜索索引；异步发布时替换快照，不在按键时重新转写。
	Index func() *search.Index
	// LoadPluginIcons 在后台按可见入口 ID 批量读取插件图标，结果仅更新当前网格。
	LoadPluginIcons func(ctx context.Context, ids []string, publish func(id, uri string))
	// Recent 由宿主在应用作用域持有，让新启动器沿用本次运行的最近使用。
	// nil 时视图自行持有；不写磁盘，不改变重启后不恢复会话的约定。
	Recent *core.Signal[[]search.Entry]
	// Open 打开一个选中项，返回错误表示打开失败。
	Open func(search.Entry) error
	// Hide 在空查询下按 Esc 时请求宿主隐藏启动器。
	Hide func()
	// WindowVisible 返回宿主窗口当前是否真实可见。它读取宿主的实际可见状态，
	// 让平台自动失焦隐藏也能清空输入；nil 时不监听。
	WindowVisible func() bool
	// Brand 是搜索栏右侧的品牌标识；nil 时完全不显示。
	Brand *core.SVG
	// OpenSettings 打开同一主面板中的设置模式；nil 时品牌只作展示。
	OpenSettings func()
	// Content 返回当前嵌入内容；nil 表示搜索模式。内容由宿主管理生命周期，
	// 启动器只复用卡片和顶部栏，不拥有安装事务或插件运行资源。
	Content func() *Content
	// SearchMode 在输入节点清理时报告宿主最新模式，区分视觉重建与正文切换。
	SearchMode func() bool
	// CardLayout 在视觉卡片每次布局后报告其窗口坐标；宿主据此调整透明窗口尺寸。
	// 它只观察布局，不拥有卡片内容或窗口生命周期。
	CardLayout func(core.Bounds)
	// Detached 返回窗口是否已从启动器转为独立正文窗口。
	// 独立模式沿用同一棵树和正文节点，只替换窗口外壳。
	Detached func() bool
	// ContextEntries 返回剪贴板内容匹配的入口；空查询且非空时优先展示。
	// 读取其中的信号可在内容变化时让结果区更新。
	ContextEntries func() []search.Entry
	// QueryEntries 返回 over/regex 入口按当前查询文本匹配的结果。
	// 没有剪贴板上下文时才会被调用；同 ID 保留静态名称匹配结果。
	QueryEntries func(string) []search.Entry
	// ClipboardPreview 返回当前剪贴板文字、图片或文件，用于搜索栏内容缩略图。
	ClipboardPreview func() *search.Input
	// ClipboardActive 报告剪贴板是否持有可匹配的文字、图片或文件；为真时即使
	// 没有匹配插件也不回落到最近使用。
	ClipboardActive func() bool
	// ClipboardPending 在后台检查文件或转换图片期间暂缓展示空结果提示。
	ClipboardPending func() bool
	// PasteClipboard 接收手动粘贴的内容快照，已有查询时的纯文本由输入框直接编辑。
	PasteClipboard func(core.PasteEvent)
	// DismissClipboard 清除当前剪贴板粘贴态，回到普通搜索/最近使用。
	DismissClipboard func()
	// OnShown 在窗口从隐藏转为可见时调用，用于重新读取剪贴板内容。
	OnShown func()
	// OnHidden 在窗口隐藏时清理本次唤起的剪贴板快照与待处理任务。
	OnHidden func()
	// OnQuery 在已提交查询变化时调用（空查询包含隐藏复位），宿主据此驱动
	// 主搜索之外的异步动态搜索；视图不等待动态结果，也不阻塞静态匹配。
	OnQuery func(string)
	// DynamicEntries 返回当前查询已经到达的动态结果；读取其中的信号可让
	// 结果区在异步返回时更新。无动态入口或未返回时返回 nil。
	DynamicEntries func() []search.Entry
}

// Content 描述宿主或插件提供的正文及其标题栏内容；嵌入与独立窗口共用该契约。
// 启动器只装配统一外壳，不拥有正文资源、宿主能力或插件权限。
// Body 可使用宿主稳定 Scope 中的 Holder，返回搜索不会销毁正文状态。
type Content struct {
	Title string
	Body  core.Node
	// DetachedTestID 与 DetachedTitleTestID 保持各宿主正文的无头测试选择器。
	DetachedTestID, DetachedTitleTestID string
	// Icon/DetachedActions 供独立标题栏使用；不提供时分别回退通用图标和内嵌动作。
	Icon            *core.SVG
	IconURI         func() string
	DetachedActions core.Node
	Pinned          *core.Signal[bool]
	// BackPress 先处理当前正文的内层 Escape；返回 false 后再调用 Back 离开正文。
	BackPress func() bool
	Actions   core.Node
	// Center 是标题栏中部节点（例如设置搜索框）；nil 时不占位。
	Center core.Node
	Back   func()
	End    func()
	// Detach 请求宿主将当前内容分离；nil 时不注册该快捷键。
	Detach func()
	// FocusBack 让顶部返回按钮在正文挂载时取得焦点；插件运行正文应交给插件控件。
	FocusBack bool
}

// state 保存启动器视图运行期间的可变状态。
type state struct {
	cx   *core.Scope
	opts Options

	// query 只保存已提交搜索词；editing 立即跟随原生编辑，避免受控值回写打断 IME。
	query   *core.Signal[string]
	editing *core.Signal[string]
	// composition 只控制输入区宽度和提示词，不把未提交拼音当作搜索词。
	composition *core.Signal[core.Composition]
	// stopQueryUpdate 取消尚未发布的搜索；仅由图线程及输入 Scope 的清理路径访问。
	stopQueryUpdate func()
	// inputGeneration 在窗口隐藏/恢复时递增，强制释放并重建 Windows 原生输入会话。
	// 这是针对 NSGo 0.5.0 retained RichEdit 的应用侧兼容处理。
	inputGeneration *core.Signal[uint64]
	visibilityKnown bool
	lastVisible     bool
	// selected 保存选中条目的 ID，不再保存行号：入口快照异步发布后顺序可能变化，
	// 按 ID 跟踪可避免选中项悄悄变成另一条实质目标。
	selected *core.Signal[string]
	errMsg   *core.Signal[string]
	// recent 只记录成功打开的入口，按最近打开顺序去重保存。
	recent *core.Signal[[]search.Entry]
	// items 缓存当前查询的匹配结果或最近使用，避免事件处理重复搜索。
	items      *core.Memo[[]search.Entry]
	queryToken *core.Signal[string]
	// expanded 控制结果网格是否展开，查询变化时收起。
	expanded *core.Signal[bool]
	// pinned 记录独立窗口是否置顶；只在分离模式下显示对应按钮。
	pinned *core.Signal[bool]

	// queryRef 用于清空查询或展开结果后把焦点交还搜索框。
	queryRef *core.Ref
	// visible 是当前网格使用的快照，由图线程更新，供键盘事件复用。
	visible []search.Entry
	// active 是最近一次渲染的正文；根作用域快捷键经它读取当前动作，避免
	// 只在头栏注册导致正文输入控件消费按键时收不到分离/结束。
	active *Content

	// metrics 去重实际可用尺寸；搜索栏局部样式、卡片和结果布局按需更新。
	metrics   *core.Memo[layoutMetrics]
	width     core.Points
	columns   int
	maxHeight core.Points
}

// View 构建启动器搜索视图：顶部紧凑搜索栏，下方为可折叠的结果网格。
func View(cx *core.Scope, opts Options) core.Node {
	recent := opts.Recent
	if recent == nil {
		recent = core.NewSignalFunc[[]search.Entry](cx, nil, nil)
	}
	s := &state{
		cx:              cx,
		opts:            opts,
		query:           core.NewSignal(cx, ""),
		editing:         core.NewSignal(cx, ""),
		composition:     core.NewSignal(cx, core.Composition{}),
		inputGeneration: core.NewSignal(cx, uint64(0)),
		selected:        core.NewSignal(cx, ""),
		errMsg:          core.NewSignal(cx, ""),
		recent:          recent,
		expanded:        core.NewSignal(cx, false),
		pinned:          core.NewSignal(cx, false),
		queryRef:        &core.Ref{},
	}
	s.metrics = core.NewMemo(cx, s.calculateMetrics)
	s.items = core.NewMemoFunc(cx, s.matchItems, nil)
	s.queryToken = core.NewSignal(cx, "")
	s.watchVisibility()
	s.bindContentKeys(cx)

	// 正文模式决定可见子树；主题、窗口尺寸与材质只由局部布局/样式绑定读取，
	// 避免外观或报告变化重挂插件正文。选中项仅更新对应 Tile 的样式。
	return core.Dynamic(func(*core.Scope) core.Node {
		var content *Content
		if s.opts.Content != nil {
			content = s.opts.Content()
		}
		s.active = content
		return s.render(content)
	})
}

// render 构建窗口内的视觉卡片。
// 普通启动器保留透明留白与浮动卡片；独立正文窗口改用铺满客户区的普通外壳。
// 头栏、根容器与卡片的形态各自在渲染作用域内切换：分离只重建头栏并更新
// 样式，不重建正文槽位，因此插件控件与输入内容保持不变。
func (s *state) render(content *Content) core.Node {
	// 头栏只因主题或分离形态重建；尺寸由搜索栏局部样式读取，不销毁输入。
	header := core.Dynamic(func(cx *core.Scope) core.Node {
		if s.detached() {
			if content != nil {
				return s.detachedBar(content)
			}
			return s.searchBar(s.colors())
		}
		if content != nil {
			return s.contentBar(s.colors(), content)
		}
		s.bindKeys(cx)
		return s.searchBar(s.colors())
	})
	// 按键属于实际显示的头栏，而不是一直存活的启动器 Scope。设置正文的
	// 方向键和 Tab 交给控件处理；风险弹层、菜单打开时沿用 NSGo 的模态优先级。
	var body core.Node
	if content != nil {
		body = content.Body
	} else {
		body = core.Group{s.errorLine(), core.Dynamic(s.results)}
	}

	rootStyle := func() core.Style {
		// 背景只在卡片绘制一层；父容器保持透明，避免材质主题叠层被重复合成。
		if s.detached() {
			// 独立窗口不再有浮动卡片外观，正文占满整个客户区。
			return core.Style{Direction: core.Column, FlexGrow: 1}
		}
		if !desktop.Transparent(s.cx) {
			return core.Style{Direction: core.Column, Width: core.Pt(s.cardWidth())}
		}
		// 阴影留在窗口内，窗口边缘由阴影自然结束，而不是被裁掉。
		return core.Style{Padding: core.All(PanelShadowInset), Direction: core.Column}
	}
	cardStyle := func() core.Style {
		colors := s.colors()
		background := WindowSurfaceBackground(s.cx, colors.background)
		if s.detached() {
			return core.Style{Direction: core.Column, FlexGrow: 1, Background: background, Overflow: core.Hidden}
		}
		if !desktop.Transparent(s.cx) {
			return core.Style{Direction: core.Column, Width: core.Pt(s.cardWidth()), Background: background, Overflow: core.Hidden}
		}
		return core.Style{
			Width:        core.Pt(s.cardWidth()),
			Direction:    core.Column,
			Background:   background,
			CornerRadius: windowRadius,
			// 描边与阴影都绘制在布局之外，落在透明窗口的留白里。
			OutlineWidth: cardOutlineWidth,
			OutlineColor: colors.border,
			Shadows: []core.BoxShadow{{
				Offset: core.Point{Y: cardShadowOffsetY},
				Blur:   cardShadowBlur,
				Color:  colors.shadow,
			}},
			Overflow: core.Hidden,
		}
	}
	return core.View{
		TestID: "launcher-surface", StyleFunc: rootStyle,
		Children: []core.Node{
			core.View{
				TestID: "launcher-panel", OnLayout: s.opts.CardLayout, StyleFunc: cardStyle,
				// WindowPointerPainted 也把接收指针的视图计入命中。材质背景可全透明，
				// 因此卡片显式监听悬停；不注册 OnPress，不抢子控件点击或键盘焦点。
				// 外层无监听，卡片外的阴影留白仍然穿透；描边/阴影本身不计入命中。
				OnMouseEnter: func(core.MouseEvent) {},
				Children:     []core.Node{header, body},
			},
		},
	}
}

// cardWidth 在局部样式内响应工作区和原生装饰变化，不依赖搜索结果先行布局。
func (s *state) cardWidth() core.Points {
	return s.metrics.Get().width
}

// detached 返回当前窗口是否已转为独立正文窗口。
func (s *state) detached() bool {
	return s.opts.Detached != nil && s.opts.Detached()
}

// bindContentKeys 在启动器根作用域注册正文快捷键，使正文内的输入控件
// 获得焦点时仍能收到分离与结束按键。没有正文时这些处理器不消费按键。
// 返回事件先交给菜单、下拉和其它覆盖层；只有它们没有消费 Escape
// 时先转交正文内层导航，再离开正文；不使用会抢走覆盖层 Escape 的 KeyAlways。
func (s *state) bindContentKeys(cx *core.Scope) {
	cx.OnBackPress(func() bool {
		content := s.active
		if content == nil {
			return false
		}
		if content.BackPress != nil && content.BackPress() {
			return true
		}
		if content.Back == nil {
			return false
		}
		content.Back()
		return true
	})
	cx.OnKeyWith("ctrl+d", core.KeyOptions{When: core.KeyAlways}, func() {
		if content := s.active; content != nil && content.Detach != nil {
			content.Detach()
		}
	})
	cx.OnKeyWith("ctrl+q", core.KeyOptions{When: core.KeyAlways}, func() {
		if content := s.active; content != nil && content.End != nil {
			content.End()
		}
	})
}

// detachedBar 沿用统一独立标题栏；只有已实现的正文操作与置顶工具。
func (s *state) detachedBar(content *Content) core.Node {
	detached := *content
	actions := detached.DetachedActions
	if actions == nil {
		actions = detached.Actions
	}
	detached.DetachedActions = core.Group{actions}
	detached.Pinned = s.pinned
	return DetachedHeaderForContent(s.cx, &detached)
}

// bindKeys 注册结果导航与 Esc 按键。
// 四方向像 ZTools 一样在网格内导航并允许长按；文本输入控件保持焦点，
// 由 KeyAlways 保证方向键不会先被输入框的光标移动消费。
func (s *state) bindKeys(cx *core.Scope) {
	always := core.KeyOptions{When: core.KeyAlways}
	repeat := core.KeyOptions{When: core.KeyAlways, Repeat: true}
	cx.OnKeyWith("left", repeat, func() { s.move(-1) })
	cx.OnKeyWith("right", repeat, func() { s.move(1) })
	cx.OnKeyWith("down", repeat, func() { s.moveVertical(1) })
	cx.OnKeyWith("up", repeat, func() { s.moveVertical(-1) })
	cx.OnKeyWith("tab", always, func() { s.move(1) })
	cx.OnKeyWith("shift+tab", always, func() { s.move(-1) })
	cx.OnKeyWith("escape", always, s.escape)
}

// watchVisibility 监听宿主窗口的真实可见状态：窗口一旦隐藏就清空输入并收起结果，
// 但保留最近使用。清空不聚焦任何控件，避免隐藏后重新抢回前台。
func (s *state) watchVisibility() {
	if s.opts.WindowVisible == nil {
		return
	}

	s.cx.Effect(func() {
		visible := s.opts.WindowVisible()
		if !s.visibilityKnown {
			s.visibilityKnown = true
			s.lastVisible = visible
			if !visible {
				s.inputGeneration.Set(s.inputGeneration.GetUntracked() + 1)
				s.resetForHide()
			} else if s.opts.OnShown != nil {
				s.opts.OnShown()
			}
			return
		}
		if visible == s.lastVisible {
			return
		}
		s.lastVisible = visible
		s.inputGeneration.Set(s.inputGeneration.GetUntracked() + 1)
		if !visible {
			s.resetForHide()
			if s.opts.OnHidden != nil {
				s.opts.OnHidden()
			}
		} else if s.opts.OnShown != nil {
			s.opts.OnShown()
		}
	})
}

// resetForHide 复位只属于当前唤起会话的输入状态，最近使用保持不动。
// 不调用 Focus：隐藏路径的清空不应把前台抢回来。
func (s *state) resetForHide() {
	s.cancelQueryUpdate()
	// 读状态用 Untracked，避免在可见性 effect 中额外订阅查询等信号。
	if s.query.GetUntracked() == "" && s.editing.GetUntracked() == "" &&
		s.composition.GetUntracked() == (core.Composition{}) && s.errMsg.GetUntracked() == "" && !s.expanded.GetUntracked() {
		return
	}

	s.cx.Batch(func() {
		s.query.Set("")
		if s.opts.OnQuery != nil {
			s.opts.OnQuery("")
		}
		s.queryToken.Set("")
		s.editing.Set("")
		s.composition.Set(core.Composition{})
		s.selected.Set(firstItemID(s.recent.GetUntracked()))
		s.errMsg.Set("")
		s.expanded.Set(false)
	})
}

// inputChanged 立即跟随编辑值，但不把 Windows 先于组合通知发出的拼音用于搜索。
func (s *state) inputChanged(cx *core.Scope, text string) {
	s.editing.Set(text)
	s.scheduleQueryUpdate(cx)
}

// bindPaste 在当前输入节点内跟踪 UTF-16 选区，不让旧窗口的光标影响新会话。
func (s *state) bindPaste(field *core.Input) {
	if s.opts.PasteClipboard == nil {
		return
	}
	end := core.UTF16Len(s.editing.GetUntracked())
	selection := core.TextRange{Start: end, End: end}
	field.OnSelectionChange = func(value core.TextRange) { selection = value }
	// Windows 同一次粘贴可能同时报告路径文本和文件，统一接管以免重复插入。
	field.PasteBehavior = core.PasteReport
	field.OnPaste = func(event core.PasteEvent) {
		if s.composition.GetUntracked().Composing {
			return
		}
		text := s.editing.GetUntracked()
		hasAttachment := len(event.URIs) > 0 || len(event.Files) > 0
		if !hasAttachment && text == "" && strings.TrimSpace(event.Text) == "" {
			return
		}
		if hasAttachment || text == "" {
			s.opts.PasteClipboard(event)
			s.errMsg.Set("")
			s.expanded.Set(false)
			s.selected.Set(firstItemID(s.items.GetUntracked()))
			return
		}

		// 与 NSGo 的 Windows 单行编辑一致，去掉末尾换行并把其余换行替换为空格。
		insert := strings.TrimRight(event.Text, "\r\n")
		if insert == "" {
			return
		}
		insert = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(insert)
		left := core.UTF16Offset(text, min(selection.Start, selection.End))
		right := core.UTF16Offset(text, max(selection.Start, selection.End))
		field.OnChange(text[:left] + insert + text[right:])
		caret := core.UTF16Len(text[:left]) + core.UTF16Len(insert)
		selection = core.TextRange{Start: caret, End: caret}
		field.Ref.SetSelection(caret, caret)
	}
}

// compositionChanged 只跟随公开组合状态；最终文本始终取自 OnChange，不猜测候选内容。
func (s *state) compositionChanged(cx *core.Scope, value core.Composition) {
	s.composition.Set(value)
	s.scheduleQueryUpdate(cx)
}

// scheduleQueryUpdate 把搜索发布合并到下一显示帧，而不是猜测两条原生事件的队列时机。
// NSGo 0.5.0 Windows 的帧由同一 UI 线程发出，晚于当前 IME 消息内的文本与组合通知。
// 只有搜索延后一帧，Input 的受控值仍同步跟随；没有轮询、定时器或持续帧循环。
func (s *state) scheduleQueryUpdate(cx *core.Scope) {
	if s.composition.GetUntracked().Composing {
		s.cancelQueryUpdate()
		return
	}
	if s.stopQueryUpdate != nil || s.editing.GetUntracked() == s.query.GetUntracked() {
		return
	}
	s.stopQueryUpdate = cx.RequestAnimationFrame(func(time.Time) {
		s.stopQueryUpdate = nil
		if !s.composition.GetUntracked().Composing && s.editing.GetUntracked() != s.query.GetUntracked() {
			s.changeQuery(s.editing.GetUntracked())
		}
	})
}

// cancelQueryUpdate 在隐藏、清空和 Input 卸载时使旧会话的发布闭包失效。
func (s *state) cancelQueryUpdate() {
	if s.stopQueryUpdate != nil {
		s.stopQueryUpdate()
		s.stopQueryUpdate = nil
	}
}

// changeQuery 重置展开状态与错误，并选中新结果的首项。
func (s *state) changeQuery(text string) {
	s.cx.Batch(func() {
		s.query.Set(text)
		if s.opts.OnQuery != nil {
			s.opts.OnQuery(text)
		}
		s.queryToken.Set(text)
		s.selected.Set(firstItemID(s.items.GetUntracked()))
		s.errMsg.Set("")
		s.expanded.Set(false)
	})
}

// escape 在查询非空时清空查询，否则请求宿主隐藏启动器。
func (s *state) escape() {
	// 只要输入框里有字符（包括空白）就清空，空输入才交给宿主隐藏。
	if s.editing.GetUntracked() != "" || s.query.GetUntracked() != "" {
		s.cancelQueryUpdate()
		s.editing.Set("")
		s.changeQuery("")
		s.queryRef.Focus()
		return
	}

	// 输入为空时，先退出剪贴板粘贴态，再由下一次 Esc 隐藏窗口。
	if s.clipboardActive() && s.dismissClipboard() {
		return
	}

	if s.opts.Hide != nil {
		s.opts.Hide()
	}
}

// clipboardActive 报告当前是否处于剪贴板粘贴态。
func (s *state) clipboardActive() bool {
	return s.opts.ClipboardActive != nil && s.opts.ClipboardActive()
}

// dismissClipboard 清除剪贴板粘贴态并回到最近使用；宿主未接线时返回 false。
func (s *state) dismissClipboard() bool {
	if s.opts.DismissClipboard == nil {
		return false
	}
	s.opts.DismissClipboard()
	s.selected.Set(firstItemID(s.recent.GetUntracked()))
	return true
}

// backspaceDismiss 在空输入下把回退键用于退出粘贴态。
// OnKeyPress 在文本插入前报告 "Backspace"，此时不能依赖编辑值已改变。
func (s *state) backspaceDismiss(key string) {
	if key != "Backspace" || !s.clipboardActive() {
		return
	}
	if s.editing.GetUntracked() != "" || s.query.GetUntracked() != "" {
		return
	}
	s.dismissClipboard()
}

// currentItems 为显示帧之前到达的导航/提交键同步最新已确认编辑，不能打开旧查询的结果。
// 组合期间不发布编辑；Windows 会先完成同一输入消息的组合报告，再处理后续按键。
func (s *state) currentItems() []search.Entry {
	if s.composition.GetUntracked().Composing {
		return nil
	}
	s.cancelQueryUpdate()
	if text := s.editing.GetUntracked(); text != s.query.GetUntracked() {
		s.changeQuery(text)
	}
	items := s.items.GetUntracked()
	return items[:s.visibleCount(len(items), s.expanded.GetUntracked())]
}

// openSelected 打开当前查询的选中项，不依赖上一帧结果树的缓存。
func (s *state) openSelected() {
	items := s.currentItems()
	if index := selectedIndex(items, s.selected.GetUntracked()); index >= 0 {
		s.open(items[index])
	}
}

// open 调用宿主的真实打开回调，并只在成功时记录最近使用。
func (s *state) open(entry search.Entry) {
	if s.opts.Open == nil {
		return
	}

	// 宿主成功打开后通常会隐藏窗口。把打开与记录放进同一批，让隐藏触发的复位
	// 在最近使用更新之后执行，从而选中新的首项而不是旧的首项。
	s.cx.Batch(func() {
		if err := s.opts.Open(entry); err != nil {
			// 固定文案避免把错误对象中的路径等细节展示给用户。
			message := openFailedMessage
			if entry.Kind == search.Plugin {
				message = pluginUnavailableMessage
			}
			s.errMsg.Set(message)
			return
		}

		s.errMsg.Set("")
		// 动态结果与内容匹配结果只属于当前上下文，不能进入跨查询复用的
		// 最近使用列表；否则再次打开会带上已过期的剪贴板或查询文本。
		if entry.Dynamic == nil && entry.Input == nil {
			s.remember(entry)
		}
	})
}

// remember 把成功打开的入口移到最近使用首位，并按 ID 去重。
func (s *state) remember(entry search.Entry) {
	recent := s.recent.GetUntracked()
	next := make([]search.Entry, 0, len(recent)+1)
	next = append(next, entry)
	for _, item := range recent {
		if item.ID != entry.ID {
			next = append(next, item)
		}
	}

	s.recent.Set(next)
}

// matchItems 订阅查询正在使用的数据源：入口索引或最近使用。
func (s *state) matchItems() []search.Entry {
	query := s.query.Get()
	// 剪贴板里有图片/文件时，内容入口构成当前匹配上下文：空查询全部展示，
	// 输入后只在该上下文中按名称/关键词过滤，和 ZTools 的粘贴态一致。
	if s.opts.ContextEntries != nil {
		if entries := s.opts.ContextEntries(); len(entries) > 0 {
			if strings.TrimSpace(query) == "" {
				return entries
			}
			return search.NewIndex(entries).Match(query)
		}
		// 有内容但没有声明该类型的插件：保持粘贴态，不退回最近使用。
		if s.clipboardActive() {
			return nil
		}
	}
	if strings.TrimSpace(query) == "" {
		return s.recent.Get()
	}
	var items []search.Entry
	if s.opts.Index != nil {
		items = s.opts.Index().Match(query)
	}
	items = s.withQueryEntries(items, query)
	return s.withDynamic(items)
}

// withQueryEntries 在静态名称匹配之后追加 over/regex 文本内容匹配。
// 同 ID 保留已有静态条目，避免重复展示同一个入口。
func (s *state) withQueryEntries(items []search.Entry, query string) []search.Entry {
	if s.opts.QueryEntries == nil {
		return items
	}
	matched := s.opts.QueryEntries(query)
	if len(matched) == 0 {
		return items
	}
	seen := make(map[string]struct{}, len(items)+len(matched))
	for _, item := range items {
		seen[item.ID] = struct{}{}
	}
	merged := slices.Clone(items)
	for _, item := range matched {
		if _, ok := seen[item.ID]; ok {
			continue
		}
		seen[item.ID] = struct{}{}
		merged = append(merged, item)
	}

	return merged
}

// withDynamic 把异步返回的动态结果追加到静态匹配之后。
// 同一 ID 只保留静态条目；动态结果由宿主按查询序号保证不与当前查询错位。
func (s *state) withDynamic(items []search.Entry) []search.Entry {
	if s.opts.DynamicEntries == nil {
		return items
	}
	dynamic := s.opts.DynamicEntries()
	if len(dynamic) == 0 {
		return items
	}
	seen := make(map[string]struct{}, len(items)+len(dynamic))
	for _, entry := range items {
		seen[entry.ID] = struct{}{}
	}
	merged := items
	for _, entry := range dynamic {
		if _, ok := seen[entry.ID]; ok {
			continue
		}
		seen[entry.ID] = struct{}{}
		merged = append(merged, entry)
	}
	return merged
}

// selectedIndex 按 ID 定位选中项。ID 在可见范围外时回到首项，空列表返回 -1。
func selectedIndex(items []search.Entry, id string) int {
	if len(items) == 0 {
		return -1
	}
	if index := slices.IndexFunc(items, func(item search.Entry) bool { return item.ID == id }); index >= 0 {
		return index
	}
	return 0
}

// firstItemID 返回首个条目的 ID，列表为空时返回空字符串。
func firstItemID(items []search.Entry) string {
	if len(items) == 0 {
		return ""
	}
	return items[0].ID
}
