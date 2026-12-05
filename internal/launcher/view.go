package launcher

import (
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/search"
)

const (
	// PanelWidth 是启动器面板的设计宽度；宿主以 FitContent 打开面板时使用。
	PanelWidth core.Points = 800
	// PanelMaxHeight 是启动器面板的最大高度；超过后结果区在内部滚动。
	PanelMaxHeight core.Points = 520
	// openFailedMessage 是打开失败时的固定提示，不包含错误详情或路径。
	openFailedMessage = "打开失败，请稍后重试"
)

// Options 是启动器视图所需的入口数据与宿主回调。
type Options struct {
	// Entries 返回当前可搜索的入口快照，包括应用与系统设置。
	// 每次匹配都重新读取，让异步发布的新快照无需重建视图即可生效；
	// 为 nil 时视为空源。
	Entries func() []search.Entry
	// Open 打开一个选中项，返回错误表示打开失败。
	Open func(search.Entry) error
	// Hide 在空查询下按 Esc 时请求宿主隐藏启动器。
	Hide func()
	// Brand 是搜索栏右侧的品牌标识；nil 时完全不显示，也不承担任何点击行为。
	Brand *core.SVG
}

// state 保存启动器视图运行期间的可变状态。
type state struct {
	cx   *core.Scope
	opts Options

	query *core.Signal[string]
	// selected 保存选中条目的 ID，不再保存行号：入口快照异步发布后顺序可能变化，
	// 按 ID 跟踪可避免选中项悄悄变成另一条实质目标。
	selected *core.Signal[string]
	errMsg   *core.Signal[string]
	// recent 只记录成功打开的入口，按最近打开顺序去重保存。
	recent *core.Signal[[]search.Entry]
	// items 缓存当前查询的匹配结果或最近使用，避免事件处理重复搜索。
	items *core.Memo[[]search.Entry]
	// expanded 控制结果网格是否展开，查询变化时收起。
	expanded *core.Signal[bool]

	// queryRef 用于清空查询或展开结果后把焦点交还搜索框。
	queryRef *core.Ref
	// visible 是当前网格使用的快照，由图线程更新，供键盘事件复用。
	visible []search.Entry

	// width、columns 与 maxHeight 是当前环境下的布局参数，由 layout 在每次渲染前重算。
	width     core.Points
	columns   int
	maxHeight core.Points
}

// View 构建启动器搜索视图：顶部紧凑搜索栏，下方为可折叠的结果网格。
func View(cx *core.Scope, opts Options) core.Node {
	s := &state{
		cx:       cx,
		opts:     opts,
		query:    core.NewSignal(cx, ""),
		selected: core.NewSignal(cx, ""),
		errMsg:   core.NewSignal(cx, ""),
		recent:   core.NewSignalFunc[[]search.Entry](cx, nil, nil),
		expanded: core.NewSignal(cx, false),
		queryRef: &core.Ref{},
	}
	s.items = core.NewMemoFunc(cx, s.matchItems, nil)
	s.bindKeys()

	// 外观与显示器信息变化时重建整体布局；选中项等交互状态不在此依赖内，
	// 因此选中变化只会更新对应 Tile 的样式，不会重建结果元素。
	return core.Dynamic(func(*core.Scope) core.Node {
		s.layout()
		return s.render()
	})
}

// render 按当前调色板与布局构建根面板。
func (s *state) render() core.Node {
	colors := s.colors()
	return core.View{
		TestID: "launcher-panel",
		Style: core.Style{
			Width:        core.Pt(s.width),
			Direction:    core.Column,
			Background:   colors.background,
			CornerRadius: windowRadius,
			Overflow:     core.Hidden,
		},
		Children: []core.Node{
			s.searchBar(colors),
			s.errorLine(),
			core.Dynamic(s.results),
		},
	}
}

// bindKeys 注册结果导航与 Esc 按键。
// 左右方向键不注册，保留给搜索框移动光标。
func (s *state) bindKeys() {
	always := core.KeyOptions{When: core.KeyAlways}
	s.cx.OnKeyWith("down", core.KeyOptions{When: core.KeyAlways, Repeat: true}, func() { s.moveVertical(1) })
	s.cx.OnKeyWith("up", core.KeyOptions{When: core.KeyAlways, Repeat: true}, func() { s.moveVertical(-1) })
	s.cx.OnKeyWith("tab", always, func() { s.move(1) })
	s.cx.OnKeyWith("shift+tab", always, func() { s.move(-1) })
	s.cx.OnKeyWith("escape", always, s.escape)
}

// changeQuery 重置展开状态与错误，并选中新结果的首项。
func (s *state) changeQuery(text string) {
	s.cx.Batch(func() {
		s.query.Set(text)
		s.selected.Set(firstItemID(s.items.GetUntracked()))
		s.errMsg.Set("")
		s.expanded.Set(false)
	})
}

// escape 在查询非空时清空查询，否则请求宿主隐藏启动器。
func (s *state) escape() {
	// 只要输入框里有字符（包括空白）就清空，空输入才交给宿主隐藏。
	if s.query.GetUntracked() != "" {
		s.changeQuery("")
		s.queryRef.Focus()
		return
	}

	if s.opts.Hide != nil {
		s.opts.Hide()
	}
}

// openSelected 打开当前选中的可见结果。
func (s *state) openSelected() {
	if index := selectedIndex(s.visible, s.selected.GetUntracked()); index >= 0 {
		s.open(s.visible[index])
	}
}

// open 调用宿主的真实打开回调，并只在成功时记录最近使用。
func (s *state) open(entry search.Entry) {
	if s.opts.Open == nil {
		return
	}
	if err := s.opts.Open(entry); err != nil {
		// 固定文案避免把错误对象中的路径等细节展示给用户。
		s.errMsg.Set(openFailedMessage)
		return
	}

	s.errMsg.Set("")
	s.remember(entry)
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
	if s.opts.Entries == nil {
		return nil
	}
	return search.Match(s.opts.Entries(), query)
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
