//go:build integration

package runtime

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"

	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// TestSessionTitleSearchBridge 运行真实自制 TSX，验证 configure/read/setText 和原生输入。
func TestSessionTitleSearchBridge(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, View, host } from "nsgo";
const events = signal("[]"), status = signal("waiting"), state = signal("");
const received = [];
host.on("titleSearch.query", value => { received.push({kind:"query", ...value}); events.set(JSON.stringify(received)); });
host.on("titleSearch.submit", value => { received.push({kind:"submit", ...value}); events.set(JSON.stringify(received)); });
const read = async () => state.set(JSON.stringify(await host.call("titleSearch.read", {version:1})));
mount(() => <View>
  <Text testID="search-status">{status}</Text><Text testID="search-events">{events}</Text>
  <Text testID="search-read">{state}</Text>
  <Text testID="read-search" onPress={read}>读取</Text>
  <Text testID="configure-search" onPress={async () => {
    await host.call("titleSearch.configure", {version:1, placeholder:"搜索另一插件页…"}); await read();
  }}>配置另一页</Text>
  <Text testID="set-search" onPress={async () => {
    await host.call("titleSearch.setText", {version:1, text:"  程序设置  "}); await read();
  }}>程序设置</Text>
  <Text testID="hide-search" onPress={async () => {
    await host.call("titleSearch.configure", {version:1, placeholder:"隐藏页", visible:false}); await read();
  }}>隐藏</Text>
  <Text testID="show-search" onPress={async () => {
    await host.call("titleSearch.configure", {version:1, placeholder:"恢复页", visible:true}); await read();
  }}>显示</Text>
</View>);
(async () => {
  await host.call("titleSearch.configure", {version:1, placeholder:"搜索插件页…"});
  await read(); status.set("ready");
})().catch(e => status.set(e.code + ":" + e.message));`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var search *titlesearch.Search
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = titlesearch.New(cx)
		if err := s.BindTitleSearch(search); err != nil {
			panic(err)
		}
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{
			search.Node(cx, titlesearch.NodeOptions{TestID: "plugin-title-search", Label: "搜索插件页"}),
			core.Input{TestID: "host-other-input", Style: core.Style{Height: core.Pt(28)}},
			node,
		}}
	})
	app.WaitFor("text:ready", time.Second)
	if state := readTitleSearchState(t, app); !state.Visible || state.Placeholder != "搜索插件页…" || state.Version != 1 {
		t.Fatalf("configured state = %+v", state)
	}
	id := app.Find("id:plugin-title-search").ID
	app.Type("id:plugin-title-search", "a")
	app.Submit("id:plugin-title-search")
	want := []observedSearchEvent{
		{Kind: "query", Version: 1, Text: "a", Query: "a"},
		{Kind: "submit", Version: 1, Text: "a", Query: "a"},
	}
	assertTitleSearchEvents(t, app, want)

	app.Focus("id:host-other-input")
	app.Press("id:configure-search")
	app.Settle()
	if !app.Find("id:host-other-input").Focused {
		t.Fatal("plugin configure stole focus")
	}
	if state := readTitleSearchState(t, app); state.Text != "a" || state.Placeholder != "搜索另一插件页…" {
		t.Fatalf("configure cleared text: %+v", state)
	}
	if app.Find("id:plugin-title-search").ID != id {
		t.Fatal("configure remounted input")
	}

	app.Press("id:set-search")
	app.Settle()
	if state := readTitleSearchState(t, app); state.Text != "  程序设置  " || state.Query != "程序设置" {
		t.Fatalf("setText = %+v", state)
	}
	assertTitleSearchEvents(t, app, want)
	app.Press("id:hide-search")
	app.Settle()
	if app.Exists("id:plugin-title-search") || s.State().Phase != PhaseRunning {
		t.Fatal("hide kept input visible or ended session")
	}
	app.Press("id:show-search")
	app.Settle()
	if input := app.Find("id:plugin-title-search"); input.Text != "  程序设置  " || input.ID != id {
		t.Fatalf("show replaced input: %q, %v", input.Text, input.ID)
	}

	app.Clear("id:plugin-title-search")
	want = append(want, observedSearchEvent{Kind: "query", Version: 1})
	app.WaitUntil(time.Second, func() bool {
		var events []observedSearchEvent
		return json.Unmarshal([]byte(app.Find("id:search-events").Text), &events) == nil && len(events) == len(want)
	})
	assertTitleSearchEvents(t, app, want)
	if nsgotest.Target() == "" {
		// 这段确定性事件序列仅用于 Headless；原生 IMM 使用 Commit，不能用
		// Type/Submit 模拟其最终结果。本分支不代表 Windows IME 实机验收通过。
		app.Compose("id:plugin-title-search", "ni")
		app.Type("id:plugin-title-search", "你")
		app.Submit("id:plugin-title-search")
		app.Press("id:read-search")
		app.Settle()
		if state := readTitleSearchState(t, app); state.Text != "你" || !state.Composing || state.Query != "" {
			t.Fatalf("composition state = %+v", state)
		}
		assertTitleSearchEvents(t, app, want)
		app.Compose("id:plugin-title-search", "")
		want = append(want, observedSearchEvent{Kind: "query", Version: 1, Text: "你", Query: "你"})
		app.WaitUntil(time.Second, func() bool {
			var events []observedSearchEvent
			return json.Unmarshal([]byte(app.Find("id:search-events").Text), &events) == nil && len(events) == len(want)
		})
		assertTitleSearchEvents(t, app, want)
		app.Submit("id:plugin-title-search")
		want = append(want, observedSearchEvent{Kind: "submit", Version: 1, Text: "你", Query: "你"})
		assertTitleSearchEvents(t, app, want)
	}
	if s.State().Phase != PhaseRunning {
		t.Fatalf("bridge stopped session: %+v", s.State())
	}
	s.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
}

// TestSessionTitleSearchNativeIME 使用真正的 IMM Commit，不以 Type/Submit 模拟
// 输入法结果，也不点击读取按钮打断组合；没有输入法时由 NSGo 明确标记跳过。
func TestSessionTitleSearchNativeIME(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生输入法；确定性 IME 序列由 Headless 用例覆盖")
	}
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const received = [], events = signal("[]"), ready = signal("waiting");
host.on("titleSearch.query", value => { received.push({kind:"query", ...value}); events.set(JSON.stringify(received)); });
host.on("titleSearch.submit", value => { received.push({kind:"submit", ...value}); events.set(JSON.stringify(received)); });
mount(() => <Text testID="search-events">{() => ready() + "|" + events()}</Text>);
host.call("titleSearch.configure", {version:1, placeholder:"输入法验证"}).then(() => ready.set("ready"));`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var search *titlesearch.Search
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = titlesearch.New(cx)
		if err := s.BindTitleSearch(search); err != nil {
			panic(err)
		}
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{search.Node(cx), node}}
	})
	app.WaitFor("text:ready|[]", time.Second)
	app.Focus("id:title-search")
	app.Compose("id:title-search", "ni")
	var state titlesearch.State
	app.Post(func() { state, _ = search.Read() })
	app.Settle()
	if !state.Composing || state.Query != "" || app.Find("id:search-events").Text != "ready|[]" {
		t.Fatalf("原生组合期提前发布查询：state=%+v，events=%q", state, app.Find("id:search-events").Text)
	}
	app.Commit("id:title-search", "你")
	app.WaitUntil(time.Second, func() bool {
		return strings.Contains(app.Find("id:search-events").Text, `"query":"你"`)
	})
	app.Post(func() { state, _ = search.Read() })
	app.Settle()
	if state.Composing || state.Text != "你" || state.Query != "你" {
		t.Fatalf("原生 IME 完成没有发布最终输入：%+v", state)
	}
	var events []observedSearchEvent
	readEvents := func() {
		t.Helper()
		text := strings.TrimPrefix(app.Find("id:search-events").Text, "ready|")
		if err := json.Unmarshal([]byte(text), &events); err != nil {
			t.Fatal(err)
		}
	}
	readEvents()
	want := []observedSearchEvent{{Kind: "query", Version: 1, Text: "你", Query: "你"}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("原生 IME 事件 = %#v，期望 %#v", events, want)
	}
	app.Submit("id:title-search")
	readEvents()
	want = append(want, observedSearchEvent{Kind: "submit", Version: 1, Text: "你", Query: "你"})
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("原生明确提交事件 = %#v，期望 %#v", events, want)
	}
}

type observedSearchEvent struct {
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	Text    string `json:"text"`
	Query   string `json:"query"`
}

func assertTitleSearchEvents(t *testing.T, app *nsgotest.App, want []observedSearchEvent) {
	t.Helper()
	app.Settle()
	var got []observedSearchEvent
	if err := json.Unmarshal([]byte(app.Find("id:search-events").Text), &got, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
}

func readTitleSearchState(t *testing.T, app *nsgotest.App) titleSearchState {
	t.Helper()
	var state titleSearchState
	if err := json.Unmarshal([]byte(app.Find("id:search-read").Text), &state, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return state
}

// TestSessionTitleSearchDenials 真正调用 TSX host，拒绝版本/字段/长度及未放行方法。
// 网络仅使用内存 fetcher，任何外连请求都会使测试失败。
func TestSessionTitleSearchDenials(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, Storage, host } from "nsgo";
const output = signal(""); mount(() => <Text testID="search-denials">{output}</Text>);
(async () => {
  const result = {}, attempt = async (name, fn) => {
    try { result[name] = await fn(); } catch(e) { result[name] = e.code ?? e.message; }
  };
  await attempt("initial", () => host.call("titleSearch.read", {version:1}));
  await attempt("available", () => host.available());
  await attempt("params", () => host.params);
  await attempt("unknown", () => host.call("titleSearch.readExtra", {version:1}));
  await attempt("storage-host", () => host.call("Storage.getItem", {key:"sentinel"}));
  await attempt("private", () => host.call("fixture-private", {}));
  await attempt("missing-version", () => host.call("titleSearch.read", {}));
  await attempt("version", () => host.call("titleSearch.read", {version:2}));
  await attempt("case", () => host.call("titleSearch.read", {Version:1}));
  await attempt("read-unknown", () => host.call("titleSearch.read", {version:1, pluginID:"forged"}));
  await attempt("configure-missing", () => host.call("titleSearch.configure", {version:1}));
  await attempt("configure-unknown", () => host.call("titleSearch.configure", {version:1, placeholder:"s", focus:true}));
  await attempt("configure-null", () => host.call("titleSearch.configure", {version:1, placeholder:"s", visible:null}));
  await attempt("placeholder-long", () => host.call("titleSearch.configure", {version:1, placeholder:"😀".repeat(129)}));
  await attempt("text-long", () => host.call("titleSearch.setText", {version:1, text:"😀".repeat(4097)}));
  await attempt("text-missing", () => host.call("titleSearch.setText", {version:1}));
  await attempt("text-unknown", () => host.call("titleSearch.setText", {version:1, text:"s", submit:true}));
  await attempt("text-type", () => host.call("titleSearch.setText", {version:1, text:1}));
  await attempt("storage", () => Storage.getItem("sentinel"));
  await attempt("network", () => fetch("https://blocked.invalid/never-sent"));
  await attempt("boundary-config", () => host.call("titleSearch.configure", {version:1, placeholder:"😀".repeat(128)}));
  await attempt("boundary-text", () => host.call("titleSearch.setText", {version:1, text:"😀".repeat(4096)}));
  // post 使用同一精确 handler，不能放宽参数或方法；正常 post 同样更新输入。
  host.post("titleSearch.setText", {version:1, text:"posted"});
  host.post("titleSearch.readExtra", {version:1});
  await attempt("final", () => host.call("titleSearch.read", {version:1}));
  output.set(JSON.stringify(result));
})().catch(e => output.set(JSON.stringify({unexpected:e.message})));`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var search *titlesearch.Search
	var requests, privateCalls atomic.Int32
	parentHost := core.NewHost()
	parentHost.Handle("fixture-private", func(call *core.HostCall) {
		privateCalls.Add(1)
		call.Resolve("private")
	})
	app := nsgotest.Start(t, tsx.WithFetcher(func(cx *core.Scope) core.Node {
		search = titlesearch.New(cx)
		if err := s.BindTitleSearch(search); err != nil {
			panic(err)
		}
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{search.Node(cx), node}}
	}, func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, fmt.Errorf("search bridge must not reach network")
	}), nsgotest.Host(parentHost), nsgotest.Storage(map[string]string{"sentinel": "private"}))
	app.WaitUntil(3*time.Second, func() bool { return app.Find("id:search-denials").Text != "" })
	var got map[string]any
	if err := json.Unmarshal([]byte(app.Find("id:search-denials").Text), &got); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"missing-version", "version", "case", "read-unknown", "configure-missing", "configure-unknown",
		"configure-null", "placeholder-long", "text-long", "text-missing", "text-unknown", "text-type",
	} {
		if got[name] != TitleSearchInvalidRequest {
			t.Errorf("%s = %v", name, got[name])
		}
	}
	for _, name := range []string{"unknown", "storage-host", "private", "network"} {
		if got[name] != core.CodeAccessDenied {
			t.Errorf("%s = %v", name, got[name])
		}
	}
	if got["storage"] != "tsx: Storage is disabled for this sandbox" || got["available"] != true {
		t.Errorf("storage %v, host available %v", got["storage"], got["available"])
	}
	initial, ok := got["initial"].(map[string]any)
	if !ok || initial["visible"] != false || initial["text"] != "" {
		t.Errorf("unconfigured state = %v", got["initial"])
	}
	params, ok := got["params"].(map[string]any)
	if !ok || len(params) != 0 {
		t.Errorf("inherited host params = %v", got["params"])
	}
	final, ok := got["final"].(map[string]any)
	if !ok || final["text"] != "posted" || final["visible"] != true {
		t.Errorf("post/final state = %v", got["final"])
	}
	boundary, ok := got["boundary-text"].(map[string]any)
	if !ok || boundary["text"] != strings.Repeat("😀", 4096) {
		t.Error("unicode boundary did not round-trip")
	}
	if requests.Load() != 0 || privateCalls.Load() != 0 || s.State().Phase != PhaseRunning {
		t.Fatalf("denials reached service or stopped runtime: %d, %d, %+v", requests.Load(), privateCalls.Load(), s.State())
	}
	s.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
}

// TestSessionTitleSearchCloseIsolation 同一宿主内先后运行，关闭/owner.Dispose 的旧桥不可写新输入。
func TestSessionTitleSearchCloseIsolation(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const value = signal("0"), n = signal(0);
host.on("titleSearch.query", () => n.set(n() + 1));
mount(() => <Text testID="search-isolation-value">{() => value() + ":" + n()}</Text>);
(async () => {
 await host.call("titleSearch.configure", {version:1, placeholder:"隔离输入"});
 await host.call("titleSearch.setText", {version:1, text:"fresh"}); value.set("ready");
})();`)
	store, record, _ := sessionFixture(t, code, nil)
	first := newFixtureSession(t, t.Context(), store, record)
	second := newFixtureSession(t, t.Context(), store, record)
	var host *core.Scope
	var search *titlesearch.Search
	var active *core.Signal[core.Node]
	var firstNode core.Node
	var firstBridge, secondBridge *titleSearchBridge
	var inputID uint64
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		host = cx
		search = titlesearch.New(cx)
		if err := first.BindTitleSearch(search); err != nil {
			panic(err)
		}
		firstBridge = first.titleSearch
		node, err := first.Mount(cx)
		if err != nil {
			panic(err)
		}
		firstNode = node
		active = core.NewSignal[core.Node](cx, &core.View{Children: []core.Node{search.Node(cx), firstNode}})
		return core.View{Children: []core.Node{
			core.Text{TestID: "search-isolation-host", Content: "host"},
			core.Dynamic(func(*core.Scope) core.Node { return active.Get() }),
		}}
	})
	app.WaitFor("text:ready:0", time.Second)
	inputID = uint64(app.Find("id:title-search").ID)
	app.Type("id:title-search", "x")
	app.WaitFor("text:ready:1", time.Second)
	// 同树正文重新放置，不再 Mount 同一会话，不重新创建 Search 或 JS。
	app.Post(func() { active.Set(nil) })
	app.Settle()
	app.Post(func() {
		active.Set(&core.View{Children: []core.Node{search.Node(host), firstNode}})
		if err := first.BindTitleSearch(search); !errors.Is(err, ErrAlreadyMounted) {
			t.Errorf("bind after Mount = %v", err)
		}
	})
	app.Settle()
	app.WaitFor("text:ready:1", time.Second)
	if input := app.Find("id:title-search"); uint64(input.ID) != inputID || input.Text != "freshx" {
		t.Fatalf("reattach lost input: %v, %q", input.ID, input.Text)
	}
	// 关闭重新显示的旧会话也必须释放其 bridge。
	first.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(first) })
	assertTitleSearchReleased(t, first, firstBridge)
	assertClosedTitleSearchHost(t, app, host, firstBridge.host)

	app.Post(func() {
		search = titlesearch.New(host)
		if err := second.BindTitleSearch(search); err != nil {
			panic(err)
		}
		secondBridge = second.titleSearch
		node, err := second.Mount(host)
		if err != nil {
			panic(err)
		}
		active.Set(&core.View{Children: []core.Node{search.Node(host), node}})
	})
	app.Settle()
	app.WaitFor("text:ready:0", time.Second)
	if firstBridge.host == secondBridge.host || uint64(app.Find("id:title-search").ID) == inputID {
		t.Fatal("new run reused old Host or Input")
	}
	app.Post(func() {
		// 即使保留旧 handler 函数，也只能拒绝，不会把引用替换为新 Search。
		firstBridge.handle(&core.HostCall{
			Name: TitleSearchSetTextMethod, Data: map[string]any{"version": 1, "text": "stale"},
		})
	})
	app.Settle()
	if app.Find("id:title-search").Text != "fresh" || app.Find("id:search-isolation-value").Text != "ready:0" {
		t.Fatal("old bridge changed new search")
	}
	app.Post(func() { second.owner.Dispose() })
	app.Settle()
	app.WaitUntil(time.Second, func() bool { return sessionDone(second) })
	assertTitleSearchReleased(t, second, secondBridge)
	assertClosedTitleSearchHost(t, app, host, secondBridge.host)
	if app.Find("id:search-isolation-host").Text != "host" {
		t.Fatal("plugin owner disposal removed host")
	}
}

// TestSessionTitleSearchListenerFailure 由 NSGo 既有事件预算/错误路径回收失败会话。
func TestSessionTitleSearchListenerFailure(t *testing.T) {
	code := compileSessionSource(t, `import { mount, Text, host } from "nsgo";
mount(() => <Text testID="listener-plugin">运行</Text>);
host.on("titleSearch.query", () => { throw new Error("title-search-listener-fixture"); });
host.call("titleSearch.configure", {version:1, placeholder:"触发受控错误"});`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var bridge *titleSearchBridge
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search := titlesearch.New(cx)
		if err := s.BindTitleSearch(search); err != nil {
			panic(err)
		}
		bridge = s.titleSearch
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{
			core.Text{TestID: "listener-host", Content: "宿主保留"}, search.Node(cx), node,
		}}
	})
	app.WaitFor("id:title-search", time.Second)
	app.Type("id:title-search", "a")
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
	assertSessionErrorSnapshot(t, s.State().Err, "title-search-listener-fixture")
	assertTitleSearchReleased(t, s, bridge)
	if !app.Exists("id:listener-host") {
		t.Fatal("listener failure consumed host")
	}
}

// 关闭后 JS 已销毁，改由独立的原生调用者证明三个 handler 均已移除。
func assertClosedTitleSearchHost(t *testing.T, app *nsgotest.App, owner *core.Scope, host *core.Host) {
	t.Helper()
	answers := 0
	app.Post(func() {
		probe := owner.Child()
		probe.Run(func() {
			probe.ProvideHost(host)
			for _, method := range titleSearchMethods() {
				probe.CallHost(method, map[string]any{"version": 1}, func(_ any, err error) {
					answers++
					if !errors.Is(err, core.ErrNoHostHandler) {
						t.Errorf("closed %s = %v", method, err)
					}
					if answers == 3 {
						probe.Dispose()
					}
				})
			}
		})
	})
	app.Settle()
	if answers != 3 {
		t.Fatalf("closed handlers answered %d calls", answers)
	}
}
