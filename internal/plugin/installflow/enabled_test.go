package installflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// newEnabledInstaller 通过现有 worker 安装真实小包，初始停留在 Complete。
func newEnabledInstaller(t *testing.T) (*Installer, string, catalog.Record) {
	t.Helper()
	requireWindows(t)

	dataDir := t.TempDir()
	filename := testPackage(t, t.TempDir(), "enabled.nspark", "1.0.0", true)
	installer, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
	if err := installer.Prepare(filename); err != nil {
		t.Fatal(err)
	}
	waitForState(t, installer, "启用测试预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if err := installer.Confirm(); err != nil {
		t.Fatal(err)
	}
	state := waitForState(t, installer, "启用测试登记", func(state State) bool {
		return state.Phase == Complete
	})
	if state.Error || len(state.Records) != 1 {
		t.Fatalf("初始登记失败：%+v", state)
	}

	return installer, dataDir, state.Records[0]
}

// newSerialEnabledInstaller 沿用已有测试的串行 handler 驱动方式固定命令交错。
// Store、包准备和提交都是真实实现，不创建另一个 worker 或替换 Store 行为。
func newSerialEnabledInstaller(t *testing.T) (*Installer, *pluginWorkerTimer, string, catalog.Record) {
	t.Helper()
	requireWindows(t)

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	store, err := OpenLocalStore(ctx, dataDir)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	installer := &Installer{
		baseCtx: ctx, cancel: cancel, dataDir: dataDir, options: testOptions(), store: store,
		commands: make(chan pluginWorkerCommand, 1), cancels: make(chan pluginWorkerCancel, 1),
		operationTimeout: operationTimeoutDefault, previewIdle: previewIdleDefault,
	}
	installer.state.Phase = Idle
	timer := newPluginWorkerTimer()
	t.Cleanup(func() {
		cancel()
		timer.stop()
		installer.shutdown()
		if installer.closeErr != nil {
			t.Errorf("shutdown() error = %v", installer.closeErr)
		}
	})

	filename := testPackage(t, t.TempDir(), "serial-enabled.nspark", "1.0.0", true)
	if err := installer.Prepare(filename); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if err := installer.Confirm(); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	state := installer.Snapshot()
	if state.Phase != Complete || state.Error || len(state.Records) != 1 {
		t.Fatalf("串行测试登记失败：%+v", state)
	}

	return installer, timer, dataDir, state.Records[0]
}

// enabledCurrent 只读取本测试隔离根中的已知 current，不恢复或修改 Store。
func enabledCurrent(t *testing.T, dataDir string, record catalog.Record) ([]byte, catalog.Record) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dataDir, storeDirname, record.Manifest.ID, "current.json"))
	if err != nil {
		t.Fatal(err)
	}
	current, err := catalog.Parse(data)
	if err != nil {
		t.Fatal(err)
	}

	return data, current
}

// requireEnabledState 同时核对详情阶段、精确结果和展示记录，避免只断言 Enabled 位。
func requireEnabledState(t *testing.T, state State, expected catalog.Record) {
	t.Helper()

	if state.Phase != Idle || state.Preview != nil || state.Error || state.RecoveryRequired {
		t.Fatalf("状态更改未回到稳定详情：%+v", state)
	}
	if state.EnabledResult == nil || !reflect.DeepEqual(*state.EnabledResult, expected) ||
		!reflect.DeepEqual(state.Records, []catalog.Record{expected}) {
		t.Fatalf("确认结果不是完整目标记录：%+v, want %+v", state, expected)
	}
	wantMessage := MessageDisabled
	if expected.Enabled {
		wantMessage = MessageEnabled
	}
	if state.Message != wantMessage {
		t.Fatalf("message = %q, want %q", state.Message, wantMessage)
	}
}

func TestPluginWorkerSetEnabledPersistsAndSameValue(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enable", enabled: true},
		{name: "disable", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installer, dataDir, record := newEnabledInstaller(t)
			// 首次安装默认启用；先反向切换再回到用例目标，确保两个方向都发生发布。
			targets := []bool{false, true}
			if !tc.enabled {
				targets = []bool{false}
			}
			for _, target := range targets {
				revision := installer.Snapshot().Revision
				if err := installer.SetEnabled(record, target); err != nil {
					t.Fatalf("SetEnabled(%v) error = %v", target, err)
				}
				record.Enabled = target
				state := waitForState(t, installer, "状态更改确认", func(state State) bool {
					return state.Revision > revision && state.Phase == Idle && state.EnabledResult != nil
				})
				requireEnabledState(t, state, record)
				_, current := enabledCurrent(t, dataDir, record)
				if !reflect.DeepEqual(current, record) {
					t.Fatalf("磁盘不是确认目标：%+v", current)
				}
			}

			currentPath := filepath.Join(dataDir, storeDirname, record.Manifest.ID, "current.json")
			stamp := time.Date(2020, time.January, 2, 3, 4, 5, 0, time.UTC)
			if err := os.Chtimes(currentPath, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			before, _ := enabledCurrent(t, dataDir, record)
			revision := installer.Snapshot().Revision
			if err := installer.SetEnabled(record, tc.enabled); err != nil {
				t.Fatal(err)
			}
			state := waitForState(t, installer, "同值确认", func(state State) bool {
				return state.Revision > revision && state.Phase == Idle && state.EnabledResult != nil
			})
			requireEnabledState(t, state, record)
			after, _ := enabledCurrent(t, dataDir, record)
			info, err := os.Stat(currentPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) || !info.ModTime().Equal(stamp) {
				t.Fatal("同值请求重写了 current")
			}

			// Snapshot 的 Records、EnabledResult 及各自清单均不能共享可变切片。
			state.EnabledResult.Manifest.Capabilities[0] = "changed.result"
			state.Records[0].Manifest.Capabilities[0] = "changed.records"
			requireEnabledState(t, installer.Snapshot(), record)
			if err := installer.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
			if err := reopened.Refresh(); err != nil {
				t.Fatal(err)
			}
			reloaded := waitForState(t, reopened, "重开持久化", func(state State) bool {
				return state.Phase == Idle && state.Revision > 0
			})
			if reloaded.Error || !reflect.DeepEqual(reloaded.Records, []catalog.Record{record}) ||
				reloaded.EnabledResult != nil {
				t.Fatalf("重开未加载精确记录或伪造了本次确认：%+v", reloaded)
			}
		})
	}
}

func TestPluginWorkerSetEnabledCopiesExpectedAndReservesSingleSlot(t *testing.T) {
	t.Parallel()
	installer, timer, _, record := newSerialEnabledInstaller(t)
	expected := record.Clone()
	if err := installer.SetEnabled(expected, true); err != nil {
		t.Fatal(err)
	}
	busy := installer.Snapshot()
	if busy.Phase != ChangingEnabled || !busy.Busy() || busy.Message != MessageEnabledChanging ||
		busy.EnabledResult != nil || !installer.pending {
		t.Fatalf("接收后未立即预留忙碌状态：%+v", busy)
	}
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{name: "enabled", call: func() error { return installer.SetEnabled(record, false) }},
		{name: "refresh", call: installer.Refresh},
		{name: "prepare", call: func() error { return installer.Prepare("another.nspark") }},
		{name: "confirm", call: installer.Confirm},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, ErrBusy) {
				t.Fatalf("繁忙时动作 error = %v, want ErrBusy", err)
			}
		})
	}
	expected.Manifest.Capabilities[0] = "changed.after.submit"
	expected.Source.Name = "another.nspark"
	expected.Enabled = true
	command := <-installer.commands
	if !reflect.DeepEqual(command.expected, record) {
		t.Fatalf("排队命令未深复制完整 expected：%+v", command.expected)
	}
	installer.handleCommand(command, timer)
	record.Enabled = true
	requireEnabledState(t, installer.Snapshot(), record)
}

// TestPluginWorkerSetEnabledPublishSnapshotsStayOrderedByRevision 固定完成先于接收回调返回的交错。
// 调用线程只延迟快照交付；真实 Store 写入仍只由原 worker 执行。
func TestPluginWorkerSetEnabledPublishSnapshotsStayOrderedByRevision(t *testing.T) {
	t.Parallel()
	installer, _, record := newEnabledInstaller(t)
	firstRevision := installer.Snapshot().Revision + 1
	completed := make(chan State, 1)
	installer.mu.Lock()
	installer.publish = func(state State) {
		if state.Revision == firstRevision {
			select {
			case latest := <-completed:
				if latest.Revision <= state.Revision || state.Phase != ChangingEnabled ||
					state.EnabledResult != nil || !state.Records[0].Enabled {
					t.Errorf("接收快照不是隔离的旧 Revision：%+v, completed %+v", state, latest)
				}
			case <-time.After(5 * time.Second):
				t.Error("worker 被接收快照发布阻塞")
			}
		}
		if state.Phase == Idle && state.EnabledResult != nil {
			completed <- state
		}
	}
	installer.mu.Unlock()
	if err := installer.SetEnabled(record, false); err != nil {
		t.Fatal(err)
	}
	record.Enabled = false
	requireEnabledState(t, installer.Snapshot(), record)
}

// TestPluginWorkerEnabledCompletionSnapshotSurvivesNextRequest 在完成回调内接收后续动作。
// 确认快照必须独立且先取得 Revision；回调不持有接收锁，也不读回已变化的状态。
func TestPluginWorkerEnabledCompletionSnapshotSurvivesNextRequest(t *testing.T) {
	t.Parallel()
	installer, timer, dataDir, old := newSerialEnabledInstaller(t)
	confirmed := old.Clone()
	confirmed.Enabled = false
	var deliveries []State
	var nextErr error
	installer.publish = func(snapshot State) {
		deliveries = append(deliveries, snapshot.Clone())
		if snapshot.Phase == Idle && snapshot.EnabledResult != nil {
			nextErr = installer.SetEnabled(old, false)
			// 回调拿到的完整确认不应与下一次 busy 快照或安装器内部记录共享切片。
			snapshot.Records[0].Manifest.Capabilities[0] = "changed.callback"
			snapshot.EnabledResult.Manifest.Capabilities[0] = "changed.confirmation"
		}
	}
	if err := installer.SetEnabled(old, false); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if nextErr != nil {
		t.Fatalf("完成回调无法非阻塞接收下一次请求：%v", nextErr)
	}
	var completion, nextBusy State
	for _, snapshot := range deliveries {
		if snapshot.EnabledResult != nil {
			completion = snapshot
		} else if completion.Revision != 0 && snapshot.Phase == ChangingEnabled {
			nextBusy = snapshot
		}
	}
	requireEnabledState(t, completion, confirmed)
	if nextBusy.Revision <= completion.Revision || nextBusy.EnabledResult != nil ||
		!reflect.DeepEqual(nextBusy.Records, []catalog.Record{confirmed}) {
		t.Fatalf("下一次接收吞掉或污染确认：completion %+v，busy %+v", completion, nextBusy)
	}
	installer.handleCommand(<-installer.commands, timer)
	state := installer.Snapshot()
	if state.Phase != Idle || !state.Error || state.Message != MessageEnabledConflict ||
		state.EnabledResult != nil || !reflect.DeepEqual(state.Records, []catalog.Record{confirmed}) {
		t.Fatalf("旧 expected 冲突未保留已确认记录：%+v", state)
	}
	_, current := enabledCurrent(t, dataDir, confirmed)
	if !reflect.DeepEqual(current, confirmed) {
		t.Fatal("后续失败改变了第一次提交的完整 current")
	}
}

func TestPluginWorkerSetEnabledRequiresOpenedStableStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options Options
	}{
		{name: "not opened", options: testOptions()},
		{name: "not configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			installer, _ := newTestInstaller(t, t.Context(), dataDir, tc.options)
			if err := installer.SetEnabled(catalog.Record{}, true); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("SetEnabled() = %v, want ErrUnavailable", err)
			}
			if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("被拒绝动作触及磁盘：%v", err)
			}
		})
	}
}

func TestPluginWorkerSetEnabledRejectsPreviewAndCleanup(t *testing.T) {
	t.Parallel()
	installer, timer, _, record := newSerialEnabledInstaller(t)
	filename := testPackage(t, t.TempDir(), "preview.nspark", "2.0.0", true)
	if err := installer.Prepare(filename); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if state := installer.Snapshot(); state.Phase != Previewing || state.Preview == nil {
		t.Fatalf("没有真实预览：%+v", state)
	}
	if err := installer.SetEnabled(record, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("预览时 SetEnabled() = %v", err)
	}
	failedOnce := false
	installer.setSessionCloserForTest(func(session *install.Session) error {
		if !failedOnce {
			failedOnce = true

			return errors.New("test cleanup failure")
		}

		return session.Close()
	})
	if err := installer.Cancel(); err != nil {
		t.Fatal(err)
	}
	installer.handleCancel(<-installer.cancels, timer)
	if state := installer.Snapshot(); state.Phase != CleanupFailed || installer.session == nil {
		t.Fatalf("清理失败没有保留真实 owner：%+v", state)
	}
	if err := installer.SetEnabled(record, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("清理失败时 SetEnabled() = %v", err)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatal(err)
	}
	installer.handleCancel(<-installer.cancels, timer)
	if err := installer.SetEnabled(record, true); err != nil {
		t.Fatalf("清理完成后仍拒绝：%v", err)
	}
	installer.handleCommand(<-installer.commands, timer)
	record.Enabled = true
	requireEnabledState(t, installer.Snapshot(), record)
}

func TestPluginWorkerSetEnabledRejectsBlockedAndClosingStates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Installer)
		want   error
	}{
		{name: "pending", change: func(p *Installer) { p.pending = true }, want: ErrBusy},
		{name: "cleaning", change: func(p *Installer) { p.state.Phase = Cleaning }, want: ErrBusy},
		{name: "preview snapshot", change: func(p *Installer) { p.state.Preview = &install.Preview{} }, want: ErrBusy},
		{name: "blocked", change: func(p *Installer) { p.blocked = true }, want: install.ErrNeedsRecovery},
		{name: "recovery", change: func(p *Installer) { p.state.RecoveryRequired = true }, want: install.ErrNeedsRecovery},
		{name: "closed", change: func(p *Installer) { p.closed = true }, want: install.ErrStoreClosed},
		{name: "closed phase", change: func(p *Installer) { p.state.Phase = Closed }, want: install.ErrStoreClosed},
		{name: "canceled", change: func(p *Installer) { p.cancel() }, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installer, _, _, record := newSerialEnabledInstaller(t)
			tc.change(installer)
			if err := installer.SetEnabled(record, true); !errors.Is(err, tc.want) {
				t.Fatalf("SetEnabled() = %v, want %v", err, tc.want)
			}
			if len(installer.commands) != 0 || installer.Snapshot().EnabledResult != nil {
				t.Fatal("拒绝动作仍然排队或发布了确认记录")
			}
		})
	}
}

func TestPluginWorkerSetEnabledOldExpectedDoesNotOverwriteRecords(t *testing.T) {
	t.Parallel()
	installer, timer, dataDir, old := newSerialEnabledInstaller(t)
	filename := testPackage(t, t.TempDir(), "updated.nspark", "2.0.0", true)
	if err := installer.Prepare(filename); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if err := installer.Confirm(); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	current := installer.Snapshot().Records[0]
	before, _ := enabledCurrent(t, dataDir, current)
	for _, tc := range []struct {
		name     string
		expected catalog.Record
	}{
		{name: "old version", expected: old},
		{name: "changed state", expected: func() catalog.Record { r := current.Clone(); r.Enabled = false; return r }()},
		{name: "changed source", expected: func() catalog.Record { r := current.Clone(); r.Source.Name = "stale.nspark"; return r }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := installer.SetEnabled(tc.expected, true); err != nil {
				t.Fatal(err)
			}
			installer.handleCommand(<-installer.commands, timer)
			state := installer.Snapshot()
			if state.Phase != Idle || state.EnabledResult != nil || !state.Error ||
				state.RecoveryRequired || state.Message != MessageEnabledConflict ||
				!reflect.DeepEqual(state.Records, []catalog.Record{current}) {
				t.Fatalf("冲突覆盖旧验证记录或确认结果：%+v", state)
			}
			after, _ := enabledCurrent(t, dataDir, current)
			if !bytes.Equal(before, after) {
				t.Fatal("冲突改写 current")
			}
		})
	}
}

func TestPluginWorkerSetEnabledCancelEpochDropsQueuedCommand(t *testing.T) {
	t.Parallel()
	installer, timer, dataDir, record := newSerialEnabledInstaller(t)
	before, _ := enabledCurrent(t, dataDir, record)
	if err := installer.SetEnabled(record, true); err != nil {
		t.Fatal(err)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	state := installer.Snapshot()
	if state.Phase != Idle || state.Message != MessageEnabledCanceled || state.Error ||
		state.EnabledResult != nil || installer.pending || installer.activeCancel != nil ||
		!reflect.DeepEqual(state.Records, []catalog.Record{record}) {
		t.Fatalf("过期命令未正确丢弃：%+v", state)
	}
	after, _ := enabledCurrent(t, dataDir, record)
	if !bytes.Equal(before, after) {
		t.Fatal("已取消的排队命令仍改写 current")
	}
	if err := installer.SetEnabled(record, true); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	record.Enabled = true
	requireEnabledState(t, installer.Snapshot(), record)
}

func TestPluginWorkerSetEnabledActiveCancelAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout bool
		message string
		isError bool
	}{
		{name: "cancel", message: MessageEnabledCanceled},
		{name: "deadline", timeout: true, message: MessageEnabledTimeout, isError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireWindows(t)
			synctest.Test(t, func(t *testing.T) {
				installer, timer, dataDir, record := newSerialEnabledInstaller(t)
				installer.setDurationsForTest(time.Minute, time.Hour)
				before, _ := enabledCurrent(t, dataDir, record)
				interrupted := false
				installer.publish = func(state State) {
					if state.Phase != ChangingEnabled || installer.activeCancel == nil {
						return
					}
					interrupted = true
					if tc.timeout {
						time.Sleep(time.Minute)
						synctest.Wait()

						return
					}
					if err := installer.Cancel(); err != nil {
						t.Errorf("Cancel() error = %v", err)
					}
				}
				if err := installer.SetEnabled(record, true); err != nil {
					t.Fatal(err)
				}
				installer.handleCommand(<-installer.commands, timer)
				state := installer.Snapshot()
				if !interrupted || state.Phase != Idle || state.Message != tc.message ||
					state.Error != tc.isError || state.RecoveryRequired || state.EnabledResult != nil ||
					installer.pending || installer.activeCancel != nil ||
					!reflect.DeepEqual(state.Records, []catalog.Record{record}) {
					t.Fatalf("活动操作未遵守取消/期限合同：%+v", state)
				}
				after, _ := enabledCurrent(t, dataDir, record)
				if !bytes.Equal(before, after) {
					t.Fatal("取消/限时动作改写了 current")
				}
			})
		})
	}
}

func TestPluginWorkerSetEnabledCloseCancelsActiveOperation(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	before, _ := enabledCurrent(t, dataDir, record)
	entered := make(chan struct{})
	workerRevision := installer.Snapshot().Revision + 2
	installer.mu.Lock()
	installer.publish = func(state State) {
		// 接收快照在调用线程发布；只阻塞登记 active context 后的 worker 快照。
		if state.Phase == ChangingEnabled && state.Revision == workerRevision {
			close(entered)
			<-installer.baseCtx.Done()
		}
	}
	installer.mu.Unlock()
	if err := installer.SetEnabled(record, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("状态动作没有进入已登记的 worker 操作")
	}
	if err := installer.Close(); err != nil {
		t.Fatal(err)
	}
	if state := installer.Snapshot(); state.Phase != Closed || state.EnabledResult != nil {
		t.Fatalf("关闭未停止状态动作：%+v", state)
	}
	if err := installer.SetEnabled(record, true); !errors.Is(err, install.ErrStoreClosed) {
		t.Fatalf("关闭后 SetEnabled() = %v", err)
	}
	after, _ := enabledCurrent(t, dataDir, record)
	if !bytes.Equal(before, after) {
		t.Fatal("关闭取消之后仍发布了更改")
	}
	store, err := OpenLocalStore(t.Context(), dataDir)
	if err != nil {
		t.Fatalf("关闭未释放真实 Store：%v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPluginWorkerSetEnabledDamagedVersionCanBeDisabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(*testing.T, *Installer, string, catalog.Record)
		want   string
	}{
		{
			name: "empty entry", want: MessageEnabledDamaged,
			damage: func(t *testing.T, _ *Installer, dir string, record catalog.Record) {
				if err := os.WriteFile(filepath.Join(dir, record.Manifest.Entry), []byte{}, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "invalid manifest", want: MessageEnabledDamaged,
			damage: func(t *testing.T, _ *Installer, dir string, _ catalog.Record) {
				if err := os.WriteFile(filepath.Join(dir, manifest.Filename), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "host changed", want: MessageEnabledCompatibility,
			damage: func(_ *testing.T, installer *Installer, _ string, _ catalog.Record) {
				installer.options.Policy.Host.NSGoVersion = "0.5.1"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			installer, timer, dataDir, record := newSerialEnabledInstaller(t)
			if err := installer.SetEnabled(record, true); err != nil {
				t.Fatal(err)
			}
			installer.handleCommand(<-installer.commands, timer)
			record.Enabled = true
			requireEnabledState(t, installer.Snapshot(), record)
			before, _ := enabledCurrent(t, dataDir, record)
			versionDir := filepath.Join(dataDir, storeDirname, filepath.FromSlash(record.Directory))
			tc.damage(t, installer, versionDir, record)
			// 同值启用也必须复核，失败不能复用上次 EnabledResult。
			if err := installer.SetEnabled(record, true); err != nil {
				t.Fatal(err)
			}
			installer.handleCommand(<-installer.commands, timer)
			failed := installer.Snapshot()
			if failed.Phase != Idle || failed.Message != tc.want || !failed.Error ||
				failed.RecoveryRequired || failed.EnabledResult != nil ||
				!reflect.DeepEqual(failed.Records, []catalog.Record{record}) {
				t.Fatalf("复核失败覆盖旧确认：%+v", failed)
			}
			after, _ := enabledCurrent(t, dataDir, record)
			if !bytes.Equal(before, after) {
				t.Fatal("复核失败改写 current")
			}
			if err := installer.SetEnabled(record, false); err != nil {
				t.Fatal(err)
			}
			installer.handleCommand(<-installer.commands, timer)
			record.Enabled = false
			requireEnabledState(t, installer.Snapshot(), record)
			_, current := enabledCurrent(t, dataDir, record)
			if !reflect.DeepEqual(current, record) {
				t.Fatal("损坏内容阻止了已打开 Store 的禁用")
			}
		})
	}
}

func TestPluginWorkerSetEnabledNewCommandsClearResult(t *testing.T) {
	for _, name := range []string{"refresh", "prepare", "confirm", "enabled"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			installer, timer, _, record := newSerialEnabledInstaller(t)
			if name == "confirm" {
				filename := testPackage(t, t.TempDir(), "confirm.nspark", "2.0.0", true)
				if err := installer.Prepare(filename); err != nil {
					t.Fatal(err)
				}
				installer.handleCommand(<-installer.commands, timer)
			}
			// 给各个命令独立提供旧确认，直接约束动作接收时的清空合同。
			previous := record.Clone()
			installer.state.EnabledResult = &previous
			var err error
			switch name {
			case "refresh":
				err = installer.Refresh()
			case "prepare":
				err = installer.Prepare("missing.nspark")
			case "confirm":
				err = installer.Confirm()
			case "enabled":
				err = installer.SetEnabled(record, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if installer.Snapshot().EnabledResult != nil {
				t.Fatal("新命令沿用了旧 EnabledResult")
			}
			installer.handleCommand(<-installer.commands, timer)
		})
	}
}

// enabledResultRecord 只为纯合并测试构造经过正式校验的记录，不访问 Store 私有字段。
func enabledResultRecord(t *testing.T) catalog.Record {
	t.Helper()

	parsed, err := manifest.Parse([]byte(testManifest("1.0.0", true)))
	if err != nil {
		t.Fatal(err)
	}
	parsed.Keywords = []string{"状态"}
	transaction := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	directory, err := catalog.VersionDirectory(parsed.ID, parsed.Version, transaction)
	if err != nil {
		t.Fatal(err)
	}

	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion,
		TransactionID: transaction,
		Directory:     directory,
		Source:        catalog.Source{Kind: catalog.SourceLocal, Name: "enabled.nspark"},
		Manifest:      parsed,
	}
}

func TestPluginWorkerEnabledResultMergeKeepsPublishTruth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		committed bool
		err       error
		confirmed bool
		blocked   bool
		message   string
	}{
		{name: "published", committed: true, confirmed: true, message: MessageEnabled},
		{name: "same value", confirmed: true, message: MessageDisabled},
		{
			name: "published finalize", committed: true, confirmed: true, blocked: true,
			err: &install.CommitError{
				State: install.CommitPublished, Committed: true, Err: context.Canceled,
			},
			message: MessageEnabledFinalize,
		},
		{
			name: "committed result beats cancellation", committed: true, confirmed: true,
			err: context.Canceled, blocked: true, message: MessageEnabledFinalize,
		},
		{
			name: "not committed", err: &install.CommitError{State: install.CommitNotCommitted, Err: os.ErrPermission},
			message: MessageEnabledFailure,
		},
		{
			name: "uncertain", blocked: true,
			err:     &install.CommitError{State: install.CommitUncertain, Err: context.Canceled},
			message: MessageEnabledUncertain,
		},
		{
			name: "not committed needs recovery", blocked: true,
			err: &install.CommitError{
				State: install.CommitNotCommitted, Err: errors.Join(context.Canceled, install.ErrNeedsRecovery),
			},
			message: MessageEnabledRecovery,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old := enabledResultRecord(t)
			target := old.Clone()
			target.Enabled = tc.committed || tc.err != nil
			unrelated := old.Clone()
			unrelated.Manifest.ID = "dev.example.other"
			directory, err := catalog.VersionDirectory(
				unrelated.Manifest.ID, unrelated.Manifest.Version, unrelated.TransactionID,
			)
			if err != nil {
				t.Fatal(err)
			}
			unrelated.Directory = directory
			installer := &Installer{
				baseCtx: t.Context(), options: testOptions(), store: &install.Store{},
				state: State{
					Phase: ChangingEnabled, Records: []catalog.Record{old.Clone(), unrelated.Clone()},
					EnabledResult: &old,
				},
				pending: true,
			}
			// Records 故意仍为旧快照，模拟 Catalog 发布防御失败；不增加生产 fault hook。
			result := install.CommitResult{Record: target.Clone(), Committed: tc.committed}
			installer.finishEnabled(result, tc.err)
			state := installer.Snapshot()
			if state.Phase != Idle || state.Message != tc.message || state.Error != (tc.err != nil) ||
				state.RecoveryRequired != tc.blocked || installer.blocked != tc.blocked || installer.pending {
				t.Fatalf("合并状态错误：%+v", state)
			}
			want := old
			if tc.confirmed {
				want = target
				if state.EnabledResult == nil || !reflect.DeepEqual(*state.EnabledResult, target) {
					t.Fatalf("确认记录丢失：%+v", state.EnabledResult)
				}
				state.EnabledResult.Manifest.Keywords[0] = "changed"
				state.EnabledResult.Manifest.Capabilities[0] = "changed"
				result.Record.Manifest.Capabilities[0] = "changed.input"
				if !reflect.DeepEqual(*installer.Snapshot().EnabledResult, target) {
					t.Fatal("确认记录与输入/输出共享切片")
				}
			} else if state.EnabledResult != nil {
				t.Fatal("未确认结果被当作已发布")
			}
			if !reflect.DeepEqual(installer.Snapshot().Records, []catalog.Record{want, unrelated}) {
				t.Fatal("未正确保留其它验证记录或丢失目标状态")
			}
			if tc.blocked {
				if err := installer.SetEnabled(want, false); !errors.Is(err, install.ErrNeedsRecovery) {
					t.Fatalf("恢复前仍接收状态动作：%v", err)
				}
				if err := installer.Refresh(); !errors.Is(err, ErrUnavailable) {
					t.Fatalf("恢复前仍接收普通动作：%v", err)
				}
			}
		})
	}
}

func TestPluginWorkerEnabledResultMergeRetainsMissingTarget(t *testing.T) {
	t.Parallel()
	target := enabledResultRecord(t)
	target.Enabled = true
	installer := &Installer{state: State{Phase: ChangingEnabled}}
	installer.finishEnabled(install.CommitResult{Record: target, Committed: true},
		&install.CommitError{State: install.CommitPublished, Committed: true, Err: os.ErrPermission})
	state := installer.Snapshot()
	if !reflect.DeepEqual(state.Records, []catalog.Record{target}) || state.EnabledResult == nil ||
		!reflect.DeepEqual(*state.EnabledResult, target) || state.Message != MessageEnabledFinalize {
		t.Fatalf("旧快照没有目标时丢失已发布记录：%+v", state)
	}
}
