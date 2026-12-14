package installflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPluginWorkerClearDataLegacyFailureCanRetry(test *testing.T) {
	test.Parallel()
	installer, _, record := newEnabledInstaller(test)
	plugin, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		test.Fatal(err)
	}
	if err := plugin.SetItem(test.Context(), "key", "current"); err != nil {
		test.Fatal(err)
	}
	calls := 0
	installer.options.HostCleanup = HostCleanupHooks{
		ClearLegacyStorage: func(context.Context, string) error {
			calls++
			if calls == 1 {
				return context.Canceled
			}
			return nil
		},
		ResetGrants: func(context.Context, string) error {
			test.Error("清除数据不应重置授权")
			return nil
		},
	}
	for attempt, message := range []string{MessageDataClearLegacyFailed, MessageDataCleared} {
		revision := installer.Snapshot().Revision
		if err := installer.ClearData(record, nil); err != nil {
			test.Fatal(err)
		}
		state := waitForState(test, installer, "清除旧分区", func(state State) bool {
			return state.Phase == Idle && state.Revision > revision
		})
		if state.Message != message || state.Error != (attempt == 0) || state.RecoveryRequired || calls != attempt+1 {
			test.Fatalf("旧分区清理结果不符：%+v, calls=%d", state, calls)
		}
		if _, found, err := plugin.GetItem(test.Context(), "key"); err != nil || found {
			test.Fatalf("持久数据未清理：found=%v, err=%v", found, err)
		}
	}
}

// TestPluginWorkerClearDataRemovesOnlyData 验证清除数据删除 plugin-data/<id>，
// 但保留安装记录与插件文件，完成文案如实说明。
func TestPluginWorkerClearDataRemovesOnlyData(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "removed", "value"); err != nil {
		t.Fatal(err)
	}

	dataPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	dataFile := filepath.Join(dataPath, "gone.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("删除"), 0o600); err != nil {
		t.Fatal(err)
	}

	calls := 0
	revision := installer.Snapshot().Revision
	if err := installer.ClearData(record, func() { calls++ }); err != nil {
		t.Fatalf("ClearData() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("beforeSubmit calls = %d, want 1", calls)
	}
	if busy := installer.Snapshot(); busy.Phase != ClearingData || !busy.Busy() || busy.Message != MessageDataClearing {
		t.Fatalf("接收后未立即预留清除状态：%+v", busy)
	}
	state := waitForState(t, installer, "清除数据完成", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if state.Error || state.Message != MessageDataCleared || len(state.Records) != 1 {
		t.Fatalf("清除数据完成状态不符：%+v", state)
	}
	if _, err := os.Lstat(dataPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("插件数据目录仍存在或检查失败：%v", err)
	}
	if _, found, err := pluginData.GetItem(t.Context(), "removed"); err != nil || found {
		t.Fatalf("插件 KV 数据仍存在或读取失败：found=%v, err=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, storeDirname, record.Manifest.ID)); err != nil {
		t.Fatalf("清除数据误删了插件安装目录：%v", err)
	}
}

// TestPluginWorkerClearDataConflictKeepsData 验证记录已变化时拒绝清除且不删数据。
func TestPluginWorkerClearDataConflictKeepsData(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)

	dataPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	dataFile := filepath.Join(dataPath, "kept.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("保留"), 0o600); err != nil {
		t.Fatal(err)
	}

	stale := record.Clone()
	stale.Enabled = !stale.Enabled
	revision := installer.Snapshot().Revision
	if err := installer.ClearData(stale, nil); err != nil {
		t.Fatalf("ClearData(stale) error = %v", err)
	}
	state := waitForState(t, installer, "清除数据冲突", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if !state.Error || state.Message != MessageDataClearConflict || len(state.Records) != 1 {
		t.Fatalf("清除数据冲突状态不符：%+v", state)
	}
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "保留" {
		t.Fatalf("冲突时插件数据被删除：%q, %v", data, err)
	}
}
