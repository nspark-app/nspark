package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// uninstallFixture 通过真实安装事务登记一个插件，返回 Store、当前记录与安装根。
func uninstallFixture(t *testing.T) (*Store, catalog.Record, string) {
	t.Helper()
	requireStorePlatform(t)

	root := t.TempDir()
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})
	filename := storePackage(t, t.TempDir(), "uninstall.nspp", "1.0.0")
	result := mustCommit(t, store, mustPrepare(t, store, filename), "")

	return store, result.Record, root
}

func requirePathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("path %q still exists or stat failed: %v", path, err)
	}
}

// TestStoreUninstallRemovesFilesAndKeepsData 验证整个插件目录被移除，而安装根
// 下的插件数据与无关文件不受影响；重开 Store 后 Catalog 保持为空。
func TestStoreUninstallRemovesFilesAndKeepsData(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, t.TempDir(), "first.nspp", "1.0.0")), "")
	second := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, t.TempDir(), "second.nspp", "2.0.0")), first.Record.TransactionID)
	record := second.Record

	dataFile := filepath.Join(root, "plugin-data", record.Manifest.ID, "notes.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("用户数据必须保留"), 0o600); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(root, "unrelated.txt")
	if err := os.WriteFile(unknown, []byte("无关文件"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := store.Uninstall(t.Context(), record)
	if err != nil || !result.Committed {
		t.Fatalf("Uninstall() = %v, %v; want committed", result, err)
	}
	if records := store.Snapshot(); len(records) != 0 {
		t.Fatalf("Snapshot() = %+v, want empty", records)
	}
	requirePathMissing(t, filepath.Join(root, record.Manifest.ID))
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "用户数据必须保留" {
		t.Fatalf("plugin data changed: %q, %v", data, err)
	}
	if data, err := os.ReadFile(unknown); err != nil || string(data) != "无关文件" {
		t.Fatalf("unrelated root file changed: %q, %v", data, err)
	}

	// 重开必须只加载空的 Catalog，且把插件数据目录视为无记录目录而非损坏插件。
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Store.Close() error = %v", err)
		}
	}()
	if records := reopened.Snapshot(); len(records) != 0 {
		t.Fatalf("reopened Snapshot() = %+v, want empty", records)
	}
}

// TestStoreUninstallRejectsStaleRecord 验证内存或磁盘记录变化时不删除任何内容。
func TestStoreUninstallRejectsStaleRecord(t *testing.T) {
	t.Parallel()

	t.Run("内存记录", func(t *testing.T) {
		t.Parallel()
		store, record, root := uninstallFixture(t)
		stale := record.Clone()
		stale.Enabled = !stale.Enabled
		result, err := store.Uninstall(t.Context(), stale)
		if result.Committed || !errors.Is(err, ErrTransactionConflict) {
			t.Fatalf("Uninstall(stale) = %v, %v; want conflict", result, err)
		}
		if len(store.Snapshot()) != 1 {
			t.Fatal("stale uninstall changed the snapshot")
		}
		if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
			t.Fatalf("stale uninstall removed plugin files: %v", err)
		}
	})

	t.Run("磁盘 current", func(t *testing.T) {
		t.Parallel()
		store, record, root := uninstallFixture(t)
		drifted := record.Clone()
		drifted.Enabled = !drifted.Enabled
		writeCurrentFile(t, root, drifted)
		result, err := store.Uninstall(t.Context(), record)
		if result.Committed || !errors.Is(err, ErrTransactionConflict) {
			t.Fatalf("Uninstall(drifted disk) = %v, %v; want conflict", result, err)
		}
		if len(store.Snapshot()) != 1 {
			t.Fatal("drifted current uninstall changed the snapshot")
		}
		if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
			t.Fatalf("drifted current uninstall removed plugin files: %v", err)
		}
	})
}

// TestStoreUninstallRenameFailureKeepsPlugin 验证重命名未发生时保持完整安装并可重试。
func TestStoreUninstallRenameFailureKeepsPlugin(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	rename := store.ops.rename
	store.ops.rename = func(*os.Root, string, string) error { return errInjected }
	result, err := store.Uninstall(t.Context(), record)
	commitErr, ok := errors.AsType[*CommitError](err)
	if result.Committed || !ok || commitErr.State != CommitNotCommitted {
		t.Fatalf("Uninstall() = %v, %v; want not committed", result, err)
	}
	if len(store.Snapshot()) != 1 {
		t.Fatal("failed rename changed the snapshot")
	}
	if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
		t.Fatalf("failed rename lost plugin files: %v", err)
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))

	// 未到达提交点不能阻塞后续写入；恢复原语后可以完成卸载。
	store.ops.rename = rename
	result, err = store.Uninstall(t.Context(), record)
	if err != nil || !result.Committed {
		t.Fatalf("retry Uninstall() = %v, %v", result, err)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("retry uninstall did not remove the record")
	}
}

// TestStoreUninstallObservesCompletedRename 验证重命名实际完成但返回错误时按已提交处理。
func TestStoreUninstallObservesCompletedRename(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	rename := store.ops.rename
	store.ops.rename = func(root *os.Root, oldLogical, newLogical string) error {
		if err := rename(root, oldLogical, newLogical); err != nil {
			return err
		}

		return errInjected
	}
	result, err := store.Uninstall(t.Context(), record)
	commitErr, ok := errors.AsType[*CommitError](err)
	if !result.Committed || !ok || commitErr.State != CommitPublished || !errors.Is(err, errInjected) {
		t.Fatalf("Uninstall() = %v, %v; want published with cause", result, err)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("observed commit did not remove the record")
	}
	requirePathMissing(t, filepath.Join(root, record.Manifest.ID))
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
	// 仅重命名返回错误、收尾成功时不要求恢复。
	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() after clean published uninstall = %v", err)
	}
}

// TestStoreUninstallCleanupFailureRequiresRecovery 验证提交后清理失败会阻塞写入，
// 并在原语恢复后由 Recover 重试清理。
func TestStoreUninstallCleanupFailureRequiresRecovery(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	removeAll := store.ops.removeAll
	store.ops.removeAll = func(*os.Root, string) error { return errInjected }
	result, err := store.Uninstall(t.Context(), record)
	commitErr, ok := errors.AsType[*CommitError](err)
	if !result.Committed || !ok || commitErr.State != CommitPublished || !errors.Is(err, ErrCleanup) {
		t.Fatalf("Uninstall() = %v, %v; want published cleanup failure", result, err)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("published uninstall kept the record")
	}
	requirePathMissing(t, filepath.Join(root, record.Manifest.ID))
	if err := store.checkWritable(); !errors.Is(err, ErrNeedsRecovery) {
		t.Fatalf("checkWritable() = %v, want ErrNeedsRecovery", err)
	}
	if err := store.Recover(t.Context()); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Recover() with failing removal = %v, want ErrRecovery", err)
	}

	// 恢复清理原语后，Recover 删除已验证的卸载暂存并解除阻塞。
	store.ops.removeAll = removeAll
	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() after restoring removal = %v", err)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("recovery installed a removed plugin")
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
	if err := store.checkWritable(); err != nil {
		t.Fatalf("checkWritable() after recovery = %v", err)
	}
}

func TestStoreUninstallCleanupIntentIsDiscardedBeforeCommit(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	dataFile := filepath.Join(root, pluginDataDirname, record.Manifest.ID, "keep.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	rename := store.ops.rename
	store.ops.rename = func(*os.Root, string, string) error { return errInjected }
	result, err := store.UninstallWithData(t.Context(), record, true)
	commitErr, ok := errors.AsType[*CommitError](err)
	if result.Committed || !ok || commitErr.State != CommitNotCommitted {
		t.Fatalf("UninstallWithData() = %v, %v; want not committed", result, err)
	}
	store.ops.rename = rename

	cleanups, err := store.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 0 {
		t.Fatalf("PendingUninstallCleanups() = %+v, %v; want no intent", cleanups, err)
	}
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "keep" {
		t.Fatalf("pre-commit uninstall changed persistent data: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
		t.Fatalf("pre-commit uninstall removed plugin files: %v", err)
	}
}

func TestStoreUninstallCancellationAfterIntentWriteDoesNotCommit(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	createFile := store.ops.createFile
	store.ops.createFile = func(root *os.Root, logical string, data []byte) (bool, error) {
		created, err := createFile(root, logical, data)
		if strings.HasSuffix(logical, ".json") {
			cancel()
		}
		return created, err
	}
	result, err := store.UninstallWithData(ctx, record, true)
	if result.Committed || !errors.Is(err, context.Canceled) {
		t.Fatalf("UninstallWithData(canceled after intent) = %v, %v; want canceled before commit", result, err)
	}
	store.ops.createFile = createFile
	cleanups, err := store.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 0 {
		t.Fatalf("PendingUninstallCleanups() = %+v, %v; want no pre-commit intent", cleanups, err)
	}
	if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
		t.Fatalf("canceled uninstall moved plugin files: %v", err)
	}
}

func TestStoreUninstallCleanupIntentSurvivesReopenAndTracksSteps(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	id := record.Manifest.ID
	dataFile := filepath.Join(root, pluginDataDirname, id, "keep-until-retry.txt")
	tempFile := filepath.Join(root, pluginTempDirname, id, "scratch.tmp")
	for _, path := range []string{dataFile, tempFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("pending"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	removeAll := store.ops.removeAll
	store.ops.removeAll = func(*os.Root, string) error { return errInjected }
	result, err := store.UninstallWithData(t.Context(), record, true)
	commitErr, ok := errors.AsType[*CommitError](err)
	if !result.Committed || !ok || commitErr.State != CommitPublished {
		t.Fatalf("UninstallWithData() = %v, %v; want published cleanup failure", result, err)
	}
	store.ops.removeAll = removeAll
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Store.Close() error = %v", err)
		}
	}()
	cleanups, err := reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 {
		t.Fatalf("PendingUninstallCleanups() = %+v, %v; want one cleanup", cleanups, err)
	}
	cleanup := cleanups[0]
	if cleanup.PluginID != id || cleanup.TransactionID != record.TransactionID ||
		!cleanup.DeleteData || !cleanup.DataPending || !cleanup.TempPending ||
		cleanup.LegacyStoragePending || cleanup.GrantPending {
		t.Fatalf("persisted cleanup = %+v", cleanup)
	}
	if err := reopened.CompleteUninstallGrantCleanup(t.Context(), id, record.TransactionID); !errors.Is(err, ErrRecovery) {
		t.Fatalf("旧日志接受了未请求的授权清理：%v", err)
	}

	if err := reopened.RemovePluginTemp(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := reopened.CompleteUninstallTempCleanup(t.Context(), id, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallTempCleanup() error = %v", err)
	}
	cleanups, err = reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 || cleanups[0].TempPending || !cleanups[0].DataPending {
		t.Fatalf("pending cleanup after temp step = %+v, %v", cleanups, err)
	}

	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "pending" {
		t.Fatalf("persistent data changed before explicit cleanup: %q, %v", data, err)
	}
	if err := reopened.RemovePluginData(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := reopened.CompleteUninstallDataCleanup(t.Context(), id, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallDataCleanup() error = %v", err)
	}
	cleanups, err = reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 0 {
		t.Fatalf("PendingUninstallCleanups() after completion = %+v, %v", cleanups, err)
	}
}

func TestStoreUninstallHostCleanupKeepsDataByDefault(test *testing.T) {
	test.Parallel()
	store, record, _ := uninstallFixture(test)
	result, err := store.UninstallWithHostCleanup(test.Context(), record, false)
	if err != nil || !result.Committed {
		test.Fatalf("默认卸载失败：%+v, %v", result, err)
	}
	id := record.Manifest.ID
	for _, complete := range []func(context.Context, string, string) error{
		store.CompleteUninstallLegacyStorageCleanup, store.CompleteUninstallDataCleanup,
	} {
		if err := complete(test.Context(), id, record.TransactionID); !errors.Is(err, ErrRecovery) {
			test.Fatalf("未请求的数据清理被标记完成：%v", err)
		}
	}
	cleanups, err := store.PendingUninstallCleanups(test.Context())
	want := UninstallCleanup{PluginID: id, TransactionID: record.TransactionID, TempPending: true, GrantPending: true}
	if err != nil || len(cleanups) != 1 || cleanups[0] != want {
		test.Fatalf("默认卸载应只清理临时目录和授权：%+v, %v", cleanups, err)
	}
	if err := store.CompleteUninstallTempCleanup(test.Context(), id, record.TransactionID); err != nil {
		test.Fatal(err)
	}
	if err := store.CompleteUninstallGrantCleanup(test.Context(), id, record.TransactionID); err != nil {
		test.Fatal(err)
	}
	if pending, err := store.PendingUninstallCleanups(test.Context()); err != nil || len(pending) != 0 {
		test.Fatalf("默认卸载仍有待处理步骤：%+v, %v", pending, err)
	}
}

// TestStoreUninstallHostCleanupIntentSurvivesReopen 验证宿主侧清理意图与
// plugin-data 清理使用同一安装事务，但两个宿主步骤仍可分别续做。
func TestStoreUninstallHostCleanupIntentSurvivesReopen(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	result, err := store.UninstallWithHostCleanup(t.Context(), record, true)
	if !result.Committed || err != nil {
		t.Fatalf("UninstallWithHostCleanup() = %v, %v; want committed", result, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Store.Close() error = %v", err)
		}
	}()
	cleanups, err := reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 {
		t.Fatalf("PendingUninstallCleanups() = %+v, %v; want one cleanup", cleanups, err)
	}
	cleanup := cleanups[0]
	if !cleanup.LegacyStoragePending || !cleanup.GrantPending || !cleanup.DataPending {
		t.Fatalf("host cleanup state = %+v", cleanup)
	}
	if err := reopened.CompleteUninstallLegacyStorageCleanup(t.Context(), record.Manifest.ID, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallLegacyStorageCleanup() error = %v", err)
	}
	cleanups, err = reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 || cleanups[0].LegacyStoragePending || !cleanups[0].GrantPending {
		t.Fatalf("pending state after storage cleanup = %+v, %v", cleanups, err)
	}
	if err := reopened.CompleteUninstallGrantCleanup(t.Context(), record.Manifest.ID, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallGrantCleanup() error = %v", err)
	}
	if err := reopened.CompleteUninstallDataCleanup(t.Context(), record.Manifest.ID, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallDataCleanup() error = %v", err)
	}
	if err := reopened.CompleteUninstallTempCleanup(t.Context(), record.Manifest.ID, record.TransactionID); err != nil {
		t.Fatalf("CompleteUninstallTempCleanup() error = %v", err)
	}
	if cleanups, err = reopened.PendingUninstallCleanups(t.Context()); err != nil || len(cleanups) != 0 {
		t.Fatalf("PendingUninstallCleanups() after host cleanup = %+v, %v", cleanups, err)
	}
}

func TestStoreRecoverCompletesUninstallAfterCommitMarkerFailure(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	dataFile := filepath.Join(root, pluginDataDirname, record.Manifest.ID, "must-survive-first-open.txt")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}

	createFile := store.ops.createFile
	store.ops.createFile = func(root *os.Root, logical string, data []byte) (bool, error) {
		if strings.Contains(logical, ".committed.done") {
			return false, errInjected
		}
		return createFile(root, logical, data)
	}
	result, err := store.UninstallWithData(t.Context(), record, true)
	commitErr, ok := errors.AsType[*CommitError](err)
	if !result.Committed || !ok || commitErr.State != CommitPublished {
		t.Fatalf("UninstallWithData() = %v, %v; want published marker failure", result, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "pending" {
		t.Fatalf("data was deleted before commit recovery: %q, %v", data, err)
	}

	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Store.Close() error = %v", err)
		}
	}()
	cleanups, err := reopened.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 1 || !cleanups[0].DataPending {
		t.Fatalf("PendingUninstallCleanups() after recovery = %+v, %v", cleanups, err)
	}
	requirePathMissing(t, filepath.Join(root, stagingDirname,
		uninstallStagingPrefix+record.TransactionID))
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "pending" {
		t.Fatalf("recovery itself deleted persistent data: %q, %v", data, err)
	}
}

func TestStoreUninstallCleanupIntentDoesNotTargetReinstalledPlugin(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	removeAll := store.ops.removeAll
	store.ops.removeAll = func(*os.Root, string) error { return errInjected }
	result, err := store.UninstallWithData(t.Context(), record, true)
	if !result.Committed || err == nil {
		t.Fatalf("UninstallWithData() = %v, %v; want committed cleanup failure", result, err)
	}
	store.ops.removeAll = removeAll
	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() before reinstall = %v", err)
	}

	filename := storePackage(t, t.TempDir(), "reinstalled.nspp", "1.0.1")
	prepared := mustPrepare(t, store, filename)
	installed := mustCommit(t, store, prepared, "")
	newDataFile := filepath.Join(root, pluginDataDirname, record.Manifest.ID, "new.txt")
	if err := os.MkdirAll(filepath.Dir(newDataFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newDataFile, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}

	cleanups, err := store.PendingUninstallCleanups(t.Context())
	if err != nil || len(cleanups) != 0 {
		t.Fatalf("PendingUninstallCleanups() = %+v, %v; want stale intent discarded", cleanups, err)
	}
	if data, err := os.ReadFile(newDataFile); err != nil || string(data) != "new" {
		t.Fatalf("old cleanup intent affected reinstalled data: %q, %v", data, err)
	}
	if current, ok := store.Lookup(record.Manifest.ID); !ok || current.TransactionID != installed.Record.TransactionID {
		t.Fatalf("reinstalled current = %+v, %v", current, ok)
	}
}

// TestStoreRecoverFinishesInterruptedUninstall 模拟提交点之后进程中断：
// 插件目录已在 staging 下，重开 Store 必须完成清理而不把它当成损坏插件。
func TestStoreRecoverFinishesInterruptedUninstall(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	staging := "nspark-uninstall-" + record.TransactionID
	if err := os.Rename(filepath.Join(root, record.Manifest.ID),
		filepath.Join(root, stagingDirname, staging)); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Store.Close() error = %v", err)
		}
	}()
	if records := reopened.Snapshot(); len(records) != 0 {
		t.Fatalf("Snapshot() = %+v, want empty", records)
	}
	requirePathMissing(t, filepath.Join(root, stagingDirname, staging))
}

// TestStoreUninstallRequiresRealStagingDirectory 验证 staging 被外部替换后
// 既不重命名插件，也不按残留清理，而是让 Store 保持待恢复。
func TestStoreUninstallRequiresRealStagingDirectory(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	staging := filepath.Join(root, stagingDirname)
	if err := os.RemoveAll(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := store.Uninstall(t.Context(), record)
	if result.Committed || !errors.Is(err, ErrUnsafeMetadata) {
		t.Fatalf("Uninstall() = %v, %v; want unsafe staging", result, err)
	}
	if len(store.Snapshot()) != 1 {
		t.Fatal("unsafe staging changed the snapshot")
	}
	if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
		t.Fatalf("unsafe staging removed plugin files: %v", err)
	}
	if err := store.Recover(t.Context()); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Recover() = %v, want ErrRecovery for replaced staging", err)
	}
}

// TestStoreRecoverRejectsLinkedStagingDirectory 验证 staging 被替换为链接时
// 恢复不会跟随到安装根外删除内容。
func TestStoreRecoverRejectsLinkedStagingDirectory(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("根外内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(root, stagingDirname)
	if err := os.RemoveAll(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, staging); err != nil {
		t.Skipf("cannot create staging symlink: %v", err)
	}

	result, err := store.Uninstall(t.Context(), record)
	if result.Committed || !errors.Is(err, ErrUnsafeMetadata) {
		t.Fatalf("Uninstall() = %v, %v; want unsafe staging", result, err)
	}
	if err := store.Recover(t.Context()); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Recover() = %v, want ErrRecovery for linked staging", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "根外内容" {
		t.Fatalf("recovery followed staging link: %q, %v", data, err)
	}
}

// TestStoreRecoverPreservesUnknownStaging 验证恢复只清理合法卸载暂存，
// 未知文件和其他前缀的暂存必须原样保留。
func TestStoreRecoverPreservesUnknownStaging(t *testing.T) {
	t.Parallel()
	store, _, root := uninstallFixture(t)

	staging := filepath.Join(root, stagingDirname)
	kept := []string{
		filepath.Join(staging, "notes.txt"),
		filepath.Join(staging, "nspark-uninstall-not-a-transaction", "file"),
		filepath.Join(staging, "nspark-install-"+strings.Repeat("A", 26), "file"),
	}
	for _, path := range kept {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("保留"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() = %v", err)
	}
	if len(store.Snapshot()) != 1 {
		t.Fatal("recovery lost the installed plugin")
	}
	for _, path := range kept {
		if data, err := os.ReadFile(path); err != nil || string(data) != "保留" {
			t.Fatalf("recovery touched unknown staging %q: %q, %v", path, data, err)
		}
	}
}

// TestStoreRemovePluginDataOnlyRemovesTarget 验证按插件 ID 删除数据只影响该插件，
// 不动其他插件数据、无关文件，也不改变已安装记录的 Catalog。
func TestStoreRemovePluginDataOnlyRemovesTarget(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	id := record.Manifest.ID

	target := filepath.Join(root, "plugin-data", id, "notes.txt")
	other := filepath.Join(root, "plugin-data", "dev.example.other", "keep.txt")
	for _, path := range []string{target, other} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := filepath.Join(root, "unrelated.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.RemovePluginData(t.Context(), id); err != nil {
		t.Fatalf("RemovePluginData() error = %v", err)
	}
	requirePathMissing(t, filepath.Join(root, "plugin-data", id))
	if data, err := os.ReadFile(other); err != nil || string(data) != "data" {
		t.Fatalf("other plugin data changed: %q, %v", data, err)
	}
	if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep" {
		t.Fatalf("unrelated root file changed: %q, %v", data, err)
	}
	if len(store.Snapshot()) != 1 {
		t.Fatalf("removing data changed the catalog: %+v", store.Snapshot())
	}

	// 再次删除同一插件数据应视为成功；没有数据目录也必须是成功的无操作。
	if err := store.RemovePluginData(t.Context(), id); err != nil {
		t.Fatalf("second RemovePluginData() error = %v", err)
	}
}

// TestStoreRemovePluginTempOnlyRemovesTemp 验证临时数据清理不误删持久化数据。
func TestStoreRemovePluginTempOnlyRemovesTemp(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)
	id := record.Manifest.ID

	tempFile := filepath.Join(root, pluginTempDirname, id, "scratch.tmp")
	dataFile := filepath.Join(root, pluginDataDirname, id, "keep.txt")
	for _, path := range []string{tempFile, dataFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.RemovePluginTemp(t.Context(), id); err != nil {
		t.Fatalf("RemovePluginTemp() error = %v", err)
	}
	requirePathMissing(t, filepath.Join(root, pluginTempDirname, id))
	if data, err := os.ReadFile(dataFile); err != nil || string(data) != "x" {
		t.Fatalf("临时数据清理误删持久化数据：%q, %v", data, err)
	}
}

// TestStoreRemovePluginDataRejectsUnsafeID 验证非法或可逃逸的插件 ID 不会删除任何内容。
func TestStoreRemovePluginDataRejectsUnsafeID(t *testing.T) {
	t.Parallel()
	store, _, root := uninstallFixture(t)

	sentinel := filepath.Join(root, "plugin-data", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"", "Dev.Example", "../escape", "dev.example.other/../x", "a"} {
		if err := store.RemovePluginData(t.Context(), id); !errors.Is(err, ErrInvalidMetadata) {
			t.Fatalf("RemovePluginData(%q) error = %v, want ErrInvalidMetadata", id, err)
		}
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
		t.Fatalf("unsafe id changed plugin data: %q, %v", data, err)
	}
}

// TestStoreUninstallCanceledBeforeCommit 验证预取消不会改动安装。
func TestStoreUninstallCanceledBeforeCommit(t *testing.T) {
	t.Parallel()
	store, record, root := uninstallFixture(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := store.Uninstall(ctx, record)
	if result.Committed || !errors.Is(err, context.Canceled) {
		t.Fatalf("Uninstall(canceled) = %v, %v", result, err)
	}
	if len(store.Snapshot()) != 1 {
		t.Fatal("canceled uninstall changed the snapshot")
	}
	if _, err := os.Stat(filepath.Join(root, record.Manifest.ID)); err != nil {
		t.Fatalf("canceled uninstall removed plugin files: %v", err)
	}
}
