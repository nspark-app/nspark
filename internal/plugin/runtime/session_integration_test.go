//go:build integration

package runtime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// compileSessionSource 只编译本文件内的自制 TSX，不读取或运行用户包。
func compileSessionSource(t *testing.T, source string) string {
	t.Helper()
	code, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(source)}}, "main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func sessionDone(s *Session) bool {
	select {
	case <-s.Done():
		return true
	default:
		return false
	}
}

// TestSessionNativeViewLifecycle 在一个宿主内顺序验证多实例、关闭和 owner 回收。
// 不在一个 Windows 测试进程反复启动真实宿主，也不把多阶段等同于多个窗口用例。
func TestSessionNativeViewLifecycle(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text } from "nsgo";
const n = signal(0);
mount(() => <Text testID="plugin-counter" onPress={() => n.set(n() + 1)}>{String(n())}</Text>);`)
	store, record, _ := sessionFixture(t, code, nil)
	first := newFixtureSession(t, t.Context(), store, record)
	second := newFixtureSession(t, t.Context(), store, record)
	var host *core.Scope
	var active *core.Signal[core.Node]
	var runtime *tsx.ViewRuntime
	var owner *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		host = cx
		node, err := first.Mount(cx)
		if err != nil {
			panic(err)
		}
		active = core.NewSignal[core.Node](cx, node)
		hostCounter := core.NewSignal(cx, 0)
		return core.View{Style: core.Style{Width: core.Pt(320), Height: core.Pt(220)}, Children: []core.Node{
			core.Text{TestID: "session-host", Content: "宿主仍可用"},
			core.Text{TestID: "host-counter", ContentFunc: func() string {
				return fmt.Sprintf("Go 对照：%d", hostCounter.Get())
			}, OnPress: func(core.PressEvent) { hostCounter.Set(hostCounter.Get() + 1) }},
			core.Dynamic(func(*core.Scope) core.Node { return active.Get() }),
		}}
	})
	app.WaitFor("id:plugin-counter", time.Second)
	if got := first.State(); got.Phase != PhaseRunning || got.Err != nil {
		t.Fatalf("running state = %+v", got)
	}
	app.Screenshot("plugin-runtime/before")
	app.Press("id:plugin-counter")
	if got := app.Find("id:plugin-counter").Text; got != "1" {
		t.Fatalf("counter = %q", got)
	}
	app.Advance(100 * time.Millisecond)
	// 先捕获仅插件变化的帧，不能用宿主的重绘掩盖插件帧可能未刷新的问题。
	app.Screenshot("plugin-runtime/plugin-only")
	app.Press("id:host-counter")
	if got := app.Find("id:host-counter").Text; got != "Go 对照：1" {
		t.Fatalf("host counter = %q", got)
	}
	app.Post(func() {
		runtime, owner = first.view, first.owner
		if node, err := first.Mount(host); node != nil || !errors.Is(err, ErrAlreadyMounted) {
			t.Errorf("second Mount = %v, %v", node, err)
		}
	})
	app.Settle()
	// 额外推进原生帧后再截图，模型文字与绘制证据分别核对，不用模型替代像素。
	app.Advance(100 * time.Millisecond)
	if got := app.Find("id:plugin-counter").Text; got != "1" {
		t.Fatalf("counter before screenshot = %q", got)
	}
	app.Screenshot("plugin-runtime/running")

	// Close 是请求，不在后台访问 Scope；等 Done 后视图和运行时必须均消失。
	first.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(first) })
	app.WaitForGone("id:plugin-counter", time.Second)
	if !owner.Disposed() || !runtime.Stopped() || !errors.Is(runtime.Err(), tsx.ErrViewClosed) {
		t.Fatalf("close: owner disposed %v, runtime error %v", owner.Disposed(), runtime.Err())
	}
	if state := first.State(); state.Phase != PhaseClosed || state.Err != nil {
		t.Fatalf("normal closed state = %+v", state)
	}
	first.Close()

	// 新实例从 0 开始；宿主生成的新实例身份不会复用前一实例。
	app.Post(func() {
		if _, err := first.Mount(host); !errors.Is(err, ErrClosed) {
			t.Errorf("closed Mount = %v", err)
		}
		node, err := second.Mount(host)
		if err != nil {
			panic(err)
		}
		active.Set(node)
	})
	app.Settle()
	app.WaitFor("id:plugin-counter", time.Second)
	if got := app.Find("id:plugin-counter").Text; got != "0" {
		t.Fatalf("new instance counter = %q", got)
	}
	if first.Identity().InstanceID == second.Identity().InstanceID {
		t.Fatal("instances share identity")
	}
	app.Post(func() {
		runtime, owner = second.view, second.owner
		owner.Dispose()
	})
	app.Settle()
	waitSessionClosed(t, second)
	app.WaitForGone("id:plugin-counter", time.Second)
	if !runtime.Stopped() || second.State().Err != nil || !owner.Disposed() {
		t.Fatalf("owner disposal state %+v, runtime %v", second.State(), runtime.Err())
	}
	second.Close()
	if app.Find("id:session-host").Text != "宿主仍可用" {
		t.Fatal("plugin disposal removed the host")
	}
	if !reflect.DeepEqual(store.Snapshot(), []catalog.Record{record}) {
		t.Fatal("runtime changed the installation record")
	}
}

// TestSessionSandboxUIModule 验证宿主注册了 nsgo/ui，插件可导入原生 UI 组件并交互。
func TestSessionSandboxUIModule(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, View } from "nsgo";
import { Button } from "nsgo/ui";
const count = signal(0);
mount(() => (
	<View>
		<Text testID="plugin-ui-value">{String(count())}</Text>
		<Button testID="plugin-ui-add" text="增加" onPress={() => count.set(count() + 1)} />
	</View>
));`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitFor("id:plugin-ui-value", time.Second)
	if got := app.Find("id:plugin-ui-value").Text; got != "0" {
		t.Fatalf("value before press = %q", got)
	}
	app.Press("id:plugin-ui-add")
	if got := app.Find("id:plugin-ui-value").Text; got != "1" {
		t.Fatalf("value after press = %q", got)
	}
	if state := s.State(); state.Phase != PhaseRunning || state.Err != nil {
		t.Fatalf("running state = %+v", state)
	}
	s.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
}

// TestSessionScriptFailures 验证加载与事件错误只销毁当前正文，可在同一宿主继续挂载。
func TestSessionScriptFailures(t *testing.T) {
	cases := []struct {
		name, source, marker string
		press                bool
	}{
		{name: "entry", source: `throw new Error("entry-fixture-failure");`, marker: "entry-fixture-failure"},
		{name: "event", source: `import { mount, Text } from "nsgo";
mount(() => <Text testID="plugin-fail" onPress={() => { throw new Error("event-fixture-failure"); }}>触发受控错误</Text>);`,
			marker: "event-fixture-failure", press: true},
	}
	var host *core.Scope
	var active *core.Signal[core.Node]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		host = cx
		active = core.NewSignal[core.Node](cx, nil)
		return core.View{Children: []core.Node{
			core.Text{TestID: "failure-host", Content: "搜索占位"},
			core.Dynamic(func(*core.Scope) core.Node { return active.Get() }),
		}}
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code := compileSessionSource(t, tc.source)
			store, record, _ := sessionFixture(t, code, nil)
			s := newFixtureSession(t, t.Context(), store, record)
			app.Post(func() {
				node, err := s.Mount(host)
				if err != nil {
					panic(err)
				}
				active.Set(node)
			})
			app.Settle()
			if tc.press {
				app.Press("id:plugin-fail")
			}
			app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
			state := s.State()
			if state.Phase != PhaseClosed || state.Err == nil || !strings.Contains(state.Err.Error(), tc.marker) {
				t.Fatalf("script failure state = %+v", state)
			}
			if errors.Is(state.Err, tsx.ErrViewClosed) || errors.Is(state.Err, context.Canceled) {
				t.Fatalf("script failure was reclassified: %v", state.Err)
			}
			assertSessionErrorSnapshot(t, state.Err, tc.marker)
			assertSessionReleased(t, s)
			if tc.press {
				app.WaitForGone("id:plugin-fail", time.Second)
			}
			if app.Find("id:failure-host").Text != "搜索占位" {
				t.Fatal("failed plugin consumed the host")
			}
			s.Close()
			if s.State().Err != state.Err {
				t.Fatal("Close overwrote the original failure")
			}
		})
	}
}

// TestSessionCloseWaitsForGraphDisposal 用图线程屏障证明 Closing 与 Done 的差别。
func TestSessionCloseWaitsForGraphDisposal(t *testing.T) {
	code := compileSessionSource(t, `import { mount, Text } from "nsgo";
mount(() => <Text testID="closing-plugin">待关闭</Text>);`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var runtime *tsx.ViewRuntime
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.Post(func() { runtime = s.view })
	app.Settle()
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	app.Post(func() {
		close(entered)
		<-release
	})
	go func() {
		defer close(finished)
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Error("graph did not reach disposal barrier")
			unblock()
			return
		}
		s.Close()
		if state := s.State(); state.Phase != PhaseClosing || state.Err != nil || sessionDone(s) {
			t.Errorf("before graph disposal: state %+v, done %v", state, sessionDone(s))
		}
		if !runtime.Stopped() {
			t.Error("Close did not interrupt runtime before graph disposal")
		}
		unblock()
	}()
	app.Settle()
	<-finished
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
	app.WaitForGone("id:closing-plugin", time.Second)
	if !errors.Is(runtime.Err(), tsx.ErrViewClosed) || s.State().Err != nil {
		t.Fatalf("normal close: runtime %v, state %+v", runtime.Err(), s.State())
	}
}

// TestSessionCancelDuringLoad 只运行受控空循环，在实际 JS 开始执行后由另一 goroutine 取消。
// 取消有有限等待和外层 go test timeout；不把 NSGo 自带加载超时误认成本会话取消。
func TestSessionCancelDuringLoad(t *testing.T) {
	code := compileSessionSource(t, `for (;;) {}`)
	store, record, _ := sessionFixture(t, code, nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s := newFixtureSession(t, ctx, store, record)
	why := errors.New("controlled cancellation during entry")
	started, finished := make(chan struct{}), make(chan error, 1)
	handles := make(chan *tsx.ViewRuntime, 1)
	go func() {
		select {
		case <-started:
		case <-ctx.Done():
			finished <- fmt.Errorf("host did not enter Mount")
			return
		}
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			s.mu.Lock()
			view := s.view
			s.mu.Unlock()
			if view != nil {
				if ran, ok := view.JSTime(); ok && ran > 0 {
					handles <- view
					cancel(why)
					finished <- nil
					return
				}
			}
			select {
			case <-tick.C:
			case <-deadline.C:
				cancel(why)
				finished <- fmt.Errorf("runtime was not executing before cancellation")
				return
			case <-ctx.Done():
				finished <- fmt.Errorf("parent canceled before execution")
				return
			}
		}
	}()
	var view *tsx.ViewRuntime
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		close(started)
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{
			core.Text{TestID: "load-cancel-host", Content: "宿主响应"}, node,
		}}
	})
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	loadingRuntime := <-handles
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
	if !errors.Is(loadingRuntime.Err(), why) {
		t.Fatalf("runtime lost cancellation reason: %v", loadingRuntime.Err())
	}
	assertSessionErrorSnapshot(t, s.State().Err, why.Error())
	assertSessionReleased(t, s)
	app.Post(func() { view = s.view })
	app.Settle()
	if view != nil || app.Find("id:load-cancel-host").Text != "宿主响应" {
		t.Fatal("loading cancellation retained the runtime or consumed the host")
	}
}

// TestSessionCloseWithoutPlacingBody 验证绑定但未显示不会执行入口，仍有完整关闭 owner。
func TestSessionCloseWithoutPlacingBody(t *testing.T) {
	code := compileSessionSource(t, `throw new Error("an unplaced entry must not execute");`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var owner *core.Scope
	var staleOwnerErr error
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		stale := cx.Child()
		stale.Dispose()
		_, staleOwnerErr = s.Mount(stale)
		if _, err := s.Mount(cx); err != nil {
			panic(err)
		}
		owner = s.owner
		return core.Text{TestID: "unplaced-host", Content: "仅宿主正文"}
	})
	if !errors.Is(staleOwnerErr, ErrInvalidOwner) || s.State().Phase != PhaseStarting {
		t.Fatalf("unplaced state %+v, stale owner %v", s.State(), staleOwnerErr)
	}
	s.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
	if !owner.Disposed() || s.State().Err != nil || app.Find("id:unplaced-host").Text != "仅宿主正文" {
		t.Fatalf("unplaced close state %+v, owner disposed %v", s.State(), owner.Disposed())
	}
}

func TestSessionCancelBeforeRuntimePublication(t *testing.T) {
	code := compileSessionSource(t, `throw new Error("entry must not execute after cancellation");`)
	store, record, _ := sessionFixture(t, code, nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s := newFixtureSession(t, ctx, store, record)
	why := errors.New("cancel after Mount but before placing the body")
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		cancel(why)
		return node
	})
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
	assertSessionErrorSnapshot(t, s.State().Err, why.Error())
	assertSessionReleased(t, s)
}
