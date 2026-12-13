//go:build windows && integration

package install

import (
	"bytes"
	"context"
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
)

// TestStoreCrashRecoveryWithForcedTermination 验证提交点前后强制结束进程时，
// 重启 Store 能按事务日志恢复代码与插件数据的同一状态。
//
// 测试只使用 t.TempDir 和本测试生成的小型包，不执行包内 bundle 或辅助程序。
func TestStoreCrashRecoveryWithForcedTermination(t *testing.T) {
	for _, stage := range []string{crashRecoveryPre, crashRecoveryPost} {
		t.Run(stage, func(t *testing.T) {
			root, candidate := prepareCrashRecoveryFixture(t)
			marker := filepath.Join(root, crashRecoveryMarker)

			command := exec.Command(os.Args[0], "-test.run", "^TestStoreCrashRecoveryChild$", "--",
				root, candidate, stage, marker)
			command.Env = append(os.Environ(), crashRecoveryChildEnv+"=1")
			var output bytes.Buffer
			command.Stdout = &output
			command.Stderr = &output
			if err := command.Start(); err != nil {
				t.Fatalf("start child: %v", err)
			}
			t.Cleanup(func() {
				if command.ProcessState == nil {
					_ = command.Process.Kill()
					_ = command.Wait()
				}
			})

			waitForCrashRecoveryMarker(t, marker, command, &output)
			if err := command.Process.Kill(); err != nil {
				t.Fatalf("kill child: %v", err)
			}
			if err := command.Wait(); err == nil {
				t.Fatal("child exited successfully; forced termination was not observed")
			}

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

// TestStoreCrashRecoveryChild 在替换 current 前后阻塞，供父测试调用 Windows Kill。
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

func waitForCrashRecoveryMarker(t *testing.T, marker string, command *exec.Cmd, output *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		if command.ProcessState != nil {
			t.Fatalf("child exited before marker: %s", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child did not reach crash marker: %s", output.String())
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
