package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

type fakeNoUIEntrySession struct {
	*fakePluginSession
	completed    chan struct{}
	completeOnce sync.Once
}

func newFakeNoUIEntrySession() *fakeNoUIEntrySession {
	return &fakeNoUIEntrySession{
		fakePluginSession: newFakePluginSessionNode(nil),
		completed:         make(chan struct{}),
	}
}

func (f *fakeNoUIEntrySession) EntryCompleted() <-chan struct{} { return f.completed }

func (f *fakeNoUIEntrySession) complete() {
	f.completeOnce.Do(func() { close(f.completed) })
}

type noUIEntryHarness struct {
	app     *nsgotest.App
	host    *noUIEntryHost
	record  catalog.Record
	opened  chan *fakeNoUIEntrySession
	mounted int
	failure string
}

func startNoUIEntryHarness(t *testing.T, opener noUIEntryOpener) *noUIEntryHarness {
	t.Helper()
	h := &noUIEntryHarness{
		record: pluginSearchRecord(t, "dev.fixture.no-ui", true),
		opened: make(chan *fakeNoUIEntrySession, maxConcurrentNoUIEntries),
	}
	h.record.Manifest.Entries = []manifest.Entry{{Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone}}
	if opener == nil {
		opener = func(context.Context, catalog.Record, pluginEntryPayload, pluginPermissionSnapshot) (pluginSession, error) {
			session := newFakeNoUIEntrySession()
			h.opened <- session
			return session, nil
		}
	}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.host = newNoUIEntryHost(cx, nil, opener, func(pluginSession) (*core.Window, error) {
			h.mounted++
			return nil, nil
		})
		h.host.onError = func(message string) { h.failure = message }
		cx.Cleanup(h.host.Close)
	}, testDesktopEnvironment())

	return h
}

func (h *noUIEntryHarness) start(t *testing.T) error {
	t.Helper()
	var err error
	h.app.Post(func() {
		err = h.host.Start(h.record, pluginEntryPayload{code: "quick", runWithoutUI: true}, pluginPermissionSnapshot{})
	})
	h.app.Settle()

	return err
}

func (h *noUIEntryHarness) taskCount(t *testing.T) int {
	t.Helper()
	var count int
	h.app.Post(func() { count = len(h.host.tasks) })
	h.app.Settle()

	return count
}

func (h *noUIEntryHarness) mountCount(t *testing.T) int {
	t.Helper()
	var count int
	h.app.Post(func() { count = h.mounted })
	h.app.Settle()

	return count
}

func (h *noUIEntryHarness) waitTaskCount(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := h.taskCount(t); got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no-UI task count = %d, want %d", h.taskCount(t), want)
}

func (h *noUIEntryHarness) waitMountCount(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := h.mountCount(t); got == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no-UI session mounts = %d, want %d", h.mountCount(t), want)
}

func (h *noUIEntryHarness) session(t *testing.T) *fakeNoUIEntrySession {
	t.Helper()
	select {
	case session := <-h.opened:
		return session
	case <-time.After(2 * time.Second):
		t.Fatal("no-UI session did not open")
		return nil
	}
}

func TestNoUIEntryPreservesRevokedGrants(test *testing.T) {
	opened := make(chan []string, 1)
	harness := startNoUIEntryHarness(test, func(_ context.Context, _ catalog.Record, _ pluginEntryPayload, permissions pluginPermissionSnapshot) (pluginSession, error) {
		opened <- permissions.granted
		return nil, errPluginNoUIUnavailable
	})
	harness.record.Manifest.Capabilities = []string{"plugin.storage"}
	var startErr error
	harness.app.Post(func() {
		startErr = harness.host.Start(harness.record, pluginEntryPayload{code: "quick", runWithoutUI: true}, pluginPermissionSnapshot{granted: []string{}})
	})
	harness.app.Settle()
	if startErr != nil {
		test.Fatal(startErr)
	}
	select {
	case grants := <-opened:
		if grants == nil || len(grants) != 0 {
			test.Fatalf("撤销全部能力后必须传递显式空名单，实际为 %#v", grants)
		}
	case <-time.After(2 * time.Second):
		test.Fatal("未收到无界面入口的授权快照")
	}
	harness.waitTaskCount(test, 0)
}

func TestNoUIEntryCompletesAndReleasesSession(t *testing.T) {
	h := startNoUIEntryHarness(t, nil)
	if err := h.start(t); err != nil {
		t.Fatal(err)
	}
	session := h.session(t)
	h.waitTaskCount(t, 1)
	h.waitMountCount(t, 1)

	session.complete()
	h.waitTaskCount(t, 0)
	if h.failure != "" {
		t.Fatalf("正常完成被记为失败：%q", h.failure)
	}
	select {
	case <-session.Done():
	default:
		t.Fatal("completed no-UI session was not closed")
	}
}

func TestNoUIEntryTimeoutCancelsOpeningSession(t *testing.T) {
	opener := func(ctx context.Context, _ catalog.Record, _ pluginEntryPayload, _ pluginPermissionSnapshot) (pluginSession, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	h := startNoUIEntryHarness(t, opener)
	h.app.Post(func() { h.host.timeout = 10 * time.Millisecond })
	h.app.Settle()
	if err := h.start(t); err != nil {
		t.Fatal(err)
	}
	h.waitTaskCount(t, 0)
	if got := h.mountCount(t); got != 0 {
		t.Fatalf("timed out opening session was mounted %d times", got)
	}
	if !strings.Contains(h.failure, "NSP-PLUGIN-005") {
		t.Fatalf("启动超时未记录固定错误码：%q", h.failure)
	}
}

func TestNoUIEntryTimeoutCancelsRunningSession(t *testing.T) {
	h := startNoUIEntryHarness(t, nil)
	var logs bytes.Buffer
	h.app.Post(func() {
		h.host.timeout = 100 * time.Millisecond
		h.host.log = slog.New(slog.NewJSONHandler(&logs, nil))
	})
	h.app.Settle()
	if err := h.start(t); err != nil {
		t.Fatal(err)
	}
	session := h.session(t)
	h.waitMountCount(t, 1)
	h.waitTaskCount(t, 0)
	select {
	case <-session.Done():
	default:
		t.Fatal("timed out no-UI session was not closed")
	}
	if !strings.Contains(logs.String(), `"reason":"timeout"`) || !strings.Contains(logs.String(), `"error_id":"NSP-PLUGIN-005"`) ||
		!strings.Contains(h.failure, "NSP-PLUGIN-005") {
		t.Fatalf("运行中的任务超时后缺少诊断：%q，日志为 %q", h.failure, logs.String())
	}
}

func TestNoUIEntryDiagnosticsOmitPrivateErrors(test *testing.T) {
	for _, phase := range []string{"open", "mount", "run"} {
		test.Run(phase, func(test *testing.T) {
			private := errors.New(`private-input C:\private\file.txt`)
			var open noUIEntryOpener
			if phase == "open" {
				open = func(context.Context, catalog.Record, pluginEntryPayload, pluginPermissionSnapshot) (pluginSession, error) {
					return nil, private
				}
			}
			harness := startNoUIEntryHarness(test, open)
			var logs bytes.Buffer
			harness.app.Post(func() {
				harness.host.log = slog.New(slog.NewJSONHandler(&logs, nil))
				if phase == "mount" {
					harness.host.mount = func(pluginSession) (*core.Window, error) { return nil, private }
				}
			})
			if err := harness.start(test); err != nil {
				test.Fatal(err)
			}
			if phase == "run" {
				harness.waitMountCount(test, 1)
				harness.session(test).crash(private)
			}
			harness.waitTaskCount(test, 0)
			if harness.failure != "无界面插件任务执行失败。(NSP-PLUGIN-004)" || strings.Contains(logs.String(), "private") ||
				!strings.Contains(logs.String(), `"error_id":"NSP-PLUGIN-004"`) {
				test.Fatalf("任务错误未脱敏或缺少错误码：%q，日志为 %q", harness.failure, logs.String())
			}
		})
	}
}

func TestNoUIEntrySyncRecordsStopsDisabledOrUpdatedPlugin(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(catalog.Record) catalog.Record
		message string
	}{
		{
			name: "disabled",
			mutate: func(record catalog.Record) catalog.Record {
				record.Enabled = false
				return record
			},
			message: "disabled plugin task was not canceled",
		},
		{
			name: "transaction changed",
			mutate: func(record catalog.Record) catalog.Record {
				record.TransactionID = "CCCCCCCCCCCCCCCCCCCCCCCCCC"
				return record
			},
			message: "updated plugin task was not canceled",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := startNoUIEntryHarness(t, nil)
			if err := h.start(t); err != nil {
				t.Fatal(err)
			}
			session := h.session(t)
			h.waitMountCount(t, 1)

			record := test.mutate(h.record.Clone())
			h.app.Post(func() { h.host.SyncRecords([]catalog.Record{record}) })
			h.app.Settle()
			h.waitTaskCount(t, 0)
			if h.failure != "" {
				t.Fatalf("插件状态变化取消任务被记为失败：%q", h.failure)
			}
			select {
			case <-session.Done():
			default:
				t.Fatal(test.message)
			}
		})
	}
}

func TestNoUIEntryCloseCancelsTasksAndLimitsConcurrency(t *testing.T) {
	h := startNoUIEntryHarness(t, nil)
	var results [maxConcurrentNoUIEntries + 1]error
	h.app.Post(func() {
		for index := range results {
			results[index] = h.host.Start(h.record, pluginEntryPayload{code: "quick", runWithoutUI: true}, pluginPermissionSnapshot{})
		}
	})
	h.app.Settle()
	for index := range maxConcurrentNoUIEntries {
		if results[index] != nil {
			t.Fatalf("Start() task %d error = %v", index, results[index])
		}
	}
	if !errors.Is(results[maxConcurrentNoUIEntries], errPluginNoUIBusy) {
		t.Fatalf("Start() over task limit error = %v", results[maxConcurrentNoUIEntries])
	}

	// 等图线程取得全部会话的所有权，再断言关闭宿主会立即请求关闭这些会话。
	h.waitMountCount(t, maxConcurrentNoUIEntries)
	h.app.Post(h.host.Close)
	h.app.Settle()
	h.waitTaskCount(t, 0)
	for range maxConcurrentNoUIEntries {
		session := h.session(t)
		select {
		case <-session.Done():
		default:
			t.Fatal("closing no-UI host did not close a session")
		}
	}
}

func TestNoUIEntryCloseDuringOpen(t *testing.T) {
	opening := make(chan context.Context, 1)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	session := newFakeNoUIEntrySession()
	h := startNoUIEntryHarness(t, func(ctx context.Context, _ catalog.Record, _ pluginEntryPayload, _ pluginPermissionSnapshot) (pluginSession, error) {
		opening <- ctx
		<-resume
		return session, nil
	})
	if err := h.start(t); err != nil {
		t.Fatal(err)
	}
	var ctx context.Context
	select {
	case ctx = <-opening:
	case <-time.After(2 * time.Second):
		t.Fatal("后台任务未开始打开会话")
	}
	h.app.Post(h.host.Close)
	h.app.Settle()
	if !errors.Is(ctx.Err(), context.Canceled) || h.taskCount(t) != 0 {
		t.Fatal("关闭宿主未取消并移除打开中的任务")
	}
	// opener 在取消后才交回会话，宿主必须回收，且不能再挂载窗口。
	release()
	select {
	case <-session.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("取消后返回的会话未关闭")
	}
	if h.mountCount(t) != 0 {
		t.Fatal("取消后仍然挂载了会话")
	}
}

func TestNoUIEntryRejectsMismatchedManifestMode(t *testing.T) {
	h := startNoUIEntryHarness(t, nil)
	var err error
	h.app.Post(func() {
		payload := pluginEntryPayload{code: "quick", runWithoutUI: true}
		invalid := h.record.Clone()
		invalid.Manifest.Entries[0].Mode = ""
		err = h.host.Start(invalid, payload, pluginPermissionSnapshot{})
	})
	h.app.Settle()
	if !errors.Is(err, errPluginNoUIUnavailable) {
		t.Fatalf("Start() with regular manifest mode error = %v", err)
	}
}
