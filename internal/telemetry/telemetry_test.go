package telemetry

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type memoryStore struct {
	mu     sync.Mutex
	values map[string]string
	err    error
}

func (s *memoryStore) GetItem(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	return value, ok
}

func (s *memoryStore) SetItem(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

type reportSender struct {
	reports chan Report
	entered chan struct{}
	block   bool
}

func (s *reportSender) Send(ctx context.Context, report Report) error {
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
	}
	if s.block {
		<-ctx.Done()
		return ctx.Err()
	}
	s.reports <- report
	return nil
}

func TestNewPersistsAndReusesInstallID(t *testing.T) {
	store := &memoryStore{values: map[string]string{}}
	first, err := New(t.Context(), store, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	firstID := first.InstallID()
	if !validInstallID(firstID) || !first.InstallIDPersistent() {
		t.Fatalf("first install ID = %q, persistent = %v", firstID, first.InstallIDPersistent())
	}
	first.Close()

	second, err := New(t.Context(), store, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.InstallID() != firstID {
		t.Fatalf("reloaded install ID = %q, want %q", second.InstallID(), firstID)
	}
}

func TestRecordBuildsMinimalReport(t *testing.T) {
	sender := &reportSender{reports: make(chan Report, 1)}
	store := &memoryStore{values: map[string]string{InstallIDKey: "ins_ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}}
	manager, err := New(t.Context(), store, sender, Options{OSVersion: "Windows 11"})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	if err := manager.Record(Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	select {
	case report := <-sender.reports:
		if report.InstallID != manager.InstallID() || report.OSVersion != "Windows 11" ||
			report.Type != EventUse || report.PluginID != "dev.example.tool" ||
			report.PluginVersion != "1.2.3" || report.OccurredAt.IsZero() {
			t.Fatalf("report = %+v", report)
		}
	case <-time.After(time.Second):
		t.Fatal("report was not sent")
	}
}

func TestDisabledAndClosedManagersRejectEvents(t *testing.T) {
	sender := &reportSender{reports: make(chan Report, 1)}
	manager, err := New(t.Context(), nil, sender, Options{})
	if err != nil {
		t.Fatal(err)
	}
	manager.SetEnabled(false)
	if err := manager.Record(Event{Type: EventInstall, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled Record() = %v, want ErrDisabled", err)
	}
	manager.Close()
	if err := manager.Record(Event{Type: EventInstall, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed Record() = %v, want ErrClosed", err)
	}
}

func TestInvalidationDropsDequeuedReports(test *testing.T) {
	for _, reset := range []bool{false, true} {
		// 手动驱动消费步骤，固定事件已出队、尚未取得发送锁的时序。
		manager, err := New(test.Context(), nil, nil, Options{})
		if err != nil {
			test.Fatal(err)
		}
		test.Cleanup(manager.Close)
		sender := &reportSender{reports: make(chan Report, 2)}
		manager.sender = sender
		event := Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}
		if err := manager.Record(event); err != nil {
			test.Fatal(err)
		}
		stale := <-manager.queue
		if reset {
			if err := manager.ResetInstallID(nil); err != nil {
				test.Fatal(err)
			}
		} else {
			manager.SetEnabled(false)
			manager.SetEnabled(true)
		}
		manager.send(manager.life, stale)
		event.Type = EventUpdate
		if err := manager.Record(event); err != nil {
			test.Fatal(err)
		}
		manager.send(manager.life, <-manager.queue)
		if len(sender.reports) != 1 || (<-sender.reports).Type != EventUpdate {
			test.Fatalf("重置标识=%v，期望仅发送新事件", reset)
		}
	}
}

func TestParentContextCancellationClosesManager(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sender := &reportSender{reports: make(chan Report, 1), entered: make(chan struct{}, 1), block: true}
	manager, err := New(ctx, nil, sender, Options{})
	if err != nil {
		t.Fatal(err)
	}
	event := Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}
	if err := manager.Record(event); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sender.entered:
	case <-time.After(time.Second):
		manager.Close()
		t.Fatal("sender did not start")
	}

	cancel()
	select {
	case <-manager.done:
	case <-time.After(time.Second):
		manager.Close()
		t.Fatal("manager did not stop after parent context cancellation")
	}
	if manager.Enabled() {
		t.Fatal("manager remained enabled after parent context cancellation")
	}
	if err := manager.Record(event); !errors.Is(err, ErrClosed) {
		t.Fatalf("Record() after parent cancellation = %v, want ErrClosed", err)
	}
	manager.Close()
}

func TestQueueLimitAndDisableCancelSender(t *testing.T) {
	sender := &reportSender{reports: make(chan Report, 1), entered: make(chan struct{}, 1), block: true}
	manager, err := New(t.Context(), nil, sender, Options{QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	event := Event{Type: EventUpdate, PluginID: "dev.example.tool", PluginVersion: "1.0.1"}
	if err := manager.Record(event); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sender.entered:
	case <-time.After(time.Second):
		t.Fatal("sender did not start")
	}
	if err := manager.Record(event); err != nil {
		t.Fatal(err)
	}
	if err := manager.Record(event); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full Record() = %v, want ErrQueueFull", err)
	}
	manager.SetEnabled(false)
	if manager.Enabled() {
		t.Fatal("manager remained enabled after disabling")
	}
	select {
	case <-sender.reports:
		t.Fatal("disabled manager sent a queued report")
	default:
	}
}

func TestConcurrentResetsKeepStoredID(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &memoryStore{}
		manager, err := New(test.Context(), store, nil, Options{})
		if err != nil {
			test.Fatal(err)
		}
		defer manager.Close()
		var resets sync.WaitGroup
		for range 32 {
			resets.Go(func() {
				if err := manager.ResetInstallID(store); err != nil {
					test.Error(err)
				}
			})
		}
		resets.Wait()
		if stored, ok := store.GetItem(InstallIDKey); !ok || stored != manager.InstallID() {
			test.Fatal("并发重置后存储与内存标识不一致")
		}
	})
}

func TestResetInstallIDDropsQueuedReports(t *testing.T) {
	sender := &reportSender{reports: make(chan Report, 1), entered: make(chan struct{}, 1), block: true}
	store := &memoryStore{values: map[string]string{}}
	manager, err := New(t.Context(), store, sender, Options{QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	oldID := manager.InstallID()
	event := Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}
	if err := manager.Record(event); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sender.entered:
	case <-time.After(time.Second):
		t.Fatal("sender did not start")
	}
	if err := manager.Record(event); err != nil {
		t.Fatal(err)
	}
	if err := manager.ResetInstallID(store); err != nil {
		t.Fatal(err)
	}
	if manager.InstallID() == oldID || store.values[InstallIDKey] != manager.InstallID() {
		t.Fatal("install ID was not reset and persisted")
	}
	manager.SetEnabled(false)
}

func TestResetInstallIDPreservesDisabledStateAndFailedSave(test *testing.T) {
	store := &memoryStore{values: map[string]string{}}
	manager, err := New(test.Context(), store, nil, Options{Disabled: true})
	if err != nil {
		test.Fatal(err)
	}
	defer manager.Close()
	oldID := manager.InstallID()
	store.err = errors.New("test storage failure")
	if err := manager.ResetInstallID(store); err == nil {
		test.Fatal("保存失败却报告重置成功")
	}
	stored, _ := store.GetItem(InstallIDKey)
	if stored != oldID || manager.InstallID() != oldID || !manager.InstallIDPersistent() || manager.Enabled() {
		test.Fatal("重置失败改变了标识、持久化状态或统计开关")
	}
	store.err = nil
	if err := manager.ResetInstallID(store); err != nil {
		test.Fatal(err)
	}
	stored, _ = store.GetItem(InstallIDKey)
	if stored == oldID || stored != manager.InstallID() || manager.Enabled() {
		test.Fatal("重试没有保存新标识或重新开启了统计")
	}
	if err := manager.Record(Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}); !errors.Is(err, ErrDisabled) {
		test.Fatal("重置后仍允许已关闭的统计事件入队")
	}
}

func TestRecordRejectsUnsupportedFields(t *testing.T) {
	manager, err := New(t.Context(), nil, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, event := range []Event{
		{Type: "diagnostic", PluginID: "dev.example.tool", PluginVersion: "1.0.0"},
		{Type: EventUse, PluginID: "dev/example/tool", PluginVersion: "1.0.0"},
		{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: ""},
	} {
		if err := manager.Record(event); !errors.Is(err, ErrInvalidEvent) {
			t.Errorf("Record(%+v) = %v, want ErrInvalidEvent", event, err)
		}
	}
}
