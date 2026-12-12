package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestPluginStoragePersistsAndIsolatesData(t *testing.T) {
	root := t.TempDir()
	registry, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	first, err := registry.Plugin("dev.example.first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.Plugin("dev.example.second")
	if err != nil {
		t.Fatal(err)
	}
	largeValue := strings.Repeat("x", 6<<20)
	if err := first.SetItem(t.Context(), "large", largeValue); err != nil {
		t.Fatalf("SetItem() error = %v", err)
	}
	if err := first.SetItem(t.Context(), "empty", ""); err != nil {
		t.Fatalf("SetItem(empty) error = %v", err)
	}
	if err := second.SetItem(t.Context(), "large", "other plugin"); err != nil {
		t.Fatalf("SetItem(other plugin) error = %v", err)
	}
	if got, found, err := first.GetItem(t.Context(), "large"); err != nil || !found || got != largeValue {
		t.Fatalf("GetItem(large) = (%d bytes, %v, %v)", len(got), found, err)
	}
	if got, found, err := first.GetItem(t.Context(), "empty"); err != nil || !found || got != "" {
		t.Fatalf("GetItem(empty) = (%q, %v, %v)", got, found, err)
	}
	if got, found, err := first.GetItem(t.Context(), "missing"); err != nil || found || got != "" {
		t.Fatalf("GetItem(missing) = (%q, %v, %v)", got, found, err)
	}
	keys, err := first.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys() error = %v", err)
	}
	if want := []string{"empty", "large"}; !slices.Equal(keys, want) {
		t.Fatalf("Keys() = %q, want %q", keys, want)
	}

	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	first, err = reopened.Plugin("dev.example.first")
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := first.GetItem(t.Context(), "large"); err != nil || !found || got != largeValue {
		t.Fatalf("GetItem() after reopen = (%d bytes, %v, %v)", len(got), found, err)
	}
	if err := first.RemoveItem(t.Context(), "empty"); err != nil {
		t.Fatalf("RemoveItem() error = %v", err)
	}
	if err := first.RemoveItem(t.Context(), "empty"); err != nil {
		t.Fatalf("RemoveItem(missing) error = %v", err)
	}
}

func TestPluginStorageSerializesConcurrentAccess(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	plugin, err := registry.Plugin("dev.example.concurrent")
	if err != nil {
		t.Fatal(err)
	}
	values := []string{"first", "second", "third", strings.Repeat("z", 1<<20)}
	if err := plugin.SetItem(t.Context(), "shared", values[0]); err != nil {
		t.Fatal(err)
	}

	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			for write := range 20 {
				value := values[(worker+write)%len(values)]
				if err := plugin.SetItem(t.Context(), "shared", value); err != nil {
					t.Errorf("SetItem() error = %v", err)
					return
				}
				stored, found, err := plugin.GetItem(t.Context(), "shared")
				if err != nil || !found || !slices.Contains(values, stored) {
					t.Errorf("GetItem() = (%q, %v, %v)", stored, found, err)
					return
				}
			}
		})
	}
	workers.Wait()
}

func TestPluginStorageRejectsInvalidNamespaceAndCorruptEntry(t *testing.T) {
	root := t.TempDir()
	registry, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	for _, id := range []string{"", "../other", "dev.example/other"} {
		if _, err := registry.Plugin(id); !errors.Is(err, ErrInvalidPluginID) {
			t.Errorf("Plugin(%q) error = %v, want ErrInvalidPluginID", id, err)
		}
	}
	plugin, err := registry.Plugin("dev.example.corrupt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, pluginDataDirname, "dev.example.corrupt"), 0o700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(root, pluginDataDirname, "dev.example.corrupt", keyValueDirname, entryFilename("broken"))
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(`{"key":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := plugin.GetItem(t.Context(), "broken"); found || !errors.Is(err, ErrCorruptEntry) {
		t.Fatalf("GetItem(corrupt) = (found %v, %v), want ErrCorruptEntry", found, err)
	}
	if _, err := plugin.Keys(t.Context()); !errors.Is(err, ErrCorruptEntry) {
		t.Fatalf("Keys() error = %v, want ErrCorruptEntry", err)
	}
}

func TestPluginStorageClearAndRemoveDataKeepOtherNamespaces(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	first, err := registry.Plugin("dev.example.one")
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.Plugin("dev.example.two")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetItem(t.Context(), "key", "one"); err != nil {
		t.Fatal(err)
	}
	attachment := filepath.Join(registry.root.Name(), "dev.example.one", "attachment.bin")
	if err := os.WriteFile(attachment, []byte("attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := second.SetItem(t.Context(), "key", "two"); err != nil {
		t.Fatal(err)
	}
	if err := first.Clear(t.Context()); err != nil {
		t.Fatalf("Clear() error = %v", err)
	}
	if keys, err := first.Keys(t.Context()); err != nil || len(keys) != 0 {
		t.Fatalf("Keys() after Clear = (%q, %v)", keys, err)
	}
	if data, err := os.ReadFile(attachment); err != nil || string(data) != "attachment" {
		t.Fatalf("Clear() removed plugin attachment: %q, %v", data, err)
	}
	if err := first.SetItem(t.Context(), "after-clear", "works"); err != nil {
		t.Fatalf("SetItem() after Clear error = %v", err)
	}
	if err := registry.RemovePluginData(t.Context(), "dev.example.one"); err != nil {
		t.Fatalf("RemovePluginData() error = %v", err)
	}
	if _, err := os.Stat(attachment); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RemovePluginData() kept plugin attachment: %v", err)
	}
	if _, found, err := first.GetItem(t.Context(), "after-clear"); err != nil || found {
		t.Fatalf("GetItem() after RemovePluginData = (found %v, %v)", found, err)
	}
	if got, found, err := second.GetItem(t.Context(), "key"); err != nil || !found || got != "two" {
		t.Fatalf("other plugin data changed: (%q, %v, %v)", got, found, err)
	}
}

func TestPluginStorageHonorsCanceledContextAndClosedRegistry(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := registry.Plugin("dev.example.context")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := plugin.SetItem(ctx, "key", "value"); !errors.Is(err, context.Canceled) {
		t.Fatalf("SetItem(canceled) error = %v, want context.Canceled", err)
	}
	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := plugin.GetItem(t.Context(), "key"); !errors.Is(err, ErrClosed) {
		t.Fatalf("GetItem(closed) error = %v, want ErrClosed", err)
	}
}

func TestPluginStorageDataMigrationSwapsCompletePluginDirectory(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	plugin, err := registry.Plugin("dev.example.migration")
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "old", "value"); err != nil {
		t.Fatal(err)
	}
	attachment := filepath.Join(registry.root.Name(), "dev.example.migration", "attachment.txt")
	if err := os.WriteFile(attachment, []byte("old attachment"), 0o600); err != nil {
		t.Fatal(err)
	}

	migration, err := registry.PrepareMigration(t.Context(), "dev.example.migration")
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := migration.Plugin()
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := migrated.GetItem(t.Context(), "old"); err != nil || !found || got != "value" {
		t.Fatalf("migrated old item = (%q, %v, %v)", got, found, err)
	}
	if err := migrated.SetItem(t.Context(), "new", "migrated"); err != nil {
		t.Fatal(err)
	}
	result, err := migration.Commit(t.Context())
	if err != nil || !result.Committed {
		t.Fatalf("Commit() = %+v, %v", result, err)
	}
	if err := migration.Close(); err != nil {
		t.Fatalf("Close() after commit = %v", err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "new"); err != nil || !found || got != "migrated" {
		t.Fatalf("committed new item = (%q, %v, %v)", got, found, err)
	}
	if data, err := os.ReadFile(attachment); err != nil || string(data) != "old attachment" {
		t.Fatalf("attachment after migration = %q, %v", data, err)
	}
}

func TestPluginStorageDataMigrationCancellationKeepsSource(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	plugin, err := registry.Plugin("dev.example.migration-cancel")
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "key", "source"); err != nil {
		t.Fatal(err)
	}
	migration, err := registry.PrepareMigration(t.Context(), "dev.example.migration-cancel")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := migration.Commit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Commit(canceled) error = %v, want context.Canceled", err)
	}
	if err := migration.Close(); err != nil {
		t.Fatal(err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "key"); err != nil || !found || got != "source" {
		t.Fatalf("source after canceled migration = (%q, %v, %v)", got, found, err)
	}
}

func TestPluginStorageDataMigrationWithoutSourceCommitsEmptyGeneration(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })

	migration, err := registry.PrepareMigration(t.Context(), "dev.example.empty-migration")
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := migration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if descriptor.HasSource {
		t.Fatal("empty migration unexpectedly reported a source directory")
	}
	result, err := migration.Commit(t.Context())
	if err != nil || !result.Committed {
		t.Fatalf("Commit() = %+v, %v", result, err)
	}
	if err := migration.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(registry.root.Name(), descriptor.PluginID))
	if err != nil || !info.IsDir() {
		t.Fatalf("empty migration destination = %v, %v", info, err)
	}
	entries, err := os.ReadDir(filepath.Join(registry.root.Name(), descriptor.PluginID))
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty migration contents = %v, %v", entries, err)
	}
}

func TestPluginStorageRecoversMigrationRollback(t *testing.T) {
	root := t.TempDir()
	registry, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })

	const id = "dev.example.migration-recovery"
	plugin, err := registry.Plugin(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetItem(t.Context(), "key", "old"); err != nil {
		t.Fatal(err)
	}
	dataRoot := registry.root.Name()
	temporary := migrationDirectoryPrefix + strings.Repeat("A", 26)
	descriptor := MigrationDescriptor{
		PluginID:           id,
		TemporaryDirectory: temporary,
		BackupDirectory:    temporary + "-backup",
		HasSource:          true,
	}
	if err := os.Rename(filepath.Join(dataRoot, id), filepath.Join(dataRoot, descriptor.BackupDirectory)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataRoot, descriptor.TemporaryDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataRoot, id), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := registry.RecoverMigration(t.Context(), descriptor, MigrationRollback); err != nil {
		t.Fatal(err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "key"); err != nil || !found || got != "old" {
		t.Fatalf("recovered old data = (%q, %v, %v)", got, found, err)
	}
	for _, name := range []string{descriptor.TemporaryDirectory, descriptor.BackupDirectory} {
		if _, err := os.Stat(filepath.Join(dataRoot, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("recovery kept %q: %v", name, err)
		}
	}
}

func TestPluginStorageRecoversMigrationComplete(t *testing.T) {
	root := t.TempDir()
	registry, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })

	const id = "dev.example.migration-complete"
	dataRoot := registry.root.Name()
	temporary := migrationDirectoryPrefix + strings.Repeat("B", 26)
	descriptor := MigrationDescriptor{
		PluginID:           id,
		TemporaryDirectory: temporary,
		BackupDirectory:    temporary + "-backup",
		HasSource:          true,
	}
	if err := os.MkdirAll(filepath.Join(dataRoot, descriptor.BackupDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	oldRoot, err := os.OpenRoot(filepath.Join(dataRoot, descriptor.BackupDirectory))
	if err != nil {
		t.Fatal(err)
	}
	oldRegistry := newRegistry(oldRoot)
	oldPlugin, err := oldRegistry.Plugin(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := oldPlugin.SetItem(t.Context(), "key", "old"); err != nil {
		t.Fatal(err)
	}
	if err := oldRegistry.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(dataRoot, descriptor.TemporaryDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	temporaryRoot, err := os.OpenRoot(filepath.Join(dataRoot, descriptor.TemporaryDirectory))
	if err != nil {
		t.Fatal(err)
	}
	temporaryRegistry := newRegistry(temporaryRoot)
	temporaryPlugin, err := temporaryRegistry.Plugin(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := temporaryPlugin.SetItem(t.Context(), "key", "new"); err != nil {
		t.Fatal(err)
	}
	if err := temporaryRegistry.Close(); err != nil {
		t.Fatal(err)
	}

	if err := registry.RecoverMigration(t.Context(), descriptor, MigrationComplete); err != nil {
		t.Fatal(err)
	}
	plugin, err := registry.Plugin(id)
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := plugin.GetItem(t.Context(), "key"); err != nil || !found || got != "new" {
		t.Fatalf("recovered new data = (%q, %v, %v)", got, found, err)
	}
	for _, name := range []string{descriptor.TemporaryDirectory, descriptor.BackupDirectory} {
		if _, err := os.Stat(filepath.Join(dataRoot, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("completion kept %q: %v", name, err)
		}
	}
}

func TestPluginStorageRejectsInvalidMigrationDescriptor(t *testing.T) {
	registry, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })

	descriptor := MigrationDescriptor{
		PluginID:           "dev.example.invalid-migration",
		TemporaryDirectory: migrationDirectoryPrefix + "../escape",
		BackupDirectory:    "escape",
		HasSource:          true,
	}
	if err := registry.RecoverMigration(t.Context(), descriptor, MigrationRollback); !errors.Is(err, ErrMigrationRecovery) {
		t.Fatalf("RecoverMigration() error = %v, want ErrMigrationRecovery", err)
	}
}
