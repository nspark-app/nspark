package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// storeTestID 是测试插件 ID，与 prepare_test.go 的清单模板一致。
const storeTestID = "dev.example.demo"

// storeTestTx 是合法的 26 位大写 Base32 事务 ID，字母 B 在允许字符集内。
const storeTestTx = "BBBBBBBBBBBBBBBBBBBBBBBBBB"

// errInjected 是稳定故障注入使用的哨兵错误。
var errInjected = errors.New("injected fault")

// storeManifest 返回指定版本的合法清单 JSON。
func storeManifest(version string) string {
	return strings.Replace(validManifest(), `"version": "1.0.0"`, `"version": "`+version+`"`, 1)
}

// storeManifestWithSchema 返回带数据版本声明的测试清单。
func storeManifestWithSchema(version string, schema uint32, migrationEntry string) string {
	data := storeManifest(version)
	fields := fmt.Sprintf(`"dataSchemaVersion": %d`, schema)
	if migrationEntry != "" {
		fields += fmt.Sprintf(`, "dataMigrationEntry": %q, "entries": [{"code": %q, "title": "数据迁移", "mode": "none"}]`, migrationEntry, migrationEntry)
		data = strings.Replace(data, `"capabilities": ["clipboard.read"]`, `"capabilities": ["plugin.storage"]`, 1)
	}
	return strings.Replace(data, `"capabilities":`, fields+`, "capabilities":`, 1)
}

// storeEntries 返回指定版本的小型合法包内容。
func storeEntries(version string) []zipEntry {
	return []zipEntry{
		{name: "manifest.json", data: []byte(storeManifest(version))},
		{name: "bundle.js", data: []byte("console.log('" + version + "');")},
		{name: "assets/icon.png", data: []byte("PNG-" + version)},
	}
}

func storePackageEntries(t *testing.T, manifestJSON, version string) []zipEntry {
	t.Helper()

	return []zipEntry{
		{name: "manifest.json", data: []byte(manifestJSON)},
		{name: "bundle.js", data: []byte("console.log('" + version + "');")},
		{name: "assets/icon.png", data: []byte("PNG-" + version)},
	}
}

// storePackage 生成指定版本的测试插件包。
func storePackage(t *testing.T, dir, name, version string) string {
	t.Helper()

	return writePackage(t, dir, name, storeEntries(version)...)
}

// openStore 打开测试 Store，失败即终止测试。
func openStore(t *testing.T, root string) *Store {
	t.Helper()

	store, err := OpenStore(context.Background(), root)
	if err != nil {
		t.Fatalf("OpenStore(%q) error = %v", root, err)
	}

	return store
}

// mustPrepare 在 Store 中准备测试包。
func mustPrepare(t *testing.T, store *Store, filename string) *Prepared {
	t.Helper()

	prepared, err := store.Prepare(context.Background(), filename, testPolicy())
	if err != nil {
		t.Fatalf("Prepare(%q) error = %v", filename, err)
	}

	return prepared
}

// mustCommit 提交测试包并要求完全成功。
func mustCommit(t *testing.T, store *Store, prepared *Prepared, expected string) CommitResult {
	t.Helper()

	result, err := store.Commit(context.Background(), prepared, expected)
	if err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	if !result.Committed {
		t.Fatal("Commit().Committed = false, want true")
	}

	return result
}

// storeRecord 构造一条与测试清单一致的本地安装记录。
func storeRecord(t *testing.T, version, tx string, enabled bool) catalog.Record {
	t.Helper()

	parsed, err := manifest.Parse([]byte(storeManifest(version)))
	if err != nil {
		t.Fatalf("parse test manifest error = %v", err)
	}
	directory, err := catalog.VersionDirectory(parsed.ID, parsed.Version, tx)
	if err != nil {
		t.Fatalf("VersionDirectory() error = %v", err)
	}

	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion,
		TransactionID: tx,
		Directory:     directory,
		Enabled:       enabled,
		Source:        catalog.Source{Kind: catalog.SourceLocal, Name: "demo.nspp"},
		Manifest:      parsed,
	}
}

// writeVersionTree 在安装根内写入与记录匹配的版本目录。
func writeVersionTree(t *testing.T, root string, record catalog.Record) {
	t.Helper()

	full := filepath.Join(root, filepath.FromSlash(record.Directory))
	for name, data := range map[string]string{
		"manifest.json":   storeManifest(record.Manifest.Version),
		"bundle.js":       "console.log('" + record.Manifest.Version + "');",
		"assets/icon.png": "PNG-" + record.Manifest.Version,
	} {
		path := filepath.Join(full, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create version tree error = %v", err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write version file %q error = %v", name, err)
		}
	}
}

// writeCurrentFile 把记录编码写入插件 current.json。
func writeCurrentFile(t *testing.T, root string, record catalog.Record) {
	t.Helper()

	data, err := catalog.Encode(record)
	if err != nil {
		t.Fatalf("catalog.Encode() error = %v", err)
	}
	path := filepath.Join(root, filepath.FromSlash(record.Manifest.ID), currentFilename)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create current directory error = %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write current.json error = %v", err)
	}
}

// writeJournalFile 编码并写入事务日志，返回完整路径。
func writeJournalFile(t *testing.T, root string, journal transactionJournal) string {
	t.Helper()

	data, err := encodeJournal(journal)
	if err != nil {
		t.Fatalf("encodeJournal() error = %v", err)
	}
	path := filepath.Join(root, filepath.FromSlash(journal.Record.Manifest.ID),
		transactionsDirname, journal.TransactionID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create journal directory error = %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write journal error = %v", err)
	}

	return path
}

// writeStagingTree 写入与指定版本匹配的暂存目录，返回逻辑路径。
func writeStagingTree(t *testing.T, root, suffix, version string) string {
	t.Helper()

	logical := stagingDirname + "/" + stagingPattern + suffix
	full := filepath.Join(root, filepath.FromSlash(logical))
	for name, data := range map[string]string{
		"manifest.json":   storeManifest(version),
		"bundle.js":       "console.log('" + version + "');",
		"assets/icon.png": "PNG-" + version,
	} {
		path := filepath.Join(full, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create staging tree error = %v", err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write staging file %q error = %v", name, err)
		}
	}

	return logical
}

// readCurrentRecord 读取并严格解析磁盘上的 current.json。
func readCurrentRecord(t *testing.T, root, id string) catalog.Record {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(id), currentFilename))
	if err != nil {
		t.Fatalf("read current.json error = %v", err)
	}
	record, err := catalog.Parse(data)
	if err != nil {
		t.Fatalf("catalog.Parse(current) error = %v", err)
	}

	return record
}

// assertPathMissing 确认路径不存在。
func assertPathMissing(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("path %q exists or stat failed unexpectedly: %v", path, err)
	}
}

// assertDirEmpty 确认目录存在且没有条目。
func assertDirEmpty(t *testing.T, path string) {
	t.Helper()

	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", path, err)
	}
	if len(entries) != 0 {
		t.Fatalf("directory %q has %d entries, want 0", path, len(entries))
	}
}

// versionDir 返回记录对应的版本目录绝对路径。
func versionDir(root string, record catalog.Record) string {
	return filepath.Join(root, filepath.FromSlash(record.Directory))
}

func TestStoreFirstInstall(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()
	pkg := storePackage(t, sourceDir, "demo.nspp", "1.0.0")

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()
	prepared := mustPrepare(t, store, pkg)
	if !strings.HasPrefix(prepared.staging, stagingDirname+"/"+stagingPattern) {
		t.Fatalf("staging logical path = %q, want under %q", prepared.staging, stagingDirname)
	}

	result := mustCommit(t, store, prepared, "")
	if !result.Committed {
		t.Fatal("Committed = false")
	}
	if !result.Record.Enabled {
		t.Fatal("first install Enabled = false, want true")
	}
	if result.Record.Source != (catalog.Source{Kind: catalog.SourceLocal, Name: "demo.nspp"}) {
		t.Fatalf("Source = %+v", result.Record.Source)
	}
	if result.Record.Manifest.Version != "1.0.0" || result.Record.Manifest.ID != storeTestID {
		t.Fatalf("unexpected record manifest: %+v", result.Record.Manifest)
	}

	// 磁盘上的 current 与返回记录一致。
	if got := readCurrentRecord(t, root, storeTestID); !reflect.DeepEqual(got, result.Record) {
		t.Fatalf("current record mismatch:\n got %+v\nwant %+v", got, result.Record)
	}

	// 版本内容完整，日志与暂存已清理。
	dir := versionDir(root, result.Record)
	if data, err := os.ReadFile(filepath.Join(dir, "bundle.js")); err != nil || string(data) != "console.log('1.0.0');" {
		t.Fatalf("version bundle.js = %q, %v", data, err)
	}
	assertPathMissing(t, filepath.Join(root, storeTestID, transactionsDirname,
		result.Record.TransactionID+".json"))
	assertDirEmpty(t, filepath.Join(root, stagingDirname))

	// 内存快照读取与深复制。
	got, ok := store.Lookup(storeTestID)
	if !ok || got.TransactionID != result.Record.TransactionID {
		t.Fatalf("Lookup() = %+v, %v", got, ok)
	}
	snapshot := store.Snapshot()
	if len(snapshot) != 1 || snapshot[0].TransactionID != result.Record.TransactionID {
		t.Fatalf("Snapshot() = %+v", snapshot)
	}

	// 重复提交返回原结果，Close 不删除已发布版本。
	again, err := store.Commit(ctx, prepared, "")
	if err != nil || !again.Committed || again.Record.TransactionID != result.Record.TransactionID {
		t.Fatalf("repeated Commit() = %+v, %v", again, err)
	}
	// 返回记录是深复制，修改它不影响 Prepared 保存的原结果。
	again.Record.Manifest.Capabilities[0] = "mutated"
	third, err := store.Commit(ctx, prepared, "")
	if err != nil || third.Record.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("repeated Commit() shares record slices: %+v, %v", third.Record.Manifest.Capabilities, err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() after commit error = %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("version directory removed by Close: %v", err)
	}

	// 关闭并重新打开后记录仍在。
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}
	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Close() error = %v", err)
		}
	}()
	got, ok = reopened.Lookup(storeTestID)
	if !ok || got.TransactionID != result.Record.TransactionID {
		t.Fatalf("Lookup() after reopen = %+v, %v", got, ok)
	}
}

func TestStoreMarketSourceSurvivesCommitAndReopen(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceDir := t.TempDir()
	packagePath := storePackage(t, sourceDir, "download.nspp", "1.0.0")
	store := openStore(t, root)

	policy := testPolicy()
	policy.Source = catalog.Source{Kind: catalog.SourceOfficial, Name: "nspark-app/plugins"}
	prepared, err := store.Prepare(t.Context(), packagePath, policy)
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	result := mustCommit(t, store, prepared, "")
	if result.Record.Source != policy.Source {
		t.Fatalf("committed source = %+v, want %+v", result.Record.Source, policy.Source)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	reopened := openStore(t, root)
	t.Cleanup(func() { _ = reopened.Close() })
	got, ok := reopened.Lookup(storeTestID)
	if !ok {
		t.Fatal("reopened store lost the installed plugin")
	}
	if got.Source != policy.Source {
		t.Fatalf("reopened source = %+v, want %+v", got.Source, policy.Source)
	}
}

// TestStoreReopenAcceptsExplicitEmptyManifestArrays 确认落盘清单中的空数组
// 不会在重开时被误判为记录篡改。
func TestStoreReopenAcceptsExplicitEmptyManifestArrays(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	manifestData := strings.Replace(storeManifest("1.0.0"),
		`"capabilities": ["clipboard.read"]`, `"capabilities": [], "keywords": []`, 1)
	filename := writePackage(t, sourceDir, "empty-arrays.nspp",
		zipEntry{name: "manifest.json", data: []byte(manifestData)},
		zipEntry{name: "bundle.js", data: []byte("console.log('empty');")},
		zipEntry{name: "assets/icon.png", data: []byte("PNG")},
	)
	result := mustCommit(t, store, mustPrepare(t, store, filename), "")
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}

	reopened := openStore(t, root)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("reopened Close() error = %v", err)
		}
	}()
	got, ok := reopened.Lookup(storeTestID)
	if !ok || got.TransactionID != result.Record.TransactionID {
		t.Fatalf("Lookup() after reopen = %+v, %v", got, ok)
	}
}

func TestStoreUpdatePreservesDisabledStateAndOldVersion(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	if !first.Record.Enabled {
		t.Fatal("first install Enabled = false, want true")
	}

	// 在 Store 关闭时模拟用户已禁用，然后重新加载；更新必须保留禁用状态。
	disabled := first.Record.Clone()
	disabled.Enabled = false
	writeCurrentFile(t, root, disabled)
	if err := store.Close(); err != nil {
		t.Fatalf("Close() before reopen error = %v", err)
	}
	store = openStore(t, root)

	loaded, ok := store.Lookup(storeTestID)
	if !ok || loaded.Enabled {
		t.Fatalf("loaded record = %+v, %v; want Enabled=false", loaded, ok)
	}

	update := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "2.0.0")), first.Record.TransactionID)
	if update.Record.Enabled {
		t.Fatal("update Enabled = true, want preserved false")
	}
	if update.Record.Manifest.Version != "2.0.0" {
		t.Fatalf("update version = %q", update.Record.Manifest.Version)
	}
	if update.Record.TransactionID == first.Record.TransactionID {
		t.Fatal("update reused first transaction id")
	}

	// 旧版本保留，内容未修改。
	oldDir := versionDir(root, first.Record)
	if data, err := os.ReadFile(filepath.Join(oldDir, "bundle.js")); err != nil || string(data) != "console.log('1.0.0');" {
		t.Fatalf("old version bundle.js = %q, %v", data, err)
	}
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != update.Record.TransactionID {
		t.Fatalf("current transaction = %q, want %q", got.TransactionID, update.Record.TransactionID)
	}
}

func TestStoreRejectsStaleExpectedAndSameVersion(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer func() {
		if err := prepared.Close(); err != nil {
			t.Errorf("prepared Close() error = %v", err)
		}
	}()

	// 更新不允许空 expected，也不接受不匹配的 ID。
	for _, expected := range []string{"", storeTestTx} {
		if _, err := store.Commit(ctx, prepared, expected); !errors.Is(err, ErrTransactionConflict) {
			t.Fatalf("Commit(expected %q) error = %v, want ErrTransactionConflict", expected, err)
		}
	}
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
		t.Fatalf("current changed after conflict: %q", got.TransactionID)
	}

	second := mustCommit(t, store, prepared, first.Record.TransactionID)

	// 同版本重复安装（当前版本和保留的旧版本）都拒绝。
	for _, version := range []string{"2.0.0", "1.0.0"} {
		duplicate := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", version))
		if _, err := store.Commit(ctx, duplicate, second.Record.TransactionID); !errors.Is(err, ErrVersionExists) {
			t.Fatalf("Commit(same version %s) error = %v, want ErrVersionExists", version, err)
		}
		if err := duplicate.Close(); err != nil {
			t.Fatalf("duplicate Close() error = %v", err)
		}
	}
}

func TestStoreRejectsUnplannedDataMigrationBeforePublishing(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()
	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	initial := writePackage(t, sourceDir, "initial.nspp", storePackageEntries(t,
		storeManifestWithSchema("1.0.0", 1, ""), "1.0.0")...)
	firstPrepared, err := store.Prepare(ctx, initial, policy)
	if err != nil {
		t.Fatalf("Prepare(initial) error = %v", err)
	}
	first, err := store.Commit(ctx, firstPrepared, "")
	if err != nil {
		t.Fatalf("Commit(initial) error = %v", err)
	}

	withoutEntry := writePackage(t, sourceDir, "without-entry.nspp", storePackageEntries(t,
		storeManifestWithSchema("2.0.0", 2, ""), "2.0.0")...)
	prepared, err := store.Prepare(ctx, withoutEntry, policy)
	if err != nil {
		t.Fatalf("Prepare(without entry) error = %v", err)
	}
	if _, err := store.Commit(ctx, prepared, first.Record.TransactionID); !errors.Is(err, manifest.ErrMigrationRequired) {
		t.Fatalf("Commit(without migration entry) error = %v, want ErrMigrationRequired", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("prepared.Close() error = %v", err)
	}

	withEntry := writePackage(t, sourceDir, "with-entry.nspp", storePackageEntries(t,
		storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...)
	prepared, err = store.Prepare(ctx, withEntry, policy)
	if err != nil {
		t.Fatalf("Prepare(with entry) error = %v", err)
	}
	if _, err := store.Commit(ctx, prepared, first.Record.TransactionID); !errors.Is(err, ErrDataMigrationUnavailable) {
		t.Fatalf("Commit(with migration entry) error = %v, want ErrDataMigrationUnavailable", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("prepared.Close() error = %v", err)
	}

	current, ok := store.Lookup(storeTestID)
	if !ok || current.TransactionID != first.Record.TransactionID || current.Manifest.DataSchemaVersion != 1 {
		t.Fatalf("migration rejection changed current record: %+v, %v", current, ok)
	}
}

func TestStoreCommitWithDataMigrationPublishesCodeAndData(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, previous := openMigrationTestStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}

	prepared := prepareMigrationCandidate(t, store, "candidate.nspp")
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
	result, err := store.CommitWithDataMigration(t.Context(), prepared, previous.TransactionID, migration)
	if err != nil || !result.Committed || result.Record.Manifest.DataSchemaVersion != 2 {
		t.Fatalf("CommitWithDataMigration() = %+v, %v", result, err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || got != "new" {
		t.Fatalf("committed data = (%q, %v, %v)", got, found, err)
	}
}

func TestStoreRejectsForeignDataMigrationGeneration(t *testing.T) {
	t.Parallel()

	store, previous := openMigrationTestStore(t, t.TempDir())
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	otherStore := openStore(t, t.TempDir())
	defer func() {
		if err := otherStore.Close(); err != nil {
			t.Errorf("otherStore.Close() error = %v", err)
		}
	}()
	prepared := prepareMigrationCandidate(t, store, "foreign-candidate.nspp")
	migration, err := otherStore.storage.PrepareMigration(t.Context(), storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitWithDataMigration(t.Context(), prepared, previous.TransactionID, migration); !errors.Is(err, ErrDataMigrationUnavailable) {
		t.Fatalf("CommitWithDataMigration(foreign) error = %v, want ErrDataMigrationUnavailable", err)
	}
	if err := migration.Close(); err != nil {
		t.Fatalf("foreign migration Close() error = %v", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Prepared.Close() error = %v", err)
	}
}

func TestStoreCommitWithDataMigrationRollsBackWhenCurrentIsNotPublished(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, previous := openMigrationTestStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}

	prepared := prepareMigrationCandidate(t, store, "failed-candidate.nspp")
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
	store.ops.replace = func(*os.Root, string, string) error { return errInjected }
	result, err := store.CommitWithDataMigration(t.Context(), prepared, previous.TransactionID, migration)
	if result.Committed || !errors.Is(err, errInjected) {
		t.Fatalf("CommitWithDataMigration() = %+v, %v; want unpublished injected failure", result, err)
	}
	if current, ok := store.Lookup(storeTestID); !ok || current.TransactionID != previous.TransactionID {
		t.Fatalf("current after rollback = %+v, %v", current, ok)
	}
	if got, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || got != "old" {
		t.Fatalf("data after rollback = (%q, %v, %v)", got, found, err)
	}
}

func TestStoreRecoversMigrationAfterUncertainCurrentPublication(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, previous := openMigrationTestStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}
	prepared := prepareMigrationCandidate(t, store, "uncertain-candidate.nspp")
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
	store.ops.replace = func(root *os.Root, _, currentLogical string) error {
		path := filepath.Join(root.Name(), filepath.FromSlash(currentLogical))
		if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
			return err
		}
		return errInjected
	}
	if _, err := store.CommitWithDataMigration(t.Context(), prepared, previous.TransactionID, migration); !errors.Is(err, ErrUncertainCommit) {
		t.Fatalf("CommitWithDataMigration() error = %v, want ErrUncertainCommit", err)
	}

	writeCurrentFile(t, root, previous)
	store.ops.replace = defaultStoreOperations().replace
	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || got != "old" {
		t.Fatalf("recovered data = (%q, %v, %v), want old generation", got, found, err)
	}
	if current, ok := store.Lookup(storeTestID); !ok || current.TransactionID != previous.TransactionID {
		t.Fatalf("current after recovery = %+v, %v", current, ok)
	}
}

func TestStoreRecoversPublishedDataMigrationWithJournalLeftBehind(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, previous := openMigrationTestStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}
	prepared := prepareMigrationCandidate(t, store, "published-candidate.nspp")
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
	remove := store.ops.remove
	store.ops.remove = func(root *os.Root, logical string) error {
		if strings.HasSuffix(logical, ".json") {
			return errInjected
		}
		return remove(root, logical)
	}
	result, err := store.CommitWithDataMigration(t.Context(), prepared, previous.TransactionID, migration)
	if !result.Committed || !errors.Is(err, errInjected) {
		t.Fatalf("CommitWithDataMigration() = %+v, %v; want published result with retained journal", result, err)
	}
	store.ops.remove = remove
	if err := store.Recover(t.Context()); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if current, ok := store.Lookup(storeTestID); !ok || current.TransactionID != result.Record.TransactionID {
		t.Fatalf("current after recovery = %+v, %v", current, ok)
	}
	if got, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || got != "new" {
		t.Fatalf("published data after recovery = (%q, %v, %v)", got, found, err)
	}
}

func openMigrationTestStore(t *testing.T, root string) (*Store, catalog.Record) {
	t.Helper()

	store := openStore(t, root)
	sourceDir := t.TempDir()
	filename := writePackage(t, sourceDir, "initial.nspp", storePackageEntries(t,
		storeManifestWithSchema("1.0.0", 1, ""), "1.0.0")...)
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	prepared, err := store.Prepare(t.Context(), filename, policy)
	if err != nil {
		t.Fatalf("Prepare(initial) error = %v", err)
	}
	result, err := store.Commit(t.Context(), prepared, "")
	if err != nil {
		t.Fatalf("Commit(initial) error = %v", err)
	}

	return store, result.Record
}

func prepareMigrationCandidate(t *testing.T, store *Store, filename string) *Prepared {
	t.Helper()

	sourceDir := t.TempDir()
	packagePath := writePackage(t, sourceDir, filename, storePackageEntries(t,
		storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...)
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	prepared, err := store.Prepare(t.Context(), packagePath, policy)
	if err != nil {
		t.Fatalf("Prepare(candidate) error = %v", err)
	}

	return prepared
}

func TestStorePreparedOwnershipAndClose(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rootA := t.TempDir()
	rootB := t.TempDir()
	sourceDir := t.TempDir()
	pkg := storePackage(t, sourceDir, "demo.nspp", "1.0.0")

	storeA := openStore(t, rootA)
	defer func() {
		if err := storeA.Close(); err != nil {
			t.Errorf("storeA Close() error = %v", err)
		}
	}()
	storeB := openStore(t, rootB)
	defer func() {
		if err := storeB.Close(); err != nil {
			t.Errorf("storeB Close() error = %v", err)
		}
	}()

	// 另一 Store 的 Prepared 被拒绝。
	foreign := mustPrepare(t, storeA, pkg)
	if _, err := storeB.Commit(ctx, foreign, ""); !errors.Is(err, ErrForeignPrepared) {
		t.Fatalf("Commit(foreign prepared) error = %v, want ErrForeignPrepared", err)
	}

	// 包级 Prepare 的 Prepared 没有 Store 所有权，同样被拒绝。
	direct, err := Prepare(ctx, pkg, filepath.Join(rootA, stagingDirname), testPolicy())
	if err != nil {
		t.Fatalf("package Prepare() error = %v", err)
	}
	if _, err := storeA.Commit(ctx, direct, ""); !errors.Is(err, ErrForeignPrepared) {
		t.Fatalf("Commit(package prepared) error = %v, want ErrForeignPrepared", err)
	}
	if err := direct.Close(); err != nil {
		t.Fatalf("direct Close() error = %v", err)
	}

	// 关闭后提交明确拒绝。
	if err := foreign.Close(); err != nil {
		t.Fatalf("foreign Close() error = %v", err)
	}
	if _, err := storeA.Commit(ctx, foreign, ""); !errors.Is(err, ErrPreparedClosed) {
		t.Fatalf("Commit(closed prepared) error = %v, want ErrPreparedClosed", err)
	}

	// 提交成功后 Close 幂等且不删除版本。
	prepared := mustPrepare(t, storeA, pkg)
	result := mustCommit(t, storeA, prepared, "")
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() after commit error = %v", err)
	}
	if _, err := os.Stat(versionDir(rootA, result.Record)); err != nil {
		t.Fatalf("version directory removed: %v", err)
	}
	if prepared.Directory() != "" {
		t.Fatalf("Directory() after commit = %q, want empty", prepared.Directory())
	}
}

func TestStoreClosedOperations(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()
	pkg := storePackage(t, sourceDir, "demo.nspp", "1.0.0")

	store := openStore(t, root)
	prepared := mustPrepare(t, store, pkg)
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}

	if _, err := store.Prepare(ctx, pkg, testPolicy()); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Prepare() error = %v, want ErrStoreClosed", err)
	}
	if _, err := store.Commit(ctx, prepared, ""); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Commit() error = %v, want ErrStoreClosed", err)
	}
	if err := store.Recover(ctx); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Recover() error = %v, want ErrStoreClosed", err)
	}

	// Store 关闭后 Prepared 仍能用绝对路径回收自己的暂存。
	if err := prepared.Close(); err != nil {
		t.Fatalf("prepared Close() after store close error = %v", err)
	}
}

func TestStoreInvalidRoot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file error = %v", err)
	}

	for _, root := range []string{
		"relative-root",
		filepath.Join(base, "missing"),
		file,
	} {
		if _, err := OpenStore(ctx, root); !errors.Is(err, ErrInvalidRoot) {
			t.Fatalf("OpenStore(%q) error = %v, want ErrInvalidRoot", root, err)
		}
	}
}

func TestStoreLockConflictAndRelease(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	first := openStore(t, root)
	if _, err := OpenStore(context.Background(), root); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("second OpenStore() error = %v, want ErrStoreLocked", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}
	second, err := OpenStore(context.Background(), root)
	if err != nil {
		t.Fatalf("OpenStore() after release error = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestStoreCommitRevalidatesManifest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	if err := os.WriteFile(filepath.Join(prepared.Directory(), "manifest.json"),
		[]byte(storeManifest("1.0.1")), 0o644); err != nil {
		t.Fatalf("rewrite staged manifest error = %v", err)
	}
	if _, err := store.Commit(ctx, prepared, ""); !errors.Is(err, ErrManifestMismatch) {
		t.Fatalf("Commit(changed manifest) error = %v, want ErrManifestMismatch", err)
	}
	assertPathMissing(t, filepath.Join(root, storeTestID, currentFilename))
	if err := prepared.Close(); err != nil {
		t.Fatalf("prepared Close() error = %v", err)
	}

	missing := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	if err := os.Remove(filepath.Join(missing.Directory(), "bundle.js")); err != nil {
		t.Fatalf("remove staged entry error = %v", err)
	}
	if _, err := store.Commit(ctx, missing, ""); !errors.Is(err, ErrMissingEntry) {
		t.Fatalf("Commit(missing entry) error = %v, want ErrMissingEntry", err)
	}
	if err := missing.Close(); err != nil {
		t.Fatalf("missing Close() error = %v", err)
	}
}

func TestStoreCommitRevalidatesDeclaredProcessResources(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	manifestData := strings.Replace(validManifest(), `"capabilities": ["clipboard.read"]`,
		`"capabilities": ["clipboard.read"], "processes": [{"id":"helper","path":"tools/helper.exe"}]`, 1)
	filename := writePackage(t, t.TempDir(), "process.nspp",
		zipEntry{name: "manifest.json", data: []byte(manifestData)},
		zipEntry{name: "bundle.js", data: []byte("throw new Error('never run')")},
		zipEntry{name: "assets/icon.png", data: []byte("PNG")},
		zipEntry{name: "tools/helper.exe", data: []byte("not executed")},
	)
	prepared := mustPrepare(t, store, filename)
	helperPath := filepath.Join(prepared.Directory(), "tools", "helper.exe")
	if err := os.Remove(helperPath); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(context.Background(), prepared, ""); !errors.Is(err, ErrInvalidProcess) {
		t.Fatalf("Commit(missing helper) error = %v, want ErrInvalidProcess", err)
	}
	if err := prepared.Close(); err != nil {
		t.Errorf("Prepared.Close() error = %v", err)
	}
	assertPathMissing(t, filepath.Join(store.rootPath, storeTestID, currentFilename))
}

func TestStoreSnapshotIsolation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()
	mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	snapshot := store.Snapshot()
	if len(snapshot) != 1 || len(snapshot[0].Manifest.Capabilities) == 0 {
		t.Fatalf("Snapshot() = %+v", snapshot)
	}
	snapshot[0].Manifest.Capabilities[0] = "mutated"

	got, ok := store.Lookup(storeTestID)
	if !ok || got.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("Lookup() shared slice: %+v", got.Manifest.Capabilities)
	}
	got.Manifest.Capabilities[0] = "mutated-again"
	again, _ := store.Lookup(storeTestID)
	if again.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("Lookup() shared slice after mutation: %v", again.Manifest.Capabilities)
	}
}

// transferCancelContext 在新版本目录出现后报告取消，用于稳定模拟目录转移后的取消。
type transferCancelContext struct {
	context.Context
	versionsDir string
	known       map[string]struct{}
}

// Err 在观察到新版本目录时返回 context.Canceled。
func (c *transferCancelContext) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.versionsDir)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if _, ok := c.known[entry.Name()]; !ok && entry.IsDir() {
			return context.Canceled
		}
	}

	return nil
}

func TestStoreCommitCanceledAfterTransfer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	before := readCurrentRecord(t, root, storeTestID)

	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	versionsDir := filepath.Join(root, storeTestID, versionsDirname)
	known := make(map[string]struct{})
	if entries, err := os.ReadDir(versionsDir); err == nil {
		for _, entry := range entries {
			known[entry.Name()] = struct{}{}
		}
	}
	cancelCtx := &transferCancelContext{Context: ctx, versionsDir: versionsDir, known: known}

	_, err := store.Commit(cancelCtx, prepared, first.Record.TransactionID)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Commit() error = %v, want context.Canceled", err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitNotCommitted || commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}

	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != before.TransactionID {
		t.Fatalf("current changed after canceled transfer: %q", got.TransactionID)
	}
	if prepared.state != preparedFailed || prepared.Directory() != "" {
		t.Fatalf("prepared state = %v, dir = %q", prepared.state, prepared.Directory())
	}
	assertDirEmpty(t, filepath.Join(root, storeTestID, transactionsDirname))
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
	if entries, err := os.ReadDir(versionsDir); err != nil || len(entries) != 1 {
		t.Fatalf("versions after rollback = %v, %v", entries, err)
	}
}

func TestStoreCommitFaultsBeforeTransfer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		inject func(t *testing.T, store *Store)
	}{
		{
			name: "sync staging",
			inject: func(t *testing.T, store *Store) {
				store.ops.syncTree = func(context.Context, *os.Root, string) error {
					return errInjected
				}
			},
		},
		{
			name: "write journal",
			inject: func(t *testing.T, store *Store) {
				write := store.ops.writeFile
				store.ops.writeFile = func(root *os.Root, logical string, data []byte) error {
					if strings.Contains(logical, "/"+transactionsDirname+"/") {
						return errInjected
					}

					return write(root, logical, data)
				}
			},
		},
		{
			name: "rename version",
			inject: func(t *testing.T, store *Store) {
				store.ops.rename = func(*os.Root, string, string) error {
					return errInjected
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			root := t.TempDir()
			sourceDir := t.TempDir()

			store := openStore(t, root)
			defer func() {
				if err := store.Close(); err != nil {
					t.Errorf("Close() error = %v", err)
				}
			}()

			first := mustCommit(t, store, mustPrepare(t, store,
				storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
			prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
			tt.inject(t, store)

			_, err := store.Commit(ctx, prepared, first.Record.TransactionID)
			if !errors.Is(err, errInjected) {
				t.Fatalf("Commit() error = %v, want injected fault", err)
			}
			var commitErr *CommitError
			if !errors.As(err, &commitErr) || commitErr.State != CommitNotCommitted || commitErr.Committed {
				t.Fatalf("CommitError = %+v", commitErr)
			}

			if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
				t.Fatalf("current changed: %q", got.TransactionID)
			}
			if _, err := os.Stat(versionDir(root, first.Record)); err != nil {
				t.Fatalf("old version removed: %v", err)
			}
			if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 1 {
				t.Fatalf("versions after fault = %v, %v", entries, err)
			}
			assertDirEmpty(t, filepath.Join(root, storeTestID, transactionsDirname))
			if prepared.state != preparedNew {
				t.Fatalf("prepared state = %v, want preparedNew", prepared.state)
			}
			if err := prepared.Close(); err != nil {
				t.Fatalf("prepared Close() error = %v", err)
			}
			assertDirEmpty(t, filepath.Join(root, stagingDirname))
		})
	}
}

func TestStoreCommitCanceledBeforeStart(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Commit(ctx, prepared, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("Commit(canceled) error = %v, want context.Canceled", err)
	}
	if prepared.state != preparedNew {
		t.Fatalf("prepared state = %v, want preparedNew", prepared.state)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestStoreCommitReplaceFailureBeforePublish(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	store.ops.replace = func(*os.Root, string, string) error { return errInjected }

	_, err := store.Commit(ctx, prepared, first.Record.TransactionID)
	if !errors.Is(err, errInjected) {
		t.Fatalf("Commit() error = %v, want injected fault", err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitNotCommitted || commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}

	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
		t.Fatalf("current changed: %q", got.TransactionID)
	}
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 1 {
		t.Fatalf("versions after rollback = %v, %v", entries, err)
	}
	assertDirEmpty(t, filepath.Join(root, storeTestID, transactionsDirname))
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
	if prepared.state != preparedFailed {
		t.Fatalf("prepared state = %v, want preparedFailed", prepared.state)
	}
}

func TestStoreCommitReplaceErrorAfterPublish(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))

	replace := store.ops.replace
	store.ops.replace = func(root *os.Root, temp, current string) error {
		if err := replace(root, temp, current); err != nil {
			return err
		}

		return errInjected
	}

	result, err := store.Commit(ctx, prepared, first.Record.TransactionID)
	if err == nil {
		t.Fatal("Commit() error = nil, want published-with-error")
	}
	if !result.Committed {
		t.Fatal("Commit().Committed = false, want true")
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitPublished || !commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}
	if !errors.Is(err, errInjected) {
		t.Fatalf("CommitError does not wrap injected fault: %v", err)
	}

	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != result.Record.TransactionID {
		t.Fatalf("current transaction = %q, want %q", got.TransactionID, result.Record.TransactionID)
	}
	if _, err := os.Stat(versionDir(root, result.Record)); err != nil {
		t.Fatalf("published version missing: %v", err)
	}
	assertDirEmpty(t, filepath.Join(root, storeTestID, transactionsDirname))

	// 重复提交返回原结果与原错误，不产生第二版本。
	again, againErr := store.Commit(ctx, prepared, first.Record.TransactionID)
	if again.Record.TransactionID != result.Record.TransactionID || !again.Committed {
		t.Fatalf("repeated Commit() = %+v", again)
	}
	if !errors.Is(againErr, errInjected) {
		t.Fatalf("repeated Commit() error = %v, want original error", againErr)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() after commit error = %v", err)
	}
	if _, err := os.Stat(versionDir(root, result.Record)); err != nil {
		t.Fatalf("version removed by Close: %v", err)
	}
}

func TestStoreCommitCleanupFailureAfterPublish(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))

	remove := store.ops.remove
	store.ops.remove = func(root *os.Root, logical string) error {
		if strings.Contains(logical, "/"+transactionsDirname+"/") {
			return errInjected
		}

		return remove(root, logical)
	}

	result, err := store.Commit(ctx, prepared, first.Record.TransactionID)
	if err == nil || !result.Committed {
		t.Fatalf("Commit() = %+v, %v; want published-with-error", result, err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitPublished || !commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}

	journal := filepath.Join(root, storeTestID, transactionsDirname, result.Record.TransactionID+".json")
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("journal should remain for recovery: %v", err)
	}
	if _, err := os.Stat(versionDir(root, result.Record)); err != nil {
		t.Fatalf("published version removed: %v", err)
	}

	// 待恢复状态禁止后续写入。
	if _, err := store.Prepare(ctx, storePackage(t, sourceDir, "demo.nspp", "3.0.0"), testPolicy()); !errors.Is(err, ErrNeedsRecovery) {
		t.Fatalf("Prepare() error = %v, want ErrNeedsRecovery", err)
	}

	// 恢复清理日志但保留 current 引用的版本。
	store.ops.remove = remove
	if err := store.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	assertPathMissing(t, journal)
	if _, err := os.Stat(versionDir(root, result.Record)); err != nil {
		t.Fatalf("version removed by recovery: %v", err)
	}
	got, ok := store.Lookup(storeTestID)
	if !ok || got.TransactionID != result.Record.TransactionID {
		t.Fatalf("Lookup() after recovery = %+v, %v", got, ok)
	}

	// 恢复后写入重新可用。
	next := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "3.0.0"))
	if err := next.Close(); err != nil {
		t.Fatalf("next Close() error = %v", err)
	}
}

func TestStoreCommitUncertainReplace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))

	store.ops.replace = func(root *os.Root, _, current string) error {
		// 写入损坏 current，使提交结果无法判断。
		currentLocal, err := localizeLogical(current)
		if err != nil {
			t.Fatalf("localize current error = %v", err)
		}
		if err := os.WriteFile(filepath.Join(root.Name(), currentLocal), []byte("{broken"), 0o644); err != nil {
			t.Fatalf("corrupt current error = %v", err)
		}

		return errInjected
	}

	_, err := store.Commit(ctx, prepared, first.Record.TransactionID)
	if !errors.Is(err, ErrUncertainCommit) {
		t.Fatalf("Commit() error = %v, want ErrUncertainCommit", err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitUncertain || commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}

	// 版本与日志保留，损坏 current 不被删除。
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 2 {
		t.Fatalf("versions after uncertain commit = %v, %v", entries, err)
	}
	journalDir := filepath.Join(root, storeTestID, transactionsDirname)
	if entries, err := os.ReadDir(journalDir); err != nil || len(entries) != 1 {
		t.Fatalf("journals after uncertain commit = %v, %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(root, storeTestID, currentFilename)); err != nil {
		t.Fatalf("corrupt current removed: %v", err)
	}

	// 未恢复前禁止写入；损坏证据让 Recover 明确失败。
	if _, err := store.Prepare(ctx, storePackage(t, sourceDir, "demo.nspp", "3.0.0"), testPolicy()); !errors.Is(err, ErrNeedsRecovery) {
		t.Fatalf("Prepare() error = %v, want ErrNeedsRecovery", err)
	}
	if err := store.Recover(ctx); err == nil {
		t.Fatal("Recover() with corrupt current error = nil, want failure")
	}
	if _, err := store.Prepare(ctx, storePackage(t, sourceDir, "demo.nspp", "3.0.0"), testPolicy()); !errors.Is(err, ErrNeedsRecovery) {
		t.Fatalf("Prepare() after failed recovery error = %v, want ErrNeedsRecovery", err)
	}

	// 修复 current 为旧引用后，恢复回滚本事务新版本。
	writeCurrentFile(t, root, first.Record)
	if err := store.Recover(ctx); err != nil {
		t.Fatalf("Recover() after repair error = %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 1 {
		t.Fatalf("versions after recovery = %v, %v", entries, err)
	}
	assertDirEmpty(t, journalDir)
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
		t.Fatalf("current after recovery = %q", got.TransactionID)
	}
}
