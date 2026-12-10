package launcher

import (
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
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
}

// Content 是主面板当前展示的正文及其顶部导航；正文可以由宿主嵌入，
// 也可以来自已启用的插件会话，启动器本身不拥有这些资源。
// Body 可使用宿主稳定 Scope 中的 Holder，返回搜索不会销毁正文状态。
type Content struct {
	Title string
	Body  core.Node
	// Icon/DetachedActions 供独立标题栏使用；不提供时分别回退通用图标和内嵌动作。
	Icon            *core.SVG
	DetachedActions core.Node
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
	actions := content.DetachedActions
	if actions == nil {
		actions = content.Actions
	}
	tools := make([]core.Node, 0, 2)
	if actions != nil {
		tools = append(tools, actions)
	}
	tools = append(tools, s.pinButton())
	return DetachedHeader(s.cx, DetachedHeaderOptions{
		TestID: "plugin-detached-header", TitleTestID: "plugin-detached-title",
		Title: content.Title, Icon: content.Icon, Extra: content.Center, Actions: tools,
	})
}

// pinButton 使用紧凑图标及响应式状态，切换置顶不重挂按钮或抢走焦点。
func (s *state) pinButton() core.Node {
	return base.Button{
		TestID: "plugin-detached-pin",
		LabelFunc: func() string {
			if s.pinned.Get() {
				return "取消置顶"
			}
			return "置顶窗口"
		},
		Selected: s.pinned.Get,
		Desktop:  core.DesktopViewProps{WindowDrag: core.WindowDragOff},
		StyleFunc: func() core.Style {
			style := TitlebarToolStyle(s.cx)
			if s.pinned.Get() {
				style.Color = core.RGB(0x006BE0)
				if s.cx.Env().Dark() {
					style.Color = core.RGB(0x76B9FF)
				}
				style.Background = style.Color.Faded(0.12)
			}
			return style
		},
		OnPress: func(core.PressEvent) { s.togglePin() },
		Children: []core.Node{core.Icon{SVG: titlebarPinIcon,
			Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}},
	}
}

// togglePin 在普通与浮动窗口层级间切换，并在当前按钮上反映状态。
func (s *state) togglePin() {
	pinned := !s.pinned.GetUntracked()
	s.pinned.Set(pinned)
	level := desktop.WindowLevelNormal
	if pinned {
		level = desktop.WindowLevelFloating
	}
	desktop.SetWindowLevel(s.cx, level)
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

	if s.opts.Hide != nil {
		s.opts.Hide()
	}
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
		s.remember(entry)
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
	if strings.TrimSpace(query) == "" {
		return s.recent.Get()
	}
	if s.opts.Index == nil {
		return nil
	}
	return s.opts.Index().Match(query)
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
