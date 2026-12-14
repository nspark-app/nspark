package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

// requireStorePlatform 在非 Windows 平台明确跳过依赖 Store 的会话测试。
func requireStorePlatform(t *testing.T) {
	t.Helper()

	if !storeLockSupported() {
		t.Skip("install store is unsupported on this platform")
	}
}

// prepareSession 在测试 Store 中准备一次安装会话。
func prepareSession(t *testing.T, store *Store, filename string) *Session {
	t.Helper()

	session, err := PrepareSession(context.Background(), store, filename, testPolicy())
	if err != nil {
		t.Fatalf("PrepareSession(%q) error = %v", filename, err)
	}

	return session
}

// closeSession 关闭会话并要求清理成功。
func closeSession(t *testing.T, session *Session) {
	t.Helper()

	if err := session.Close(); err != nil {
		t.Errorf("Session.Close() error = %v", err)
	}
}

// TestPrepareSessionCleanupFailureRetainsOwner 验证准备后取消遇到清理失败时
// 返回可重试的会话，而不是丢失独占暂存的 owner。
func TestPrepareSessionCleanupFailureRetainsOwner(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})
	filename := storePackage(t, t.TempDir(), "cancel.nspp", "1.0.0")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var prepared *Prepared
	var originalParent string
	session, err := prepareSessionWithIcon(ctx, store, filename, testPolicy(),
		func(_ context.Context, p *Prepared) (string, error) {
			prepared = p
			originalParent = p.parent
			p.parent = filepath.Join(root, "not-staging")
			t.Cleanup(func() {
				p.parent = originalParent
				if err := p.Close(); err != nil {
					t.Errorf("Prepared.Close() after restoring owner: %v", err)
				}
			})
			cancel()

			return "", context.Canceled
		})
	if session == nil || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrCleanup) {
		t.Fatalf("prepare result = %v, %v; want owner plus cancellation/cleanup errors", session, err)
	}
	staging := prepared.Directory()
	if _, err := os.Stat(staging); err != nil {
		t.Fatalf("failed cleanup lost staging: %v", err)
	}
	if _, err := session.Confirm(context.Background()); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("failed preparation must not confirm: %v", err)
	}
	prepared.parent = originalParent
	closeSession(t, session)
	if _, err := os.Stat(staging); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("retry did not clean owned staging: %v", err)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("failed preparation installed a plugin")
	}
}

// TestPrepareSessionCanceledAfterPrepare 验证准备后取消仍会回收暂存。
func TestPrepareSessionCanceledAfterPrepare(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	filename := storePackage(t, t.TempDir(), "cancel.nspp", "1.0.0")
	session, err := prepareSessionWithIcon(ctx, store, filename, testPolicy(),
		func(context.Context, *Prepared) (string, error) {
			cancel()

			return "", nil
		})
	if session != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("prepare result = %v, %v; want nil plus cancellation", session, err)
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

// TestSessionPreCanceledConfirmDoesNotConsume 确认前已取消不能消耗会话。
func TestSessionPreCanceledConfirmDoesNotConsume(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	store := openStore(t, t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})
	session := prepareSession(t, store, storePackage(t, t.TempDir(), "demo.nspp", "1.0.0"))
	defer closeSession(t, session)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := session.Confirm(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Confirm error = %v", err)
	}
	result, err := session.Confirm(context.Background())
	if err != nil || !result.Committed {
		t.Fatalf("live Confirm after cancellation = %+v, %v", result, err)
	}
}

func TestSessionFirstInstall(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	defer closeSession(t, session)

	preview := session.Preview()
	if preview.Current != nil {
		t.Fatalf("first preview Current = %+v, want nil", preview.Current)
	}
	wantSource := catalog.Source{Kind: catalog.SourceLocal, Name: "demo.nspp"}
	if preview.Source != wantSource {
		t.Fatalf("Source = %+v, want %+v", preview.Source, wantSource)
	}
	if preview.SourceChanged {
		t.Fatal("first preview SourceChanged = true, want false")
	}
	if preview.IconDataURI != "" {
		t.Fatalf("fake icon produced data URI %q, want empty", preview.IconDataURI)
	}
	if preview.Manifest.ID != storeTestID || preview.Manifest.Version != "1.0.0" {
		t.Fatalf("unexpected preview manifest: %+v", preview.Manifest)
	}

	result, err := session.Confirm(ctx)
	if err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if !result.Committed {
		t.Fatal("Confirm().Committed = false")
	}
	if !result.Record.Enabled {
		t.Fatal("first install Enabled = false, want true")
	}
	if result.Record.Source != wantSource {
		t.Fatalf("committed Source = %+v", result.Record.Source)
	}
	if result.Record.Manifest.Version != "1.0.0" {
		t.Fatalf("committed version = %q", result.Record.Manifest.Version)
	}

	// 重复确认返回原结果，不产生第二版本。
	again, err := session.Confirm(ctx)
	if err != nil {
		t.Fatalf("repeated Confirm() error = %v", err)
	}
	if !again.Committed || again.Record.TransactionID != result.Record.TransactionID {
		t.Fatalf("repeated Confirm() = %+v", again)
	}
	entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname))
	if err != nil || len(entries) != 1 {
		t.Fatalf("versions after repeated confirm = %v, %v", entries, err)
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))

	// 关闭后预览仍可读取，但不能再确认。
	closeSession(t, session)
	if _, err := session.Confirm(ctx); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("Confirm() after Close error = %v, want ErrSessionClosed", err)
	}
	if got := session.Preview(); got.Manifest.ID != storeTestID {
		t.Fatalf("Preview() after Close = %+v", got)
	}
}

func TestSessionUpdatePreservesOldVersion(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	// 模拟既有启用状态后重新加载 Store。
	enabled := first.Record.Clone()
	enabled.Enabled = true
	writeCurrentFile(t, root, enabled)
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() before reopen error = %v", err)
	}
	store = openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer closeSession(t, session)

	preview := session.Preview()
	if preview.Current == nil {
		t.Fatal("update preview Current = nil")
	}
	if preview.Current.TransactionID != first.Record.TransactionID {
		t.Fatalf("preview Current transaction = %q, want %q",
			preview.Current.TransactionID, first.Record.TransactionID)
	}
	if !preview.Current.Enabled {
		t.Fatal("preview Current.Enabled = false, want preserved true")
	}
	if preview.SourceChanged {
		t.Fatal("same filename reported SourceChanged = true")
	}

	result, err := session.Confirm(ctx)
	if err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if !result.Committed || !result.Record.Enabled {
		t.Fatalf("update result = %+v", result)
	}
	if result.Record.Manifest.Version != "2.0.0" {
		t.Fatalf("update version = %q", result.Record.Manifest.Version)
	}

	// 旧版本目录与旧内容保留。
	oldBundle := filepath.Join(versionDir(root, first.Record), "bundle.js")
	if data, err := os.ReadFile(oldBundle); err != nil || string(data) != "console.log('1.0.0');" {
		t.Fatalf("old bundle = %q, %v", data, err)
	}
}

func TestSessionDataMigrationBindsCandidateAndCommit(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store, previous := openMigrationTestStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})
	plugin, err := store.PluginStorage(storeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "value", "old"); err != nil {
		t.Fatal(err)
	}

	packagePath := filepath.Join(t.TempDir(), "migration.nspp")
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	if err := os.WriteFile(packagePath, buildZip(t,
		storePackageEntries(t, storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := PrepareSession(t.Context(), store, packagePath, policy)
	if err != nil {
		t.Fatalf("PrepareSession() error = %v", err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("Session.Close() = %v", err)
		}
	})

	candidate, err := session.ReadCandidateBundle(t.Context(), BundlePolicy{
		ManifestBytes: policy.ManifestBytes,
		BundleBytes:   policy.Limits.FileBytes,
		Host:          policy.Host,
	})
	if err != nil || candidate.Manifest.DataSchemaVersion != 2 || candidate.Source == "" {
		t.Fatalf("ReadCandidateBundle() = %+v, %v", candidate, err)
	}
	migration, err := session.PrepareDataMigration(t.Context())
	if err != nil {
		t.Fatalf("PrepareDataMigration() error = %v", err)
	}
	migrated, err := migration.Plugin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.SetItem(t.Context(), "value", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Confirm(t.Context()); !errors.Is(err, ErrDataMigrationUnavailable) {
		t.Fatalf("plain Confirm() error = %v, want ErrDataMigrationUnavailable", err)
	}
	result, err := session.ConfirmWithDataMigration(t.Context(), migration)
	if err != nil || !result.Committed || result.Record.TransactionID == previous.TransactionID {
		t.Fatalf("ConfirmWithDataMigration() = %+v, %v", result, err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "value"); err != nil || !found || got != "new" {
		t.Fatalf("committed data = (%q, %v, %v)", got, found, err)
	}
}

func TestSessionDataMigrationCloseRollsBackTemporaryGeneration(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store, _ := openMigrationTestStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})
	packagePath := filepath.Join(t.TempDir(), "migration-close.nspp")
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	if err := os.WriteFile(packagePath, buildZip(t,
		storePackageEntries(t, storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := PrepareSession(t.Context(), store, packagePath, policy)
	if err != nil {
		t.Fatal(err)
	}
	migration, err := session.PrepareDataMigration(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := migration.Plugin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.SetItem(t.Context(), "value", "temporary"); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Session.Close() = %v", err)
	}
	if _, found, err := migrated.GetItem(t.Context(), "value"); !errors.Is(err, pluginstorage.ErrClosed) || found {
		t.Fatalf("closed migration plugin = (%v, %v), want closed", found, err)
	}
}

func TestSessionConcurrentMigrationPreparationAndClose(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	store, _ := openMigrationTestStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})
	packagePath := filepath.Join(t.TempDir(), "migration-race.nspp")
	policy := testPolicy()
	policy.Host.Capabilities = append(policy.Host.Capabilities, "plugin.storage")
	if err := os.WriteFile(packagePath, buildZip(t,
		storePackageEntries(t, storeManifestWithSchema("2.0.0", 2, "migrate"), "2.0.0")...), 0o600); err != nil {
		t.Fatal(err)
	}
	session, err := PrepareSession(t.Context(), store, packagePath, policy)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	type migrationResult struct {
		migration *pluginstorage.DataMigration
		err       error
	}
	prepared := make(chan migrationResult, 1)
	closed := make(chan error, 1)
	go func() {
		<-start
		migration, err := session.PrepareDataMigration(context.Background())
		prepared <- migrationResult{migration: migration, err: err}
	}()
	go func() {
		<-start
		closed <- session.Close()
	}()
	close(start)

	result := <-prepared
	if err := <-closed; err != nil {
		t.Fatalf("Session.Close() = %v", err)
	}
	if result.migration != nil {
		if _, err := result.migration.Plugin(); !errors.Is(err, pluginstorage.ErrMigrationClosed) {
			t.Fatalf("migration Plugin() after close error = %v, want ErrMigrationClosed (prepare error: %v)", err, result.err)
		}
	}
}

func TestSessionPreviewSourceChanged(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "original.nspp", "1.0.0")), "")

	same := prepareSession(t, store, storePackage(t, sourceDir, "original.nspp", "2.0.0"))
	if same.Preview().SourceChanged {
		t.Fatal("same filename SourceChanged = true")
	}
	closeSession(t, same)

	renamed := prepareSession(t, store, storePackage(t, sourceDir, "renamed.nspp", "2.0.0"))
	defer closeSession(t, renamed)

	preview := renamed.Preview()
	if !preview.SourceChanged {
		t.Fatal("renamed package SourceChanged = false, want true")
	}
	if preview.Source.Name != "renamed.nspp" {
		t.Fatalf("Source.Name = %q", preview.Source.Name)
	}
}

func TestSessionRejectsSameVersion(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	defer closeSession(t, session)

	preview := session.Preview()
	if preview.Current == nil || preview.Current.Manifest.Version != "1.0.0" {
		t.Fatalf("same-version preview Current = %+v", preview.Current)
	}

	if _, err := session.Confirm(ctx); !errors.Is(err, ErrVersionExists) {
		t.Fatalf("Confirm(same version) error = %v, want ErrVersionExists", err)
	}
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
		t.Fatalf("current changed after same-version reject: %q", got.TransactionID)
	}
	entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname))
	if err != nil || len(entries) != 1 {
		t.Fatalf("versions after same-version reject = %v, %v", entries, err)
	}

	// 失败后同一会话不再自动重试，Close 回收本次暂存。
	if _, err := session.Confirm(ctx); !errors.Is(err, ErrSessionSpent) || !errors.Is(err, ErrVersionExists) {
		t.Fatalf("repeated Confirm() error = %v, want ErrSessionSpent and ErrVersionExists", err)
	}
	closeSession(t, session)
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

func TestSessionPreviewDeepCopy(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer closeSession(t, session)

	first := session.Preview()
	if first.Current == nil || len(first.Manifest.Capabilities) == 0 ||
		len(first.Current.Manifest.Capabilities) == 0 {
		t.Fatalf("preview lacks mutable slices: %+v", first)
	}

	first.Manifest.Capabilities[0] = "mutated"
	first.Current.Manifest.Capabilities[0] = "mutated-current"
	first.Source.Name = "mutated.nspp"
	first.IconDataURI = "mutated"

	second := session.Preview()
	if second.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("preview manifest shares slice: %v", second.Manifest.Capabilities)
	}
	if second.Current.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("preview Current shares slice: %v", second.Current.Manifest.Capabilities)
	}
	if second.Source.Name != "demo.nspp" {
		t.Fatalf("preview Source = %+v", second.Source)
	}
	if second.IconDataURI != "" {
		t.Fatalf("preview IconDataURI = %q", second.IconDataURI)
	}
}

func TestSessionConflictAfterOtherCommit(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer closeSession(t, session)

	// 预览之后另一个事务发布；会话确认必须使用固定的旧 transaction ID。
	other := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "3.0.0")), first.Record.TransactionID)

	if _, err := session.Confirm(ctx); !errors.Is(err, ErrTransactionConflict) {
		t.Fatalf("Confirm(stale expected) error = %v, want ErrTransactionConflict", err)
	}
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != other.Record.TransactionID {
		t.Fatalf("current changed after conflict: %q", got.TransactionID)
	}

	if _, err := session.Confirm(ctx); !errors.Is(err, ErrSessionSpent) || !errors.Is(err, ErrTransactionConflict) {
		t.Fatalf("repeated Confirm() error = %v, want ErrSessionSpent and ErrTransactionConflict", err)
	}
	closeSession(t, session)
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

func TestSessionConcurrentConfirmSingleCommit(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	defer closeSession(t, session)

	type outcome struct {
		result CommitResult
		err    error
	}
	outcomes := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := session.Confirm(context.Background())
			outcomes <- outcome{result: result, err: err}
		}()
	}

	first := <-outcomes
	second := <-outcomes
	for _, got := range []outcome{first, second} {
		if got.err != nil || !got.result.Committed {
			t.Fatalf("concurrent Confirm() = %+v, %v", got.result, got.err)
		}
	}
	if first.result.Record.TransactionID != second.result.Record.TransactionID {
		t.Fatalf("concurrent confirms produced different transactions: %q vs %q",
			first.result.Record.TransactionID, second.result.Record.TransactionID)
	}

	entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname))
	if err != nil || len(entries) != 1 {
		t.Fatalf("versions after concurrent confirm = %v, %v", entries, err)
	}
}

// blockCommit 让下次 Store.Commit 的暂存同步阻塞到 release 关闭。
func blockCommit(t *testing.T, store *Store) (entered <-chan struct{}, release chan<- struct{}) {
	t.Helper()

	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	store.ops.syncTree = func(ctx context.Context, _ *os.Root, _ string) error {
		once.Do(func() { close(enteredCh) })

		select {
		case <-releaseCh:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return enteredCh, releaseCh
}

func TestSessionConfirmWaitCancellation(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	defer closeSession(t, session)
	entered, release := blockCommit(t, store)

	firstErr := make(chan error, 1)
	go func() {
		_, err := session.Confirm(context.Background())
		firstErr <- err
	}()
	<-entered

	// 第二个确认在等待会话令牌时可取消；取消不得影响正在执行的第一个确认。
	waitCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waitErr := make(chan error, 1)
	go func() {
		_, err := session.Confirm(waitCtx)
		waitErr <- err
	}()
	cancel()

	select {
	case err := <-waitErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting Confirm() error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting Confirm() did not return after cancellation")
	}

	close(release)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("in-flight Confirm() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight Confirm() did not finish")
	}
	if _, ok := store.Lookup(storeTestID); !ok {
		t.Fatal("in-flight Confirm() did not commit")
	}
}

func TestSessionConfirmAndCloseSerialized(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	entered, release := blockCommit(t, store)

	firstErr := make(chan error, 1)
	go func() {
		_, err := session.Confirm(context.Background())
		firstErr <- err
	}()
	<-entered

	// Close 阻塞等待正在执行的 Confirm，但不死锁；提交后 Close 不删版本。
	closeErr := make(chan error, 1)
	go func() { closeErr <- session.Close() }()

	close(release)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("Confirm() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Confirm() did not finish")
	}
	select {
	case err := <-closeErr:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close() did not finish after Confirm")
	}

	if _, ok := store.Lookup(storeTestID); !ok {
		t.Fatal("committed plugin missing after Close")
	}
	if err := session.Close(); err != nil {
		t.Fatalf("idempotent Close() error = %v", err)
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

func TestSessionFailureCleanupOnlyOwnStaging(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	first := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	second := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	firstDir := first.prepared.Directory()
	secondDir := second.prepared.Directory()

	originalSync := store.ops.syncTree
	store.ops.syncTree = func(context.Context, *os.Root, string) error { return errInjected }
	if _, err := first.Confirm(ctx); !errors.Is(err, errInjected) {
		t.Fatalf("Confirm() error = %v, want injected fault", err)
	}
	store.ops.syncTree = originalSync

	// 失败只清理本会话暂存，不影响另一个仍待确认的会话。
	closeSession(t, first)
	if _, err := os.Stat(firstDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed session staging still exists: %v", err)
	}
	if _, err := os.Stat(secondDir); err != nil {
		t.Fatalf("other session staging removed: %v", err)
	}

	result, err := second.Confirm(ctx)
	if err != nil || !result.Committed {
		t.Fatalf("second Confirm() = %+v, %v", result, err)
	}
	closeSession(t, second)
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

func TestSessionCloseCleanupRetry(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "1.0.0"))
	defer closeSession(t, session)

	prepared := session.prepared
	stagingDir := prepared.Directory()
	originalParent := prepared.parent
	// 用一个不属于暂存父目录的路径让第一次清理按路径归属拒绝删除。
	prepared.parent = filepath.Join(root, "outside-staging")

	if err := session.Close(); !errors.Is(err, ErrCleanup) {
		t.Fatalf("first Close() error = %v, want ErrCleanup", err)
	}
	if _, err := os.Stat(stagingDir); err != nil {
		t.Fatalf("staging removed despite cleanup failure: %v", err)
	}
	if _, err := session.Confirm(context.Background()); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("Confirm() after failed Close error = %v, want ErrSessionClosed", err)
	}

	// 恢复真实父目录后重试 Close，清理应成功且不删除父目录外内容。
	prepared.parent = originalParent
	closeSession(t, session)
	if _, err := os.Stat(stagingDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging still exists after retry: %v", err)
	}
	assertDirEmpty(t, filepath.Join(root, stagingDirname))
}

func TestSessionConfirmPublishedWithError(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer closeSession(t, session)

	// 提交点已经到达，但事务日志清理失败：必须返回 Committed=true 与错误。
	originalRemove := store.ops.remove
	store.ops.remove = func(root *os.Root, logical string) error {
		if strings.Contains(logical, "/"+transactionsDirname+"/") {
			return errInjected
		}

		return originalRemove(root, logical)
	}

	result, err := session.Confirm(ctx)
	if err == nil || !result.Committed {
		t.Fatalf("Confirm() = %+v, %v; want published-with-error", result, err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitPublished || !commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}

	// 重复确认返回原结果与原错误，不产生第二版本，也不伪装回滚。
	again, againErr := session.Confirm(ctx)
	if !again.Committed || again.Record.TransactionID != result.Record.TransactionID {
		t.Fatalf("repeated Confirm() = %+v", again)
	}
	if !errors.Is(againErr, errInjected) {
		t.Fatalf("repeated Confirm() error = %v, want original error", againErr)
	}

	// Close 不删除已发布版本；事务日志保留供恢复。
	closeSession(t, session)
	if _, err := os.Stat(versionDir(root, result.Record)); err != nil {
		t.Fatalf("published version removed by Close: %v", err)
	}
	journal := filepath.Join(root, storeTestID, transactionsDirname, result.Record.TransactionID+".json")
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("journal removed despite published-with-error: %v", err)
	}
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != result.Record.TransactionID {
		t.Fatalf("current transaction = %q", got.TransactionID)
	}
}

func TestSessionConfirmUncertainKeepsEvidence(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()
	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspp", "1.0.0")), "")

	session := prepareSession(t, store, storePackage(t, sourceDir, "demo.nspp", "2.0.0"))
	defer closeSession(t, session)

	// 替换 current 时写入损坏内容并报错，让提交结果无法判断。
	store.ops.replace = func(root *os.Root, _, current string) error {
		local, err := localizeLogical(current)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root.Name(), local), []byte("{broken"), 0o644); err != nil {
			return err
		}

		return errInjected
	}

	result, err := session.Confirm(ctx)
	if !errors.Is(err, ErrUncertainCommit) {
		t.Fatalf("Confirm() error = %v, want ErrUncertainCommit", err)
	}
	var commitErr *CommitError
	if !errors.As(err, &commitErr) || commitErr.State != CommitUncertain || commitErr.Committed {
		t.Fatalf("CommitError = %+v", commitErr)
	}
	if result.Committed {
		t.Fatal("uncertain result.Committed = true")
	}

	// 版本、事务日志与损坏 current 都是证据，不能被会话清理。
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 2 {
		t.Fatalf("versions after uncertain commit = %v, %v", entries, err)
	}
	journalDir := filepath.Join(root, storeTestID, transactionsDirname)
	if entries, err := os.ReadDir(journalDir); err != nil || len(entries) != 1 {
		t.Fatalf("journals after uncertain commit = %v, %v", entries, err)
	}
	currentPath := filepath.Join(root, storeTestID, currentFilename)
	if _, err := os.Stat(currentPath); err != nil {
		t.Fatalf("corrupt current removed: %v", err)
	}

	// 同一会话不再提交，重复调用保留原始不确定错误。
	if _, err := session.Confirm(ctx); !errors.Is(err, ErrSessionSpent) || !errors.Is(err, ErrUncertainCommit) {
		t.Fatalf("repeated Confirm() error = %v, want ErrSessionSpent and ErrUncertainCommit", err)
	}
	closeSession(t, session)
	if entries, err := os.ReadDir(journalDir); err != nil || len(entries) != 1 {
		t.Fatalf("journals removed by Close = %v, %v", entries, err)
	}

	// 修复 current 后由 Store.Recover 清理本事务新版本。
	writeCurrentFile(t, root, first.Record)
	if err := store.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 1 {
		t.Fatalf("versions after recovery = %v, %v", entries, err)
	}
}
