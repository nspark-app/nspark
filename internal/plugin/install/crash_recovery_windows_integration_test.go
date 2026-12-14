//go:build windows && integration

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

const (
	crashRecoveryChildEnv = "NSPARK_INSTALL_CRASH_RECOVERY_CHILD"
	crashRecoveryMarker   = "crash-recovery-ready"
	crashRecoveryPre      = "before-current"
	crashRecoveryPost     = "after-current"
	crashBeforeRemoval    = "before-uninstall-rename"
	crashAfterRemoval     = "after-uninstall-rename"
	crashAfterMarker      = "after-uninstall-commit-marker"
	crashBeforeDataMarker = "before-data-marker"
	crashAfterDataMarker  = "after-data-marker"
)

// TestStoreCrashRecoveryWithForcedTermination 验证提交点前后强制结束进程时，
// 重启 Store 能按事务日志恢复代码与插件数据的同一状态。
//
// 测试只使用 t.TempDir 和本测试生成的小型包，不执行包内 bundle 或辅助程序。
func TestStoreCrashRecoveryWithForcedTermination(t *testing.T) {
	for _, stage := range []string{crashRecoveryPre, crashRecoveryPost} {
		t.Run(stage, func(t *testing.T) {
			root, candidate := prepareCrashRecoveryFixture(t)
			terminateCrashRecoveryChild(t, root, candidate, stage)

			store := openStore(t, root)
			defer func() {
				if err := store.Close(); err != nil {
					t.Errorf("Store.Close() error = %v", err)
				}
			}()

			current, ok := store.Lookup(storeTestID)
			if !ok {
				t.Fatal("recovered Store has no current plugin")
			}
			wantVersion := "1.0.0"
			wantValue := "old"
			if stage == crashRecoveryPost {
				wantVersion = "2.0.0"
				wantValue = "new"
			}
			if current.Manifest.Version != wantVersion {
				t.Fatalf("recovered version = %q, want %q", current.Manifest.Version, wantVersion)
			}
			plugin, err := store.PluginStorage(storeTestID)
			if err != nil {
				t.Fatal(err)
			}
			if value, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || value != wantValue {
				t.Fatalf("recovered data = (%q, %v, %v), want (%q, true, nil)", value, found, err, wantValue)
			}
			assertCrashRecoveryEvidenceGone(t, root, current)
		})
	}
}

// 卸载提交前保留安装和数据，提交后只续做没有完成标记的清理步骤。
func TestStoreUninstallRecoveryWithForcedTermination(test *testing.T) {
	for _, stage := range []string{crashBeforeRemoval, crashAfterRemoval, crashAfterMarker, crashBeforeDataMarker, crashAfterDataMarker} {
		test.Run(stage, func(test *testing.T) {
			root, _ := prepareCrashRecoveryFixture(test)
			record := readCurrentRecord(test, root, storeTestID)
			terminateCrashRecoveryChild(test, root, "uninstall", stage)
			store := openStore(test, root)
			test.Cleanup(func() {
				if err := store.Close(); err != nil {
					test.Error(err)
				}
			})
			current, installed := store.Lookup(storeTestID)
			if installed != (stage == crashBeforeRemoval) || installed && current.TransactionID != record.TransactionID {
				test.Fatalf("恢复了错误的安装状态：%+v, installed=%v", current, installed)
			}
			staging := filepath.Join(root, stagingDirname, uninstallStagingPrefix+record.TransactionID)
			if _, err := os.Lstat(staging); !errors.Is(err, os.ErrNotExist) {
				test.Fatalf("卸载暂存未清理：%v", err)
			}
			removedData := stage == crashBeforeDataMarker || stage == crashAfterDataMarker
			plugin, err := store.PluginStorage(storeTestID)
			if err != nil {
				test.Fatal(err)
			}
			value, found, err := plugin.GetItem(test.Context(), "value")
			if err != nil || found == removedData || found && value != "old" {
				test.Fatalf("恢复的数据异常：%q, %v, %v", value, found, err)
			}
			pending, err := store.PendingUninstallCleanups(test.Context())
			if err != nil {
				test.Fatal(err)
			}
			if installed {
				if len(pending) != 0 {
					test.Fatalf("未提交的卸载留下清理意图：%+v", pending)
				}
				return
			}
			want := UninstallCleanup{
				PluginID: storeTestID, TransactionID: record.TransactionID, DeleteData: true,
				TempPending: !removedData, DataPending: stage != crashAfterDataMarker,
				LegacyStoragePending: true, GrantPending: true,
			}
			if len(pending) != 1 || pending[0] != want {
				test.Fatalf("恢复的待办 = %+v，期望 %+v", pending, want)
			}
		})
	}
}

// TestStoreCrashRecoveryChild 在指定提交点阻塞，供父测试调用 Windows Kill。
func TestStoreCrashRecoveryChild(t *testing.T) {
	if os.Getenv(crashRecoveryChildEnv) != "1" {
		return
	}
	arguments, err := argumentsAfterSeparator(os.Args)
	if err != nil || len(arguments) != 4 {
		t.Fatalf("child arguments = %v, %v", arguments, err)
	}
	root, candidate, stage, marker := arguments[0], arguments[1], arguments[2], arguments[3]

	store := openStore(t, root)
	if candidate == "uninstall" {
		interruptUninstall(t, store, stage, marker)
		return
	}
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	prepared, err := store.Prepare(t.Context(), candidate, policy)
	if err != nil {
		t.Fatal(err)
	}
	migration, err := store.storage.PrepareMigration(t.Context(), storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := migration.Plugin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.SetItem(t.Context(), "value", "new"); err != nil {
		t.Fatal(err)
	}

	operations := defaultStoreOperations()
	store.ops.replace = func(root *os.Root, temporary, current string) error {
		if stage == crashRecoveryPre {
			blockCrashRecoveryChild(t, marker)
		}
		if err := operations.replace(root, temporary, current); err != nil {
			return err
		}
		if stage == crashRecoveryPost {
			blockCrashRecoveryChild(t, marker)
		}
		return nil
	}
	_, _ = store.CommitWithDataMigration(context.Background(), prepared,
		readCurrentRecord(t, root, storeTestID).TransactionID, migration)
	t.Fatal("commit returned before the parent terminated the child")
}

func prepareCrashRecoveryFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	sourceDir := t.TempDir()
	store := openStore(t, root)
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	initial := writePackage(t, sourceDir, "initial.nspp", storePackageEntries(t,
		storeManifestWithSchema("1.0.0", 1, ""), "1.0.0")...)
	prepared, err := store.Prepare(t.Context(), initial, policy)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.Commit(t.Context(), prepared, "")
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	candidate := writePackage(t, sourceDir, "candidate.nspp", storePackageEntries(t,
		storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...)
	if result.Record.Manifest.Version != "1.0.0" {
		t.Fatalf("fixture version = %q", result.Record.Manifest.Version)
	}
	return root, candidate
}

func interruptUninstall(test *testing.T, store *Store, stage, marker string) {
	test.Helper()
	record, ok := store.Lookup(storeTestID)
	if !ok {
		test.Fatal("卸载前缺少安装记录")
	}
	operations := defaultStoreOperations()
	store.ops.rename = func(root *os.Root, source, destination string) error {
		if stage == crashBeforeRemoval {
			blockCrashRecoveryChild(test, marker)
		}
		if err := operations.rename(root, source, destination); err != nil {
			return err
		}
		if stage == crashAfterRemoval {
			blockCrashRecoveryChild(test, marker)
		}
		return nil
	}
	store.ops.createFile = func(root *os.Root, name string, data []byte) (bool, error) {
		created, err := operations.createFile(root, name, data)
		if err == nil && stage == crashAfterMarker && name == uninstallCleanupMarkerPath(record.TransactionID, "committed") {
			blockCrashRecoveryChild(test, marker)
		}
		return created, err
	}
	ctx := test.Context()
	if _, err := store.UninstallWithHostCleanup(ctx, record, true); err != nil {
		test.Fatal(err)
	}
	if err := store.RemovePluginTemp(ctx, storeTestID); err != nil {
		test.Fatal(err)
	}
	if err := store.CompleteUninstallTempCleanup(ctx, storeTestID, record.TransactionID); err != nil {
		test.Fatal(err)
	}
	if err := store.RemovePluginData(ctx, storeTestID); err != nil {
		test.Fatal(err)
	}
	if stage == crashBeforeDataMarker {
		blockCrashRecoveryChild(test, marker)
	}
	if err := store.CompleteUninstallDataCleanup(ctx, storeTestID, record.TransactionID); err != nil {
		test.Fatal(err)
	}
	if stage == crashAfterDataMarker {
		blockCrashRecoveryChild(test, marker)
	}
	test.Fatalf("未到达断点 %q", stage)
}

func terminateCrashRecoveryChild(test *testing.T, root, candidate, stage string) {
	test.Helper()
	marker := filepath.Join(root, crashRecoveryMarker)
	ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run", "^TestStoreCrashRecoveryChild$", "--",
		root, candidate, stage, marker)
	command.Env = append(os.Environ(), crashRecoveryChildEnv+"=1")
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Start(); err != nil {
		test.Fatal(err)
	}
	// 只在 Wait 完成后读取输出，确保失败和超时路径也回收子进程。
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case err := <-exited:
			test.Fatalf("子进程提前退出：%v, %s", err, output.String())
		case <-poll.C:
			if _, err := os.Stat(marker); err != nil {
				continue
			}
			killErr := command.Process.Kill()
			waitErr := <-exited
			if killErr != nil || waitErr == nil {
				test.Fatalf("强制结束失败：%v, %v, %s", killErr, waitErr, output.String())
			}
			return
		}
	}
}

func blockCrashRecoveryChild(t *testing.T, marker string) {
	t.Helper()
	if err := os.WriteFile(marker, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		time.Sleep(time.Second)
	}
}

func assertCrashRecoveryEvidenceGone(t *testing.T, root string, record catalog.Record) {
	t.Helper()
	journalDir := filepath.Join(root, record.Manifest.ID, transactionsDirname)
	entries, err := os.ReadDir(journalDir)
	if err != nil {
		t.Fatalf("read recovered journal directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			t.Fatalf("recovery left transaction journal %q", entry.Name())
		}
	}
}

func argumentsAfterSeparator(arguments []string) ([]string, error) {
	for index, argument := range arguments {
		if argument == "--" {
			return arguments[index+1:], nil
		}
	}
	return nil, fmt.Errorf("missing argument separator")
}
