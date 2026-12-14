package install

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// storeTestTxAlt 是第二个合法事务 ID，全部由允许字符 B 组成。
const storeTestTxAlt = "CCCCCCCCCCCCCCCCCCCCCCCCCC"

func TestMissingResourceRecoveryUninstall(test *testing.T) {
	for _, scenario := range []string{"entry", "icon", "repaired", "changed", "invalid icon", "unfinished transaction", "other corrupt record"} {
		test.Run(scenario, func(test *testing.T) {
			test.Parallel()
			store, record, root := uninstallFixture(test)
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			resource := record.Manifest.Entry
			if scenario == "icon" || scenario == "invalid icon" {
				resource = record.Manifest.Icon
			}
			filename := filepath.Join(versionDir(root, record), filepath.FromSlash(resource))
			if err := os.Remove(filename); err != nil {
				test.Fatal(err)
			}
			switch scenario {
			case "other corrupt record":
				other := filepath.Join(root, "zz.other")
				if err := os.Mkdir(other, 0o700); err != nil {
					test.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(other, currentFilename), []byte("{"), 0o600); err != nil {
					test.Fatal(err)
				}
			case "invalid icon":
				if err := os.Mkdir(filename, 0o700); err != nil {
					test.Fatal(err)
				}
			case "unfinished transaction":
				writeJournalFile(test, root, transactionJournal{
					FormatVersion: journalFormatVersion, TransactionID: record.TransactionID,
					Staging: stagingDirname + "/" + stagingPattern + "pending", Record: record,
				})
			}
			opened, err := OpenStore(test.Context(), root)
			if opened != nil || !errors.Is(err, ErrRecovery) {
				test.Fatalf("资源异常时正常打开了安装根：%v", err)
			}
			issue, ok := errors.AsType[*MissingResourceError](err)
			if scenario == "invalid icon" || scenario == "unfinished transaction" || scenario == "other corrupt record" {
				if ok {
					test.Fatal("资源类型错误或未完成事务不应提供卸载入口")
				}
				return
			}
			if !ok || !reflect.DeepEqual(issue.Record(), record) {
				test.Fatalf("未提供缺失资源的完整记录：%v", err)
			}
			switch scenario {
			case "repaired":
				if err := os.WriteFile(filename, []byte("restored"), 0o600); err != nil {
					test.Fatal(err)
				}
			case "changed":
				record.Enabled = !record.Enabled
				writeCurrentFile(test, root, record)
			}
			result, err := issue.Uninstall(test.Context(), scenario == "icon")
			if scenario == "repaired" || scenario == "changed" {
				if result.Committed || !errors.Is(err, ErrTransactionConflict) || !reflect.DeepEqual(readCurrentRecord(test, root, record.Manifest.ID), record) {
					test.Fatalf("旧确认未被拒绝或改变了安装记录：%+v, %v", result, err)
				}
				return
			}
			if !result.Committed || err != nil {
				test.Fatalf("卸载缺失资源的插件失败：%+v, %v", result, err)
			}
			reopened := openStore(test, root)
			defer reopened.Close()
			pending, err := reopened.PendingUninstallCleanups(test.Context())
			if err != nil || len(reopened.Snapshot()) != 0 || len(pending) != 1 || !pending[0].GrantPending ||
				pending[0].DataPending != (scenario == "icon") || pending[0].LegacyStoragePending != pending[0].DataPending {
				test.Fatalf("卸载后清理意图异常：%+v, %v", pending, err)
			}
		})
	}
}

func TestRecoverRollsBackFirstInstall(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	record := storeRecord(t, "1.0.0", storeTestTx, false)
	staging := writeStagingTree(t, root, "first", "1.0.0")
	writeVersionTree(t, root, record)
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTx,
		PreviousTransactionID: "",
		Staging:               staging,
		Record:                record,
	})

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	assertPathMissing(t, filepath.Join(root, filepath.FromSlash(record.Directory)))
	assertPathMissing(t, filepath.Join(root, filepath.FromSlash(staging)))
	assertPathMissing(t, journalPath)
	assertPathMissing(t, filepath.Join(root, storeTestID, currentFilename))
	if snapshot := store.Snapshot(); len(snapshot) != 0 {
		t.Fatalf("Snapshot() after first-install rollback = %+v", snapshot)
	}
}

func TestRecoverRollsBackUpdate(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oldRecord := storeRecord(t, "1.0.0", storeTestTx, true)
	writeVersionTree(t, root, oldRecord)
	writeCurrentFile(t, root, oldRecord)

	newRecord := storeRecord(t, "2.0.0", storeTestTxAlt, true)
	staging := writeStagingTree(t, root, "update", "2.0.0")
	writeVersionTree(t, root, newRecord)
	previousRecord := oldRecord.Clone()
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTxAlt,
		PreviousTransactionID: storeTestTx,
		PreviousRecord:        &previousRecord,
		Staging:               staging,
		Record:                newRecord,
	})

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	assertPathMissing(t, filepath.Join(root, filepath.FromSlash(newRecord.Directory)))
	assertPathMissing(t, filepath.Join(root, filepath.FromSlash(staging)))
	assertPathMissing(t, journalPath)

	// 旧 current 与旧版本保持不变。
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != oldRecord.TransactionID {
		t.Fatalf("current transaction = %q, want %q", got.TransactionID, oldRecord.TransactionID)
	}
	if data, err := os.ReadFile(filepath.Join(versionDir(root, oldRecord), "bundle.js")); err != nil || string(data) != "console.log('1.0.0');" {
		t.Fatalf("old version content = %q, %v", data, err)
	}
	got, ok := store.Lookup(storeTestID)
	if !ok || got.TransactionID != oldRecord.TransactionID {
		t.Fatalf("Lookup() = %+v, %v", got, ok)
	}
}

func TestRecoverRejectsCurrentWithMatchingTransactionButDifferentRecord(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	journalRecord := storeRecord(t, "2.0.0", storeTestTxAlt, true)
	currentRecord := journalRecord.Clone()
	currentRecord.Enabled = false
	writeVersionTree(t, root, journalRecord)
	writeCurrentFile(t, root, currentRecord)
	staging := writeStagingTree(t, root, "same-tx-different-record", "2.0.0")
	previousRecord := storeRecord(t, "1.0.0", storeTestTx, true)
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTxAlt,
		PreviousTransactionID: storeTestTx,
		PreviousRecord:        &previousRecord,
		Staging:               staging,
		Record:                journalRecord,
	})

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("journal removed: %v", err)
	}
	if _, err := os.Stat(versionDir(root, journalRecord)); err != nil {
		t.Fatalf("version removed: %v", err)
	}
	if got := readCurrentRecord(t, root, storeTestID); got.Enabled {
		t.Fatal("current record changed during recovery")
	}
}

func TestRecoverKeepsPublishedVersion(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oldRecord := storeRecord(t, "1.0.0", storeTestTx, true)
	newRecord := storeRecord(t, "2.0.0", storeTestTxAlt, true)
	writeVersionTree(t, root, newRecord)
	writeCurrentFile(t, root, newRecord)
	staging := writeStagingTree(t, root, "published", "2.0.0")
	previousRecord := oldRecord.Clone()
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTxAlt,
		PreviousTransactionID: storeTestTx,
		PreviousRecord:        &previousRecord,
		Staging:               staging,
		Record:                newRecord,
	})

	tempPath := filepath.Join(root, storeTestID, currentFilename+"."+storeTestTxAlt+".tmp")
	if err := os.WriteFile(tempPath, []byte("temp"), 0o644); err != nil {
		t.Fatalf("write temp error = %v", err)
	}

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	// current 指向目标：保留版本，清理暂存、临时文件与日志。
	if _, err := os.Stat(versionDir(root, newRecord)); err != nil {
		t.Fatalf("published version removed: %v", err)
	}
	assertPathMissing(t, filepath.Join(root, filepath.FromSlash(staging)))
	assertPathMissing(t, tempPath)
	assertPathMissing(t, journalPath)

	got, ok := store.Lookup(storeTestID)
	if !ok || got.TransactionID != newRecord.TransactionID {
		t.Fatalf("Lookup() = %+v, %v", got, ok)
	}
	_ = oldRecord
}

func TestRecoverRejectsCorruptCurrent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	record := storeRecord(t, "1.0.0", storeTestTx, false)
	writeVersionTree(t, root, record)
	currentPath := filepath.Join(root, storeTestID, currentFilename)
	if err := os.WriteFile(currentPath, []byte("{broken"), 0o644); err != nil {
		t.Fatalf("write corrupt current error = %v", err)
	}

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}

	// 损坏证据保留，不误删版本目录。
	if _, err := os.Stat(versionDir(root, record)); err != nil {
		t.Fatalf("version directory removed: %v", err)
	}
	if data, err := os.ReadFile(currentPath); err != nil || string(data) != "{broken" {
		t.Fatalf("corrupt current changed: %q, %v", data, err)
	}
}

func TestRecoverRejectsContradictoryJournal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oldRecord := storeRecord(t, "1.0.0", storeTestTx, true)
	writeVersionTree(t, root, oldRecord)
	writeCurrentFile(t, root, oldRecord)

	newRecord := storeRecord(t, "2.0.0", storeTestTxAlt, true)
	staging := writeStagingTree(t, root, "contradiction", "2.0.0")
	writeVersionTree(t, root, newRecord)
	previousRecord := oldRecord.Clone()
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTxAlt,
		PreviousTransactionID: storeTestTx,
		PreviousRecord:        &previousRecord,
		Staging:               staging,
		Record:                newRecord,
	})

	// current 指向第三个事务，既不等于目标也不等于前一个引用。
	otherRecord := storeRecord(t, "3.0.0", "DDDDDDDDDDDDDDDDDDDDDDDDDD", true)
	writeCurrentFile(t, root, otherRecord)

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}

	if _, err := os.Stat(versionDir(root, newRecord)); err != nil {
		t.Fatalf("new version removed: %v", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("journal removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(staging))); err != nil {
		t.Fatalf("staging removed: %v", err)
	}
}

func TestRecoverRejectsCorruptJournal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	journalDir := filepath.Join(root, storeTestID, transactionsDirname)
	if err := os.MkdirAll(journalDir, 0o755); err != nil {
		t.Fatalf("create journal dir error = %v", err)
	}
	journalPath := filepath.Join(journalDir, storeTestTx+".json")
	if err := os.WriteFile(journalPath, []byte("{broken"), 0o644); err != nil {
		t.Fatalf("write corrupt journal error = %v", err)
	}

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("corrupt journal removed: %v", err)
	}
}

func TestRecoverRejectsStagingTraversal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	record := storeRecord(t, "1.0.0", storeTestTx, false)
	staging := writeStagingTree(t, root, "traversal", "1.0.0")
	data, err := encodeJournal(transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTx,
		PreviousTransactionID: "",
		Staging:               staging,
		Record:                record,
	})
	if err != nil {
		t.Fatalf("encodeJournal() error = %v", err)
	}
	bad := strings.Replace(string(data), `"staging":"`+staging+`"`,
		`"staging":"staging/../escape"`, 1)
	if bad == string(data) {
		t.Fatal("failed to craft traversal staging path")
	}

	journalDir := filepath.Join(root, storeTestID, transactionsDirname)
	if err := os.MkdirAll(journalDir, 0o755); err != nil {
		t.Fatalf("create journal dir error = %v", err)
	}
	journalPath := filepath.Join(journalDir, storeTestTx+".json")
	if err := os.WriteFile(journalPath, []byte(bad), 0o644); err != nil {
		t.Fatalf("write journal error = %v", err)
	}

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("journal with traversal staging removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(staging))); err != nil {
		t.Fatalf("staging removed: %v", err)
	}
}

func TestRecoverRejectsMigrationJournalTraversal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oldRecord := storeRecord(t, "1.0.0", storeTestTx, true)
	oldManifest, err := manifest.Parse([]byte(storeManifestWithSchema("1.0.0", 1, "")))
	if err != nil {
		t.Fatal(err)
	}
	oldRecord.Manifest = oldManifest
	writeVersionTree(t, root, oldRecord)
	writeCurrentFile(t, root, oldRecord)

	newRecord := storeRecord(t, "2.0.0", storeTestTxAlt, true)
	newManifest, err := manifest.Parse([]byte(storeManifestWithSchema("2.0.0", 2, "migrate")))
	if err != nil {
		t.Fatal(err)
	}
	newRecord.Manifest = newManifest
	writeVersionTree(t, root, newRecord)
	staging := writeStagingTree(t, root, "migration-traversal", "2.0.0")
	temporary := ".nspark-migration-" + strings.Repeat("A", 26)
	previousRecord := oldRecord.Clone()
	data, err := encodeJournal(transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTxAlt,
		PreviousTransactionID: storeTestTx,
		PreviousRecord:        &previousRecord,
		Staging:               staging,
		Record:                newRecord,
		DataMigration: &dataMigrationJournal{
			PluginID:           storeTestID,
			FromSchemaVersion:  1,
			ToSchemaVersion:    2,
			TemporaryDirectory: temporary,
			BackupDirectory:    temporary + "-backup",
			HasSource:          true,
		},
	})
	if err != nil {
		t.Fatalf("encodeJournal() error = %v", err)
	}
	bad := strings.Replace(string(data), `"temporaryDirectory":"`+temporary+`"`,
		`"temporaryDirectory":"../escape"`, 1)
	if bad == string(data) {
		t.Fatal("failed to craft traversal migration directory")
	}
	journalPath := filepath.Join(root, storeTestID, transactionsDirname, storeTestTxAlt+".json")
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("invalid migration journal removed: %v", err)
	}
	if _, err := os.Stat(versionDir(root, newRecord)); err != nil {
		t.Fatalf("candidate version removed: %v", err)
	}
}

func TestRecoverRejectsVersionManifestMismatch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	record := storeRecord(t, "2.0.0", storeTestTx, false)
	writeCurrentFile(t, root, record)

	// 目标版本目录存在，但实际清单仍是旧版本。
	full := versionDir(root, record)
	for name, data := range map[string]string{
		"manifest.json":   storeManifest("1.0.0"),
		"bundle.js":       "console.log('1.0.0');",
		"assets/icon.png": "PNG-1.0.0",
	} {
		path := filepath.Join(full, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create mismatch tree error = %v", err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write mismatch file error = %v", err)
		}
	}
	journalPath := writeJournalFile(t, root, transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         storeTestTx,
		PreviousTransactionID: "",
		Staging:               stagingDirname + "/" + stagingPattern + "mismatch",
		Record:                record,
	})

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Stat(full); err != nil {
		t.Fatalf("mismatched version removed: %v", err)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("journal removed: %v", err)
	}
}

func TestRecoverLeavesUnknownEvidence(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	journalDir := filepath.Join(root, storeTestID, transactionsDirname)
	if err := os.MkdirAll(journalDir, 0o755); err != nil {
		t.Fatalf("create journal dir error = %v", err)
	}
	notePath := filepath.Join(journalDir, "notes.txt")
	if err := os.WriteFile(notePath, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write note error = %v", err)
	}
	topPath := filepath.Join(root, "README.txt")
	if err := os.WriteFile(topPath, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write top note error = %v", err)
	}

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	if snapshot := store.Snapshot(); len(snapshot) != 0 {
		t.Fatalf("Snapshot() = %+v, want empty", snapshot)
	}
	for _, path := range []string{notePath, topPath} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Fatalf("unknown evidence %q = %q, %v", path, data, err)
		}
	}
}

func TestRecoverRejectsSymlinkCurrent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := filepath.Join(root, "outside.json")
	if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write target error = %v", err)
	}
	currentPath := filepath.Join(root, storeTestID, currentFilename)
	if err := os.MkdirAll(filepath.Dir(currentPath), 0o755); err != nil {
		t.Fatalf("create plugin dir error = %v", err)
	}
	if err := os.Symlink(target, currentPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	if _, err := OpenStore(t.Context(), root); !errors.Is(err, ErrRecovery) {
		t.Fatalf("OpenStore() error = %v, want ErrRecovery", err)
	}
	if _, err := os.Lstat(currentPath); err != nil {
		t.Fatalf("symlink current removed: %v", err)
	}
}
