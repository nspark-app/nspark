package installflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestPluginWorkerUninstallRemovesRecordAndKeepsData 验证后台卸载只移除安装记录
// 与插件文件，并在完成快照中清空记录、保留插件数据。
func TestPluginWorkerUninstallRemovesRecordAndKeepsData(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "retained", "value"); err != nil {
		t.Fatal(err)
	}

	dataFile := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID, "kept.txt")
	tempDirectory, err := pluginData.TemporaryDirectory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tempFile := filepath.Join(tempDirectory, "scratch.tmp")
	for _, path := range []string{dataFile, tempFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("保留"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	revision := installer.Snapshot().Revision
	if err := installer.Uninstall(record, nil); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	busy := installer.Snapshot()
	if busy.Phase != Removing || !busy.Busy() || busy.Message != MessageUninstalling || busy.EnabledResult != nil {
		t.Fatalf("接收后未立即预留卸载状态：%+v", busy)
	}
	state := waitForState(t, installer, "卸载完成", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if state.Error || state.RecoveryRequired || state.Message != MessageUninstalled ||
		len(state.Records) != 0 || state.EnabledResult != nil || state.Preview != nil {
		t.Fatalf("卸载完成状态不符：%+v", state)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname, record.Manifest.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("插件安装目录仍存在或检查失败：%v", err)
	}
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "保留" {
		t.Fatalf("插件数据被修改：%q, %v", data, err)
	}
	if value, found, err := pluginData.GetItem(t.Context(), "retained"); err != nil || !found || value != "value" {
		t.Fatalf("插件 KV 数据未保留：(%q, %v, %v)", value, found, err)
	}
	if _, err := os.Lstat(filepath.Dir(tempFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("卸载未清理临时数据：%v", err)
	}
}

// TestPluginWorkerUninstallWithDataRemovesData 验证显式选择删除数据时，卸载提交后
// 同时清理该插件的 plugin-data 目录并给出准确完成文案。
func TestPluginWorkerUninstallWithDataRemovesData(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "removed", "value"); err != nil {
		t.Fatal(err)
	}

	// 持久化数据位于安装根（dataDir/plugins）下的 plugin-data/<id>。
	dataDirPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	dataFile := filepath.Join(dataDirPath, "gone.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("删除"), 0o600); err != nil {
		t.Fatal(err)
	}

	revision := installer.Snapshot().Revision
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		t.Fatalf("UninstallWithData() error = %v", err)
	}
	state := waitForState(t, installer, "卸载并删除数据", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if state.Error || state.RecoveryRequired || state.Message != MessageUninstalledDataCleared ||
		len(state.Records) != 0 {
		t.Fatalf("卸载并删除数据状态不符：%+v", state)
	}
	if _, err := os.Lstat(dataDirPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("插件数据目录仍存在或检查失败：%v", err)
	}
	if _, found, err := pluginData.GetItem(t.Context(), "removed"); err != nil || found {
		t.Fatalf("插件 KV 数据仍存在或读取失败：found=%v, err=%v", found, err)
	}
}

// TestPluginWorkerUninstallDataCleanupFailureRetriesOnRefresh 验证卸载已提交后
// 删除持久数据失败会保留待处理项，并由下次刷新通过同一 worker 重试。
func TestPluginWorkerUninstallDataCleanupFailureRetriesOnRefresh(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "pending", "keep until retry"); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	installer.removePluginDataForTest = func(ctx context.Context, id string) error {
		attempts++
		if attempts == 1 {
			return errors.New("temporary data deletion failure")
		}
		return installer.store.RemovePluginData(ctx, id)
	}
	revision := installer.Snapshot().Revision
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		t.Fatalf("UninstallWithData() error = %v", err)
	}
	state := waitForState(t, installer, "持久数据清理失败", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.Message == MessageUninstallDataFailed
	})
	if len(state.Records) != 0 || !state.Error || state.RecoveryRequired {
		t.Fatalf("卸载后的清理失败状态不符：%+v", state)
	}
	if value, found, err := pluginData.GetItem(t.Context(), "pending"); err != nil || !found || value != "keep until retry" {
		t.Fatalf("清理失败后插件数据未保留：(%q, %v, %v)", value, found, err)
	}

	revision = state.Revision
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	state = waitForState(t, installer, "刷新重试持久数据清理", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.Message == ""
	})
	if state.Error || state.RecoveryRequired || attempts != 2 {
		t.Fatalf("刷新后的清理结果不符：state=%+v attempts=%d", state, attempts)
	}
	dataPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	if _, err := os.Lstat(dataPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("刷新后插件数据目录仍存在或检查失败：%v", err)
	}
}

// 重启后只重试上次未完成的持久数据清理。
func TestPluginWorkerUninstallCleanupRetriesAfterRestart(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "remove-after-restart", "value"); err != nil {
		t.Fatal(err)
	}
	tempDirectory, err := pluginData.TemporaryDirectory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tempFile := filepath.Join(tempDirectory, "scratch.tmp")
	if err := os.WriteFile(tempFile, []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}

	installer.removePluginDataForTest = func(context.Context, string) error {
		return errors.New("temporary data deletion failure")
	}
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		t.Fatalf("UninstallWithData() error = %v", err)
	}
	state := waitForState(t, installer, "重启前清理失败", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageUninstallDataFailed
	})
	if !state.Error || state.RecoveryRequired {
		t.Fatalf("卸载清理状态不符：%+v", state)
	}
	if err := installer.Close(); err != nil {
		t.Fatalf("Installer.Close() error = %v", err)
	}

	store, err := OpenLocalStore(t.Context(), dataDir)
	if err != nil {
		t.Fatalf("OpenLocalStore() after uninstall = %v", err)
	}
	cleanups, err := store.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 || cleanups[0].TempPending || !cleanups[0].DataPending {
		t.Fatalf("persisted cleanup after restart = %+v, %v", cleanups, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
	restarted.removePluginTempForTest = func(context.Context, string) error {
		t.Error("重启后重复执行已完成的临时目录清理")
		return nil
	}
	revision := restarted.Snapshot().Revision
	if err := restarted.Refresh(); err != nil {
		t.Fatalf("Refresh() after restart = %v", err)
	}
	state = waitForState(t, restarted, "重启后清理完成", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.Message == ""
	})
	if state.Error || state.RecoveryRequired || len(state.Records) != 0 {
		t.Fatalf("重启后刷新状态不符：%+v", state)
	}
	if _, err := os.Lstat(tempDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("临时目录重启后仍存在或检查失败：%v", err)
	}
	dataPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	if _, err := os.Lstat(dataPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("显式选择删除的数据重启后仍存在或检查失败：%v", err)
	}
}

// 启动文件交付先占用安装器时仍应恢复旧分区清理，且不重复重置已处理的授权。
func TestPluginWorkerUninstallHostCleanupOnFirstPrepare(test *testing.T) {
	test.Parallel()
	installer, dataDir, record := newEnabledInstaller(test)
	storageCalls, grantCalls := 0, 0
	hooks := UninstallCleanupHooks{
		ClearStorage: func(_ context.Context, id string) error {
			storageCalls++
			if id != record.Manifest.ID {
				test.Errorf("清理了错误的分区 %q", id)
			}
			if storageCalls == 1 {
				return errors.New("storage temporarily unavailable")
			}
			return nil
		},
		ResetGrants: func(context.Context, string) error { grantCalls++; return nil },
	}
	installer.options.UninstallCleanup = hooks
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		test.Fatal(err)
	}
	failed := waitForState(test, installer, "宿主清理失败", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageUninstallHostCleanupFailed
	})
	if !failed.Error || failed.RecoveryRequired || !failed.ConfirmedUninstallSnapshot() || len(failed.Records) != 0 ||
		storageCalls != 1 || grantCalls != 1 {
		test.Fatalf("首次清理异常：%+v, 分区 %d 次，授权 %d 次", failed, storageCalls, grantCalls)
	}
	failed.Revision++
	if failed.ConfirmedUninstallSnapshot() {
		test.Fatal("新快照沿用了旧卸载确认")
	}
	if err := installer.Close(); err != nil {
		test.Fatal(err)
	}

	options := testOptions()
	options.UninstallCleanup = hooks
	reopened, _ := newTestInstaller(test, test.Context(), dataDir, options)
	filename := testPackage(test, test.TempDir(), "startup.nspp", "1.0.1", true)
	if err := reopened.Prepare(filename); err != nil {
		test.Fatal(err)
	}
	preview := waitForState(test, reopened, "重启后直接预览", func(state State) bool { return state.Phase == Previewing })
	if preview.Error || storageCalls != 2 || grantCalls != 1 {
		test.Fatalf("重启恢复异常：%+v, 分区 %d 次，授权 %d 次", preview, storageCalls, grantCalls)
	}
}

func TestPluginWorkerUninstallRetriesOnlyPendingGrants(test *testing.T) {
	test.Parallel()
	installer, _, record := newEnabledInstaller(test)
	storageCalls, grantCalls := 0, 0
	installer.options.UninstallCleanup = UninstallCleanupHooks{
		ClearStorage: func(context.Context, string) error { storageCalls++; return nil },
		ResetGrants: func(context.Context, string) error {
			grantCalls++
			if grantCalls < 3 {
				return errors.New("grants temporarily unavailable")
			}
			return nil
		},
	}
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		test.Fatal(err)
	}
	state := waitForState(test, installer, "授权清理失败", func(state State) bool { return state.Phase == Idle })
	for attempt := 1; attempt <= 3; attempt++ {
		if storageCalls != 1 || grantCalls != attempt || state.RecoveryRequired || len(state.Records) != 0 {
			test.Fatalf("清理进度异常：%+v, 分区 %d 次，授权 %d 次", state, storageCalls, grantCalls)
		}
		if attempt == 3 {
			if state.Error || state.Message != "" {
				test.Fatalf("清理成功后仍然报错：%+v", state)
			}
			break
		}
		if !state.ConfirmedUninstallSnapshot() || !state.Error || state.Message != MessageUninstallHostCleanupFailed {
			test.Fatalf("授权清理失败状态不符：%+v", state)
		}
		if err := installer.Refresh(); err != nil {
			test.Fatal(err)
		}
		state = waitForState(test, installer, "刷新后重试授权清理", func(next State) bool {
			return next.Revision > state.Revision && next.Phase == Idle
		})
	}
}

// 同 ID 重装后，即使未刷新就再次卸载，旧删除请求也不能覆盖新选择。
func TestPluginWorkerUninstallCleanupDoesNotDeleteReinstalledData(t *testing.T) {
	t.Parallel()
	installer, _, record := newEnabledInstaller(t)
	storageCalls, grantCalls := 0, 0
	installer.options.UninstallCleanup = UninstallCleanupHooks{
		ClearStorage: func(context.Context, string) error {
			storageCalls++
			return errors.New("storage temporarily unavailable")
		},
		ResetGrants: func(context.Context, string) error {
			grantCalls++
			if grantCalls == 1 {
				return errors.New("grants temporarily unavailable")
			}
			return nil
		},
	}
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "state", "before uninstall"); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	installer.removePluginDataForTest = func(ctx context.Context, id string) error {
		attempts++
		if attempts == 1 {
			return errors.New("temporary data deletion failure")
		}
		return installer.store.RemovePluginData(ctx, id)
	}
	if err := installer.UninstallWithData(record, true, nil); err != nil {
		t.Fatalf("UninstallWithData() error = %v", err)
	}
	waitForState(t, installer, "卸载清理待处理", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageUninstallDataFailed
	})

	filename := testPackage(t, t.TempDir(), "reinstalled.nspp", "1.0.1", true)
	if err := installer.Prepare(filename); err != nil {
		t.Fatalf("Prepare() after uninstall = %v", err)
	}
	waitForState(t, installer, "重新安装预览", func(state State) bool {
		return state.Phase == Previewing && state.Preview != nil
	})
	if err := installer.Confirm(); err != nil {
		t.Fatalf("Confirm() after uninstall = %v", err)
	}
	reinstalled := waitForState(t, installer, "重新安装完成", func(state State) bool {
		return state.Phase == Complete && len(state.Records) == 1
	})
	if err := pluginData.SetItem(t.Context(), "state", "after reinstall"); err != nil {
		t.Fatalf("SetItem() after reinstall = %v", err)
	}
	if storageCalls != 1 || grantCalls != 1 {
		t.Fatalf("重装时执行了旧清理：分区 %d 次，授权 %d 次", storageCalls, grantCalls)
	}
	if err := installer.Uninstall(reinstalled.Records[0], nil); err != nil {
		t.Fatal(err)
	}
	uninstalled := waitForState(t, installer, "重装后保留数据卸载", func(state State) bool {
		return state.Phase == Idle && state.Revision > reinstalled.Revision
	})
	if uninstalled.Error || uninstalled.Message != MessageUninstalled || attempts != 1 {
		t.Fatalf("旧请求覆盖了本次保留数据的选择：%+v, attempts=%d", uninstalled, attempts)
	}

	revision := installer.Snapshot().Revision
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() after reinstall = %v", err)
	}
	state := waitForState(t, installer, "重新安装后刷新", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if state.Error || attempts != 1 {
		t.Fatalf("重新安装后错误重试旧清理：state=%+v attempts=%d", state, attempts)
	}
	if storageCalls != 1 || grantCalls != 2 {
		t.Fatalf("重装后卸载应只重置新授权：分区 %d 次，授权 %d 次", storageCalls, grantCalls)
	}
	if value, found, err := pluginData.GetItem(t.Context(), "state"); err != nil || !found || value != "after reinstall" {
		t.Fatalf("刷新误删了重新安装后的数据：(%q, %v, %v)", value, found, err)
	}
}

// TestPluginWorkerUninstallTempCleanupFailureRetriesOnRefresh 验证临时目录清理失败
// 会保留独立待处理项，重试不会删除按产品规则默认保留的持久数据。
func TestPluginWorkerUninstallTempCleanupFailureRetriesOnRefresh(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	pluginData, err := installer.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "retained", "value"); err != nil {
		t.Fatal(err)
	}
	tempDirectory, err := pluginData.TemporaryDirectory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDirectory, "scratch.tmp"), []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	installer.removePluginTempForTest = func(ctx context.Context, id string) error {
		attempts++
		if attempts == 1 {
			return errors.New("temporary directory deletion failure")
		}
		return installer.store.RemovePluginTemp(ctx, id)
	}
	revision := installer.Snapshot().Revision
	if err := installer.Uninstall(record, nil); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	state := waitForState(t, installer, "临时目录清理失败", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.Message == MessageUninstallTempFailed
	})
	if len(state.Records) != 0 || !state.Error || state.RecoveryRequired {
		t.Fatalf("卸载后的临时清理失败状态不符：%+v", state)
	}
	if _, err := os.Stat(filepath.Join(tempDirectory, "scratch.tmp")); err != nil {
		t.Fatalf("首次清理失败时临时数据应保留：%v", err)
	}

	revision = state.Revision
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	state = waitForState(t, installer, "刷新重试临时目录清理", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.Message == ""
	})
	if state.Error || state.RecoveryRequired || attempts != 2 {
		t.Fatalf("刷新后的临时清理结果不符：state=%+v attempts=%d", state, attempts)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname, "plugin-temp", record.Manifest.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("刷新后临时目录仍存在或检查失败：%v", err)
	}
	if value, found, err := pluginData.GetItem(t.Context(), "retained"); err != nil || !found || value != "value" {
		t.Fatalf("卸载重试误删持久化数据：(%q, %v, %v)", value, found, err)
	}
}

// TestPluginWorkerUninstallWithDataKeepsDataWhenUninstallFails 验证卸载冲突时
// 即使请求了删除数据也不能触碰数据目录。
func TestPluginWorkerUninstallWithDataKeepsDataWhenUninstallFails(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)

	dataDirPath := filepath.Join(dataDir, storeDirname, "plugin-data", record.Manifest.ID)
	dataFile := filepath.Join(dataDirPath, "kept.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("保留"), 0o600); err != nil {
		t.Fatal(err)
	}

	stale := record.Clone()
	stale.Enabled = !stale.Enabled
	revision := installer.Snapshot().Revision
	if err := installer.UninstallWithData(stale, true, nil); err != nil {
		t.Fatalf("UninstallWithData(stale) error = %v", err)
	}
	waitForState(t, installer, "卸载冲突", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "保留" {
		t.Fatalf("卸载失败时插件数据被删除：%q, %v", data, err)
	}
}

// TestPluginWorkerUninstallConflictKeepsRecords 验证旧记录不删除当前安装。
func TestPluginWorkerUninstallConflictKeepsRecords(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	unexpectedCleanup := func(context.Context, string) error {
		t.Error("冲突卸载执行了宿主清理")
		return nil
	}
	installer.options.UninstallCleanup = UninstallCleanupHooks{ClearStorage: unexpectedCleanup, ResetGrants: unexpectedCleanup}

	stale := record.Clone()
	stale.Enabled = !stale.Enabled
	revision := installer.Snapshot().Revision
	if err := installer.UninstallWithData(stale, true, nil); err != nil {
		t.Fatalf("Uninstall(stale) error = %v", err)
	}
	state := waitForState(t, installer, "卸载冲突", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if !state.Error || state.ConfirmedUninstallSnapshot() || state.Message != MessageUninstallConflict ||
		len(state.Records) != 1 || state.Records[0].Manifest.ID != record.Manifest.ID {
		t.Fatalf("冲突结果不符：%+v", state)
	}
	if _, err := os.Stat(filepath.Join(dataDir, storeDirname, record.Manifest.ID)); err != nil {
		t.Fatalf("冲突卸载移除了插件：%v", err)
	}
}

// TestPluginWorkerUninstallClosesSessionOnlyWhenAdmitted 验证关闭会话回调
// 只在请求成功入队时同步执行一次，被拒绝的请求不结束任何运行会话。
func TestPluginWorkerUninstallClosesSessionOnlyWhenAdmitted(t *testing.T) {
	t.Parallel()
	requireWindows(t)
	installer, timer, _, record := newSerialEnabledInstaller(t)

	calls := 0
	if err := installer.Uninstall(record, func() { calls++ }); err != nil {
		t.Fatalf("Uninstall() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("beforeSubmit calls = %d, want 1", calls)
	}
	if state := installer.Snapshot(); state.Phase != Removing {
		t.Fatalf("accepted uninstall phase = %q, want removing", state.Phase)
	}

	rejected := 0
	if err := installer.Uninstall(record, func() { rejected++ }); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Uninstall() = %v, want ErrBusy", err)
	}
	if rejected != 0 {
		t.Fatalf("rejected uninstall called beforeSubmit %d times", rejected)
	}

	// 释放唯一 worker 后完成已受理的卸载。
	installer.handleCommand(<-installer.commands, timer)
}

// TestPluginWorkerUninstallCallbackRunsOutsideLock 验证关闭会话回调可重入
// 安装器的公开方法；回调期间取消会释放预留且不再入队旧代次命令。
func TestPluginWorkerUninstallCallbackRunsOutsideLock(t *testing.T) {
	t.Parallel()
	requireWindows(t)
	installer, _, _, record := newSerialEnabledInstaller(t)

	var cancelErr error
	err := installer.Uninstall(record, func() { cancelErr = installer.Cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Uninstall() = %v, want context.Canceled", err)
	}
	if cancelErr != nil {
		t.Fatalf("Cancel() from callback = %v", cancelErr)
	}
	state := installer.Snapshot()
	if state.Phase != Idle || state.Message != MessageUninstallCanceled || state.Error ||
		state.RecoveryRequired || len(state.Records) != 1 {
		t.Fatalf("canceled reservation state = %+v", state)
	}
	select {
	case command := <-installer.commands:
		t.Fatalf("canceled uninstall was queued: %+v", command)
	default:
	}
}

// TestPluginWorkerUninstallRejectsPreviewAndBusy 验证预览或已预留动作时拒绝卸载。
func TestPluginWorkerUninstallRejectsPreviewAndBusy(t *testing.T) {
	t.Parallel()
	installer, _, record := newEnabledInstaller(t)
	installer.mu.Lock()
	installer.pending = false
	installer.mu.Unlock()

	filename := testPackage(t, t.TempDir(), "preview.nspp", "1.0.0", true)
	if err := installer.Prepare(filename); err != nil {
		t.Fatal(err)
	}
	waitForState(t, installer, "预览", func(state State) bool { return state.Phase == Previewing })
	closed := false
	if err := installer.Uninstall(record, func() { closed = true }); !errors.Is(err, ErrBusy) {
		t.Fatalf("预览时 Uninstall() = %v, want ErrBusy", err)
	}
	if closed {
		t.Fatal("preview rejection closed the plugin session")
	}
	if err := installer.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, installer, "取消预览", func(state State) bool {
		return state.Phase == Idle && state.Preview == nil
	})
}

// TestPluginWorkerUninstallAbortedBeforeStart 验证取消代次可以作废尚未开始的命令。
func TestPluginWorkerUninstallAbortedBeforeStart(t *testing.T) {
	t.Parallel()
	installer, timer, dataDir, record := newSerialEnabledInstaller(t)

	if err := installer.Uninstall(record, nil); err != nil {
		t.Fatal(err)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatal(err)
	}
	installer.handleCommand(<-installer.commands, timer)
	state := installer.Snapshot()
	if state.Phase != Idle || state.Message != MessageUninstallCanceled || state.Error ||
		len(state.Records) != 1 || state.Records[0].Manifest.ID != record.Manifest.ID {
		t.Fatalf("取消后状态不符：%+v", state)
	}
	if _, err := os.Stat(filepath.Join(dataDir, storeDirname, record.Manifest.ID)); err != nil {
		t.Fatalf("取消卸载移除了插件：%v", err)
	}
}

// TestPluginWorkerUninstallRequiresOpenedStore 验证首次刷新前明确不可用。
func TestPluginWorkerUninstallRequiresOpenedStore(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	installer, _ := newTestInstaller(t, t.Context(), t.TempDir(), testOptions())
	closed := false
	if err := installer.Uninstall(recordForTest(t), func() { closed = true }); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Uninstall() before open = %v, want ErrUnavailable", err)
	}
	if closed {
		t.Fatal("unavailable store closed the plugin session")
	}
}

// recordForTest 只构造一条静态记录，不访问磁盘。
func recordForTest(t *testing.T) catalog.Record {
	t.Helper()
	parsed, err := manifest.Parse([]byte(testManifest("1.0.0", false)))
	if err != nil {
		t.Fatal(err)
	}
	directory, err := catalog.VersionDirectory(parsed.ID, parsed.Version, "CCCCCCCCCCCCCCCCCCCCCCCCCC")
	if err != nil {
		t.Fatal(err)
	}

	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion,
		TransactionID: "CCCCCCCCCCCCCCCCCCCCCCCCCC",
		Directory:     directory,
		Source:        catalog.Source{Kind: catalog.SourceLocal, Name: "test.nspp"},
		Manifest:      parsed,
	}
}

// TestUninstallFailureStateMessages 固定不受底层路径影响的展示分类。
func TestUninstallFailureStateMessages(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		err     error
		message string
		isError bool
		blocked bool
	}{
		{name: "committed", err: &install.CommitError{State: install.CommitPublished, Committed: true,
			Err: install.ErrCleanup}, message: MessageUninstallFinalize, isError: true, blocked: true},
		{name: "uncertain", err: &install.CommitError{State: install.CommitUncertain,
			Err: install.ErrUncertainCommit}, message: MessageUninstallUncertain, isError: true, blocked: true},
		{name: "needs recovery", err: install.ErrNeedsRecovery,
			message: MessageUninstallRecovery, isError: true, blocked: true},
		{name: "closed", err: install.ErrStoreClosed, message: MessageUninstallClosed, isError: true},
		{name: "cancel", err: context.Canceled, message: MessageUninstallCanceled},
		{name: "timeout", err: context.DeadlineExceeded, message: MessageUninstallTimeout, isError: true},
		{name: "conflict", err: install.ErrTransactionConflict,
			message: MessageUninstallConflict, isError: true},
		{name: "unavailable", err: install.ErrUnsupportedPlatform,
			message: MessageUninstallUnavailable, isError: true},
		{name: "damaged", err: install.ErrInvalidMetadata,
			message: MessageUninstallDamaged, isError: true},
		{name: "unknown", err: errors.New("unknown"),
			message: MessageUninstallFailure, isError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			message, isError, blocked := uninstallFailureState(tc.err)
			if message != tc.message || isError != tc.isError || blocked != tc.blocked {
				t.Fatalf("uninstallFailureState() = %q, %v, %v; want %q, %v, %v",
					message, isError, blocked, tc.message, tc.isError, tc.blocked)
			}
			if got := UninstallErrorMessage(tc.err); got != tc.message {
				t.Fatalf("UninstallErrorMessage() = %q, want %q", got, tc.message)
			}
		})
	}
	if got := UninstallErrorMessage(nil); got != "" {
		t.Fatalf("UninstallErrorMessage(nil) = %q", got)
	}
}
