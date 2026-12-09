package titlesearch

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func TestMain(m *testing.M) { nsgotest.Main(m) }

// TestSearchPageAndConfiguration 约束切页幂等、页内配置保留输入与默认隐藏。
func TestSearchPageAndConfiguration(t *testing.T) {
	var search *Search
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = New(cx)
		return search.Node(cx)
	})
	if app.Exists("id:title-search") {
		t.Fatal("unconfigured search is visible")
	}
	app.Post(func() {
		if err := search.SetPage("搜索页面…", true); err != nil {
			t.Error(err)
		}
	})
	app.Settle()
	app.Type("id:title-search", "  alpha  ")
	// 查询在下一帧合并原生文本/IME 通知，不能用 Settle 代替推进显示帧。
	app.WaitUntil(time.Second, func() bool {
		var value string
		app.Post(func() { value = search.Query() })
		app.Settle()
		return value == "alpha"
	})
	var query string
	app.Post(func() {
		query = search.Query()
		if err := search.SetPage("搜索页面…", true); err != nil {
			t.Error(err)
		}
	})
	app.Settle()
	if query != "alpha" || app.Find("id:title-search").Text != "  alpha  " {
		t.Fatalf("idempotent page changed query %q or text", query)
	}
	app.Post(func() {
		if err := search.Configure("新占位符", false); err != nil {
			t.Error(err)
		}
	})
	app.Settle()
	if app.Exists("id:title-search") {
		t.Fatal("hidden search is visible")
	}
	app.Post(func() { _ = search.Configure("新占位符", true) })
	app.Settle()
	if got := app.Find("id:title-search").Text; got != "  alpha  " {
		t.Fatalf("configure cleared input: %q", got)
	}
	app.Post(func() { _ = search.SetPage("另一页面", true) })
	app.Settle()
	if got := app.Find("id:title-search").Text; got != "" {
		t.Fatalf("page switch retained %q", got)
	}
}

// TestSearchInputIMEAndSubmit 只在组合结束发布查询，提交与程序化更新分开。
func TestSearchInputIMEAndSubmit(t *testing.T) {
	var search *Search
	events := []Event{}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = New(cx)
		_, err := search.Listen(func(event Event) { events = append(events, event) })
		if err != nil {
			panic(err)
		}
		_ = search.Configure("输入", true)
		return search.Node(cx)
	})
	app.Compose("id:title-search", "ni")
	app.Type("id:title-search", "你")
	var state State
	var query string
	app.Post(func() {
		state, _ = search.Read()
		query = search.Query()
	})
	app.Settle()
	if !state.Composing || state.Text != "你" || query != "" || len(events) != 0 {
		t.Fatalf("composition leaked query: state %+v, query %q, events %v", state, query, events)
	}
	app.Submit("id:title-search")
	if len(events) != 0 {
		t.Fatalf("composition submit emitted %v", events)
	}
	app.Compose("id:title-search", "")
	app.WaitUntil(time.Second, func() bool { return len(events) == 1 })
	if !reflect.DeepEqual(events, []Event{{Kind: EventQuery, Text: "你", Query: "你"}}) {
		t.Fatalf("composition end events = %v", events)
	}
	app.Submit("id:title-search")
	if len(events) != 2 || events[1] != (Event{Kind: EventSubmit, Text: "你", Query: "你"}) {
		t.Fatalf("submit events = %v", events)
	}
	app.Post(func() {
		if err := search.SetText("  程序设置  "); err != nil {
			t.Error(err)
		}
		query = search.Query()
	})
	app.Settle()
	if len(events) != 2 || query != "程序设置" || app.Find("id:title-search").Text != "  程序设置  " {
		t.Fatalf("programmatic set: query %q, events %v", query, events)
	}
}

// TestSearchStableInput 验证样式、尺寸、隐藏与同树重新放置不会重建 Input。
func TestSearchStableInput(t *testing.T) {
	var search *Search
	var host *core.Scope
	var place *core.Signal[core.Node]
	var material *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		host = cx
		search = New(cx)
		_ = search.Configure("输入", true)
		place = core.NewSignal[core.Node](cx, search.Node(cx, NodeOptions{TestID: "stable-search", Label: "标题搜索"}))
		material = core.NewSignal(cx, false)
		return core.View{
			Style: core.Style{Direction: core.Row, FlexGrow: 1},
			StyleFunc: func() core.Style {
				if material.Get() {
					return core.Style{Background: core.RGB(0xCCCCCC)}
				}
				return core.Style{}
			},
			Children: []core.Node{
				core.Input{TestID: "other", Style: core.Style{Width: core.Pt(60), Height: core.Pt(28)}},
				core.Dynamic(func(*core.Scope) core.Node { return place.Get() }),
			},
		}
	}, nsgotest.Size(420, 100), nsgotest.Idiom(core.IdiomDesktop))
	app.Type("id:stable-search", "abc")
	app.Select("id:stable-search", 1, 2)
	app.Compose("id:stable-search", "ni")
	first := app.Find("id:stable-search")
	id, selection, width := first.ID, first.Selection, first.Bounds().Size.Width
	app.Post(func() { material.Set(true) })
	app.Settle()
	app.SetEnvironment(core.Environment{Dark: true, Idiom: core.IdiomDesktop})
	app.Resize(240, 100)
	current := app.Find("id:stable-search")
	if current.ID != id || current.Text != "abc" || current.Selection != selection || !current.Focused || current.Composing != "ni" {
		t.Fatalf("style/resize replaced input or focus: %+v", current)
	}
	if current.Bounds().Size.Width >= width || current.Bounds().Size.Width > 180 {
		t.Fatalf("input did not shrink: before %v, after %v", width, current.Bounds().Size.Width)
	}
	app.Compose("id:stable-search", "")
	app.Settle()
	app.Focus("id:other")
	app.Post(func() { _ = search.Configure("改占位符", true) })
	app.Settle()
	if !app.Find("id:other").Focused {
		t.Fatal("configure stole focus")
	}
	app.Post(func() { _ = search.Configure("改占位符", false) })
	app.Settle()
	app.Post(func() { _ = search.Configure("改占位符", true) })
	app.Settle()
	if app.Find("id:stable-search").ID != id {
		t.Fatal("visibility replaced input")
	}
	app.Post(func() { place.Set(nil) })
	app.Settle()
	if app.Exists("id:stable-search") {
		t.Fatal("removed place still visible")
	}
	app.Post(func() { place.Set(search.Node(host)) })
	app.Settle()
	if current := app.Find("id:stable-search"); current.ID != id || current.Text != "abc" {
		t.Fatalf("reattach replaced input: id %v, text %q", current.ID, current.Text)
	}
}

// TestSearchTextBeforeComposition 复现 RichEdit 的文本先到顺序，只有最终完成
// 才可改变 Query/发布事件；页面切换与 Close 必须取消待发布的显示帧。
func TestSearchTextBeforeComposition(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("确定性平台事件顺序由 Headless 注入，真实 IMM 由运行时专项覆盖")
	}
	var search *Search
	events := []Event{}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = New(cx)
		_ = search.Configure("搜索", true)
		_, err := search.Listen(func(e Event) { events = append(events, e) })
		if err != nil {
			panic(err)
		}
		return search.Node(cx)
	})
	id := app.Find("id:title-search").ID
	// 同一原生消息先报告文本，后报告组合状态，不能让中间值进入 Query。
	app.Report(nsgotest.Event{Kind: nsgotest.EventChangeText, ID: id, Text: "ni", Count: 1})
	app.Report(nsgotest.Event{Kind: nsgotest.EventCompositionChange, ID: id, Text: "ni"})
	app.Advance(time.Second / 30)
	var state State
	app.Post(func() { state, _ = search.Read() })
	app.Settle()
	if state.Text != "ni" || !state.Composing || state.Query != "" || len(events) != 0 {
		t.Fatalf("未完成拼音泄露为查询：state=%+v，events=%v", state, events)
	}
	app.Report(nsgotest.Event{Kind: nsgotest.EventChangeText, ID: id, Text: "你", Count: 2})
	app.Report(nsgotest.Event{Kind: nsgotest.EventCompositionChange, ID: id, Finished: true})
	app.Advance(time.Second / 30)
	app.Post(func() { state, _ = search.Read() })
	app.Settle()
	if state.Composing || state.Query != "你" || len(events) != 1 || events[0].Query != "你" {
		t.Fatalf("最终输入未发布一次：state=%+v，events=%v", state, events)
	}
	app.Type("id:title-search", "late")
	app.Post(func() { _ = search.SetPage("另一页", true) })
	app.Settle()
	app.Advance(time.Second / 30)
	if len(events) != 1 || app.Find("id:title-search").Text != "" {
		t.Fatal("切页未取消旧查询的待发布帧")
	}
	app.Type("id:title-search", "closing")
	search.Close()
	app.Advance(time.Second / 30)
	if len(events) != 1 || !search.Closed() {
		t.Fatal("关闭后仍发布迟到查询")
	}
}

func TestSearchBoundsAndDisposal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		valid bool
	}{
		{name: "empty", valid: true},
		{name: "unicode boundary", text: strings.Repeat("😀", MaxTextRunes), valid: true},
		{name: "unicode overflow", text: strings.Repeat("😀", MaxTextRunes+1)},
		{name: "invalid utf8", text: "a\xff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := core.NewRoot(core.RootOptions{})
			defer root.Dispose()
			search := New(root)
			err := search.SetText(tc.text)
			if (err == nil) != tc.valid {
				t.Fatalf("SetText = %v", err)
			}
			if tc.valid && search.Query() != tc.text {
				t.Fatal("valid text did not round-trip")
			}
		})
	}
	root := core.NewRoot(core.RootOptions{})
	search := New(root)
	if err := search.Configure(strings.Repeat("中", MaxPlaceholderRunes), true); err != nil {
		t.Fatal(err)
	}
	if err := search.Configure(strings.Repeat("中", MaxPlaceholderRunes+1), true); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("placeholder overflow = %v", err)
	}
	calls := 0
	remove, err := search.Listen(func(Event) { calls++ })
	if err != nil {
		t.Fatal(err)
	}
	remove()
	remove()
	root.Dispose()
	if !search.Closed() || !errors.Is(search.SetText("late"), ErrClosed) || search.Query() != "" {
		t.Fatal("disposed search still usable")
	}
	if _, err := search.Listen(func(Event) {}); !errors.Is(err, ErrClosed) {
		t.Fatalf("disposed Listen = %v", err)
	}
	if _, err := search.Read(); !errors.Is(err, ErrClosed) || calls != 0 {
		t.Fatalf("disposed Read = %v; calls %d", err, calls)
	}
	if New(nil) != nil {
		t.Fatal("New(nil) is usable")
	}
}
