// Package titlesearch 提供宿主共享的标题栏搜索状态与原生输入，不持有插件或窗口。
package titlesearch

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/ui"
)

const (
	// 上限按 Unicode 码点计算，不按字节或 UTF-16 截断。
	MaxTextRunes        = 4096
	MaxPlaceholderRunes = 128
)

var (
	ErrClosed        = errors.New("titlesearch: search is closed")
	ErrInvalidText   = errors.New("titlesearch: invalid text")
	ErrInvalidConfig = errors.New("titlesearch: invalid configuration")
)

// State 是宿主的值快照；组合期 Text 可变化，Query 等待编辑完成。
type State struct {
	Text        string `json:"text"`
	Query       string `json:"query"`
	Composing   bool   `json:"composing"`
	Placeholder string `json:"placeholder"`
	Visible     bool   `json:"visible"`
}

// EventKind 区分查询变化与明确提交，程序化设置不伪造用户事件。
type EventKind uint8

const (
	EventQuery EventKind = iota + 1
	EventSubmit
)

// Event 只携带值；IME 组合期不发查询，结束后只发布最终编辑。
type Event struct {
	Kind  EventKind
	Text  string
	Query string
}

// Search 的信号与输入操作必须在创建它的图线程调用，不应复制。
// Closed 和监听解除函数可从任意 goroutine 调用。每次插件运行需独立 Search。
type Search struct {
	owner       *core.Scope
	holderOwner *core.Scope
	text        *core.Signal[string]
	query       *core.Signal[string]
	placeholder *core.Signal[string]
	visible     *core.Signal[bool]
	isComposing bool
	isClosed    atomic.Bool
	// 原生 RichEdit 先报告文本后报告组合；帧内合并可等待这两个通知收敛。
	queryPending bool
	queryStop    func()
	// 插件标题栏在同树重放时共用 Holder；独立设置窗口各自拥有 Search。
	holder *core.Holder
	key    *core.Key[*Search]

	// 监听登记单独同步，允许会话 Close 立即断开监听，不跨线程操作信号。
	mu        sync.Mutex
	listeners map[*listener]struct{}
}

type listener struct{ fn func(Event) }

// New 在指定 Scope 下创建默认隐藏的搜索；nil 或已销毁的 Scope 返回 nil。
func New(cx *core.Scope) *Search {
	if cx == nil || cx.Disposed() {
		return nil
	}
	s := &Search{owner: cx, listeners: map[*listener]struct{}{}, key: core.NewKey[*Search]("title-search-owner", nil)}
	cx.Run(func() {
		s.key.Provide(cx, s)
		s.text = core.NewSignal(cx, "")
		s.query = core.NewSignal(cx, "")
		s.placeholder = core.NewSignal(cx, "")
		s.visible = core.NewSignal(cx, false)
		cx.Cleanup(func() {
			s.cancelQuery()
			s.isClosed.Store(true)
			s.mu.Lock()
			defer s.mu.Unlock()
			clear(s.listeners)
		})
	})
	return s
}

// SetPage 仅在占位符或可见性真的变化时清空查询；相同页面配置幂等。
// 插件页内配置变化使用 Configure，材质、主题和尺寸变化不应调用 SetPage。
func (s *Search) SetPage(placeholder string, visible bool) error {
	if s.Closed() {
		return ErrClosed
	}
	changed := s.placeholder.GetUntracked() != placeholder || s.visible.GetUntracked() != visible
	var err error
	// 页面配置与清空在同一 commit 中发布，不让新页面短暂看到旧查询。
	s.owner.Batch(func() {
		if err = s.Configure(placeholder, visible); err != nil {
			return
		}
		if changed {
			s.cancelQuery()
			s.isComposing = false
			err = s.SetText("")
		}
	})
	return err
}

// Configure 更新配置而不清文本、不请求焦点；隐藏后仍保留文本与原生节点。
func (s *Search) Configure(placeholder string, visible bool) error {
	if s.Closed() {
		return ErrClosed
	}
	if err := validate(map[string]any{"placeholder": placeholder, "visible": visible}, true); err != nil {
		return ErrInvalidConfig
	}
	s.owner.Batch(func() {
		s.placeholder.Set(placeholder)
		s.visible.Set(visible)
	})
	return nil
}

// Query 响应式读取已完成编辑的查询，去掉首尾空白，组合期不改变筛选。
func (s *Search) Query() string {
	if s.Closed() {
		return ""
	}
	return strings.TrimSpace(s.query.Get())
}

// Read 返回不建立响应式订阅的宿主快照。
func (s *Search) Read() (State, error) {
	if s.Closed() {
		return State{}, ErrClosed
	}
	return State{
		Text: s.text.GetUntracked(), Query: strings.TrimSpace(s.query.GetUntracked()), Composing: s.isComposing,
		Placeholder: s.placeholder.GetUntracked(), Visible: s.visible.GetUntracked(),
	}, nil
}

// SetText 设置有界文本，不发编辑/提交事件，避免插件程序化更新形成回馈循环。
// 组合期原生 Input 暂存 Value，Query 与原生显示等待组合结束。
func (s *Search) SetText(text string) error {
	if s.Closed() {
		return ErrClosed
	}
	if err := validate(text, false); err != nil {
		return ErrInvalidText
	}
	s.cancelQuery()
	s.owner.Batch(func() {
		s.text.Set(text)
		if !s.isComposing {
			s.query.Set(text)
		}
	})
	return nil
}

// Closed 可从任意 goroutine 检查，不代替其他方法的图线程约束。
func (s *Search) Closed() bool {
	return s == nil || s.owner == nil || s.isClosed.Load() || s.owner.Disposed()
}

// Close 关闭搜索并解除所有宿主监听；可从任意 goroutine 调用，不触碰图状态。
func (s *Search) Close() {
	if s == nil || !s.isClosed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	clear(s.listeners)
	s.mu.Unlock()
}

// Owns 检查 Scope 是否属于创建 Search 的宿主作用域，供会话挂载拒绝跨图绑定。
// 必须在 cx 的图线程调用；不向插件暴露 Scope。
func (s *Search) Owns(cx *core.Scope) bool {
	if s.Closed() || cx == nil || cx.Disposed() {
		return false
	}
	var owns bool
	cx.Run(func() { owns = s.key.Use(cx) == s })
	return owns
}

// Listen 登记宿主内部监听，不向 TSX 注册 Go 函数。
// 返回的解除函数幂等且线程安全，不等待已开始的回调；回调需检查自己的生命周期。
func (s *Search) Listen(fn func(Event)) (func(), error) {
	if s.Closed() || fn == nil {
		return nil, ErrClosed
	}
	l := &listener{fn: fn}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Closed() {
		return nil, ErrClosed
	}
	s.listeners[l] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.listeners, l)
	}, nil
}

// NodeOptions 定制测试标识和无障碍名称，不授予插件焦点控制。
type NodeOptions struct {
	TestID string
	Label  string
}

// Node 在首次传入的稳定 Scope 中保留原生 Input，同树重放沿用同一节点。
// 一个 Search 只绑定该 Scope；设置跨窗由宿主新建 Search 并恢复值，不移动 Holder。
// 可见性与主题通过属性更新；根 FlexGrow 可收缩，不强制固定宽度。
func (s *Search) Node(cx *core.Scope, options ...NodeOptions) core.Node {
	if s.Closed() || cx == nil || !cx.HasTree() {
		return nil
	}
	if s.holderOwner != nil && s.holderOwner != cx || !s.Owns(cx) {
		return nil
	}
	holder := s.holder
	if holder == nil {
		s.holderOwner = cx
		option := NodeOptions{TestID: "title-search", Label: "搜索"}
		if len(options) > 0 {
			if options[0].TestID != "" {
				option.TestID = options[0].TestID
			}
			if options[0].Label != "" {
				option.Label = options[0].Label
			}
		}
		holder = core.NewHolder(cx, func(inner *core.Scope) core.Node {
			return s.input(inner, option)
		})
		s.holder = holder
	}
	return core.View{
		Style: core.Style{
			Direction: core.Row, FlexGrow: 1, FlexShrink: core.Shrink(1),
			MinWidth: core.Pt(0), Height: core.Pt(28),
		},
		StyleFunc: func() core.Style {
			if !s.visible.Get() {
				return core.Style{Display: core.DisplayNone}
			}
			return core.Style{}
		},
		Children: []core.Node{holder.Place()},
	}
}

func (s *Search) input(cx *core.Scope, option NodeOptions) core.Node {
	colors := ui.ColorsOf(cx)
	return core.Input{
		TestID: option.TestID, Label: option.Label, Role: core.RoleSearchField,
		Value: s.text.Get, PlaceholderFunc: s.placeholder.Get,
		// 原生上界按 UTF-16，双倍上限不误伤补充平面字符；最终仍校验码点上限。
		MaxLength: 2 * MaxTextRunes, ReturnKeyType: core.ReturnKeySearch,
		SubmitBehavior: core.SubmitBehaviorSubmit,
		OnChange: func(text string) {
			if s.Closed() || !s.visible.GetUntracked() {
				return
			}
			if err := validate(text, false); err != nil {
				return
			}
			// Text 立即跟随编辑，但 Query 等下一帧：RichEdit 会在同轮文本
			// 通知之后才报告 composing=true，不能在这里直接发查询。
			s.text.Set(text)
			s.scheduleQuery()
		},
		OnCompositionChange: func(c core.Composition) {
			if s.Closed() {
				return
			}
			wasComposing := s.isComposing
			s.isComposing = c.Composing
			if c.Composing {
				s.cancelQuery()
				return
			}
			// 最终 OnChange 可能先于结束通知到达，只在合成结束后发布最终文本。
			if wasComposing {
				s.scheduleQuery()
			}
		},
		OnSubmit: func(text string) {
			if s.Closed() || s.isComposing || !s.visible.GetUntracked() {
				return
			}
			// 快速 Enter 先完成待发布查询，再发送 submit；程序 SetText 不伪造编辑。
			s.publishQuery()
			if err := s.SetText(text); err == nil {
				s.emit(Event{Kind: EventSubmit, Text: text, Query: strings.TrimSpace(text)})
			}
		},
		Style: core.Style{
			FlexGrow: 1, FlexShrink: core.Shrink(1), MinWidth: core.Pt(0),
			Height: core.Pt(28), Padding: core.Symmetric(0, 10), CornerRadius: 6, FontSize: 12,
		},
		StyleFunc: func() core.Style {
			return core.Style{
				Background: colors.Text().Faded(0.04), Color: colors.Text(), PlaceholderColor: colors.Muted(),
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.Accent()},
			}
		},
	}
}

// scheduleQuery 将原生编辑合并到下一帧，等待同轮 IME 通知，不启动常驻任务。
func (s *Search) scheduleQuery() {
	if s.Closed() || s.isComposing {
		return
	}
	s.queryPending = true
	if s.queryStop != nil {
		return
	}
	s.owner.Run(func() {
		s.queryStop = s.owner.RequestAnimationFrame(func(time.Time) {
			s.queryStop = nil
			s.publishQuery()
		})
	})
}

func (s *Search) cancelQuery() {
	if s.queryStop != nil {
		s.queryStop()
		s.queryStop = nil
	}
	s.queryPending = false
}

func (s *Search) publishQuery() {
	pending := s.queryPending
	s.cancelQuery()
	if !pending || s.Closed() || s.isComposing || !s.visible.GetUntracked() {
		return
	}
	text := s.text.GetUntracked()
	s.query.Set(text)
	s.emit(Event{Kind: EventQuery, Text: text, Query: strings.TrimSpace(text)})
}

func (s *Search) emit(event Event) {
	s.mu.Lock()
	listeners := make([]func(Event), 0, len(s.listeners))
	for l := range s.listeners {
		listeners = append(listeners, l.fn)
	}
	s.mu.Unlock()
	for _, fn := range listeners {
		fn(event)
	}
}

var searchSchemas = sync.OnceValues(func() (map[bool]*jsonschema.Resolved, error) {
	schemas := map[bool]*jsonschema.Schema{
		false: {Type: "string", MaxLength: jsonschema.Ptr(MaxTextRunes)},
		true: {
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"placeholder": {Type: "string", MaxLength: jsonschema.Ptr(MaxPlaceholderRunes)},
				"visible":     {Type: "boolean"},
			},
			Required:             []string{"placeholder", "visible"},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		},
	}
	resolved := map[bool]*jsonschema.Resolved{}
	for kind, schema := range schemas {
		value, err := schema.Resolve(nil)
		if err != nil {
			return nil, err
		}
		resolved[kind] = value
	}
	return resolved, nil
})

func validate(value any, isConfig bool) error {
	// v2 编码拒绝非法 UTF-8，schema 负责 Unicode 长度和结构校验。
	if _, err := json.Marshal(value); err != nil {
		return err
	}
	schemas, err := searchSchemas()
	if err != nil {
		return err
	}
	return schemas[isConfig].Validate(value)
}
