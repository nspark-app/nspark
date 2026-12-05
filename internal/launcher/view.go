package launcher

import (
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/search"
)

const (
	// resultHeight 是单个结果行的固定高度，用于按行计算选中项滚动位置。
	resultHeight core.Points = 52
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
}

// state 保存启动器视图运行期间的可变状态。
type state struct {
	cx    *core.Scope
	opts  Options
	query *core.Signal[string]
	// selected 保存选中条目的 ID，不再保存行号：入口快照异步发布后顺序可能变化，
	// 按 ID 跟踪可避免选中项悄悄变成另一条实质目标。
	selected *core.Signal[string]
	errMsg   *core.Signal[string]
	// recent 只记录成功打开的入口，按最近打开顺序去重保存。
	recent *core.Signal[[]search.Entry]
	// queryRef 用于清空查询后把焦点交还搜索框。
	queryRef *core.Ref
	// scrollRef 指向结果滚动区域，用于保持选中项可见。
	scrollRef *core.Ref
	// offset 是结果列表当前的纵向滚动偏移。
	offset core.Points
}

// View 构建启动器搜索视图：顶部搜索框，下方为匹配结果或最近使用。
func View(cx *core.Scope, opts Options) core.Node {
	s := &state{
		cx:        cx,
		opts:      opts,
		query:     core.NewSignal(cx, ""),
		selected:  core.NewSignal(cx, ""),
		errMsg:    core.NewSignal(cx, ""),
		recent:    core.NewSignalFunc[[]search.Entry](cx, nil, nil),
		queryRef:  &core.Ref{},
		scrollRef: &core.Ref{},
	}
	s.bindKeys()

	return core.View{
		Class: "flex-1 bg-white",
		Children: []core.Node{
			core.View{
				Class: "shrink-0 px-3 py-2",
				Children: []core.Node{
					core.Input{
						TestID:         "launcher-query",
						Role:           core.RoleSearchField,
						Label:          "搜索应用和设置",
						Placeholder:    "搜索应用和设置",
						AutoFocus:      true,
						Value:          s.query.Get,
						OnChange:       s.changeQuery,
						OnSubmit:       func(string) { s.openSelected() },
						SubmitBehavior: core.SubmitBehaviorSubmit,
						Ref:            s.queryRef,
						Style:          core.Style{Height: core.Pt(44)},
					},
				},
			},
			s.errorLine(),
			core.Dynamic(s.results),
		},
	}
}

// bindKeys 注册结果导航与 Esc 按键。
// 左右方向键不注册，保留给搜索框移动光标。
func (s *state) bindKeys() {
	always := core.KeyOptions{When: core.KeyAlways}
	s.cx.OnKeyWith("down", core.KeyOptions{When: core.KeyAlways, Repeat: true}, func() { s.move(1) })
	s.cx.OnKeyWith("up", core.KeyOptions{When: core.KeyAlways, Repeat: true}, func() { s.move(-1) })
	s.cx.OnKeyWith("tab", always, func() { s.move(1) })
	s.cx.OnKeyWith("shift+tab", always, func() { s.move(-1) })
	s.cx.OnKeyWith("escape", always, s.escape)
}

// changeQuery 处理搜索框输入变化：重置选择、清空错误并回到结果顶部。
func (s *state) changeQuery(text string) {
	// 查询变化后选择回到新结果的首项，按 ID 记录以便快照更新后仍定位到它。
	selected := firstItemID(s.itemsFor(text, s.recent.GetUntracked()))
	s.cx.Batch(func() {
		s.query.Set(text)
		s.selected.Set(selected)
		s.errMsg.Set("")
	})
	s.offset = 0
	s.scrollRef.ScrollTo(core.Point{}, false)
}

// move 按循环方式移动选中项；列表为空时不改变选择。
func (s *state) move(delta int) {
	items := s.currentItems()
	if len(items) == 0 {
		return
	}

	current := s.selectedIndex(items)
	next := (current + delta) % len(items)
	if next < 0 {
		next += len(items)
	}

	s.selected.Set(items[next].ID)
	s.reveal(next)
}

// escape 在查询非空时清空查询，否则请求宿主隐藏启动器。
func (s *state) escape() {
	// 只要输入框里有字符（包括空白）就清空，空输入才交给宿主隐藏。
	if s.query.GetUntracked() != "" {
		// 清空查询后展示最近使用，选择随之回到其首项。
		selected := firstItemID(s.recent.GetUntracked())
		s.cx.Batch(func() {
			s.query.Set("")
			s.selected.Set(selected)
			s.errMsg.Set("")
		})
		s.offset = 0
		s.scrollRef.ScrollTo(core.Point{}, false)
		s.queryRef.Focus()
		return
	}

	if s.opts.Hide != nil {
		s.opts.Hide()
	}
}

// openSelected 打开当前选中的结果。
func (s *state) openSelected() {
	items := s.currentItems()
	index := s.selectedIndex(items)
	if index < 0 {
		return
	}

	s.open(items[index])
}

// selectedIndex 返回选中条目在 items 中的位置。
//
// 选中项按 ID 记录，因此入口快照异步发布并重新排序后仍定位到同一入口；
// 当前 ID 不在结果中时回到首项，列表为空时返回 -1。
func (s *state) selectedIndex(items []search.Entry) int {
	if len(items) == 0 {
		return -1
	}

	id := s.selected.GetUntracked()
	for index, item := range items {
		if item.ID == id {
			return index
		}
	}
	return 0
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

// currentItems 返回当前应展示的结果；空查询使用最近使用记录。
func (s *state) currentItems() []search.Entry {
	return s.itemsFor(s.query.GetUntracked(), s.recent.GetUntracked())
}

// itemsFor 按查询过滤入口；空查询返回最近使用。
func (s *state) itemsFor(query string, recent []search.Entry) []search.Entry {
	if strings.TrimSpace(query) == "" {
		return recent
	}

	return search.Match(s.entries(), query)
}

// entries 读取当前入口快照；nil 来源视为空源。
func (s *state) entries() []search.Entry {
	if s.opts.Entries == nil {
		return nil
	}
	return s.opts.Entries()
}

// firstItemID 返回首个条目的 ID，列表为空时返回空字符串。
func firstItemID(items []search.Entry) string {
	if len(items) == 0 {
		return ""
	}
	return items[0].ID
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
			Class:  "shrink-0 px-4 py-1",
			Children: []core.Node{
				core.Text{Class: "text-xs text-red-600", Content: message},
			},
		}
	})
}

// results 构建结果区：匹配结果、最近使用或空状态。
func (s *state) results(*core.Scope) core.Node {
	query := s.query.Get()
	// 即使空查询也读取入口快照；当来源是信号时订阅其变化，异步发布后自动重建。
	entries := s.entries()
	// 空查询才订阅最近使用，避免查询态下记录变化重建结果列表。
	var items []search.Entry
	if strings.TrimSpace(query) == "" {
		items = s.recent.Get()
	} else {
		items = search.Match(entries, query)
	}
	// 订阅选中项信号；选中项按 ID 解析，快照重新排序后高亮仍跟随同一入口。
	s.selected.Get()
	selected := s.selectedIndex(items)
	if len(items) == 0 {
		return core.View{
			TestID: "launcher-empty",
			Class:  "px-5 py-4",
			Children: []core.Node{
				core.Text{Class: "text-sm text-zinc-500", Content: emptyMessage(query)},
			},
		}
	}

	rows := make([]core.Node, 0, len(items))
	for index, entry := range items {
		rows = append(rows, s.resultRow(entry, index == selected))
	}

	return core.Scroll{
		Ref:      s.scrollRef,
		TestID:   "launcher-results",
		Role:     core.RoleListbox,
		Label:    listLabel(query),
		Class:    "flex-1 px-3",
		OnScroll: s.trackScroll,
		Children: rows,
	}
}

// resultRow 构建单个结果项；selected 由结果区按当前快照解析后传入。
func (s *state) resultRow(entry search.Entry, selected bool) core.Node {
	return core.View{
		Role:     core.RoleOption,
		Label:    entry.Title,
		Selected: func() bool { return selected },
		NoFocus:  true,
		OnPress:  func(core.PressEvent) { s.open(entry) },
		ClassFunc: func() string {
			if selected {
				return "flex-row items-center px-3 rounded-md bg-zinc-100"
			}
			return "flex-row items-center px-3 rounded-md hover:bg-zinc-50"
		},
		Style: core.Style{Height: core.Pt(resultHeight)},
		Children: []core.Node{
			core.Text{
				Class:    "text-sm font-medium text-zinc-900",
				Content:  entry.Title,
				MaxLines: 1,
			},
		},
	}
}

// trackScroll 记录结果列表的滚动偏移，供选中项可见性计算使用。
func (s *state) trackScroll(event core.ScrollEvent) {
	s.offset = event.Offset.Y
}

// reveal 在选中项超出可视区域时滚动列表，使其保持可见。
func (s *state) reveal(index int) {
	viewport, ok := s.scrollRef.Bounds()
	if !ok || viewport.Size.Height <= 0 {
		return
	}

	first := max(0, int(s.offset/resultHeight))
	visible := max(1, int(viewport.Size.Height/resultHeight))
	switch {
	case index < first:
		s.scrollTo(index)
	case index >= first+visible:
		s.scrollTo(index - visible + 1)
	}
}

// scrollTo 把指定行滚动到结果区顶部。
func (s *state) scrollTo(row int) {
	offset := core.Points(max(0, row)) * resultHeight
	s.offset = offset
	s.scrollRef.ScrollTo(core.Point{Y: offset}, false)
}

// emptyMessage 返回空状态文案：默认页与搜索无结果分别提示。
func emptyMessage(query string) string {
	if strings.TrimSpace(query) == "" {
		return "暂无最近使用"
	}
	return "未找到匹配结果"
}

// listLabel 返回结果列表的可访问名称。
func listLabel(query string) string {
	if strings.TrimSpace(query) == "" {
		return "最近使用"
	}
	return "搜索结果"
}
