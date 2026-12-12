package app

import (
	stdzip "archive/zip"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
	"github.com/nspark-dev/nspark/internal/search"
)

const migrationHostTestID = "dev.fixture.migration"

func migrationHostPackage(t *testing.T, name, version string, schema uint32, source string) string {
	t.Helper()
	bundle, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(source)}}, "main.tsx")
	if err != nil {
		t.Fatalf("compile migration bundle: %v", err)
	}
	value := manifest.Manifest{
		Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
		ID: migrationHostTestID, Name: "迁移测试", Version: version, Entry: "bundle.js",
		HostAPIVersion: 1, Runtime: manifest.Runtime{NSGo: "0.5.0"},
		Capabilities: []string{"plugin.storage"}, DataSchemaVersion: schema,
	}
	if schema > 1 {
		value.DataMigrationEntry = "migrate"
		value.Entries = []manifest.Entry{{Code: "migrate", Title: "迁移", Mode: manifest.EntryModeNone}}
	}
	manifestData, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode migration manifest: %v", err)
	}
	var archive bytes.Buffer
	writer := stdzip.NewWriter(&archive)
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{name: "manifest.json", data: manifestData},
		{name: "bundle.js", data: []byte(bundle)},
	} {
		file, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("create migration package entry: %v", err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write migration package entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close migration package: %v", err)
	}
	filename := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(filename, archive.Bytes(), 0o600); err != nil {
		t.Fatalf("write migration package: %v", err)
	}

	return filename
}

func migrationHostPolicy() install.Policy {
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = []string{"plugin.storage"}

	return policy
}

func commitMigrationFixture(t *testing.T, store *install.Store, policy install.Policy, filename string) catalog.Record {
	t.Helper()
	session, err := install.PrepareSession(t.Context(), store, filename, policy)
	if err != nil {
		t.Fatalf("prepare migration fixture: %v", err)
	}
	result, err := session.Confirm(t.Context())
	if err != nil {
		t.Fatalf("commit migration fixture: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close migration fixture session: %v", err)
	}

	return result.Record
}

func waitMigrationResult[T any](t *testing.T, app *nsgotest.App, result <-chan T, timeout time.Duration) T {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		app.Settle()
		select {
		case value := <-result:
			return value
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Fatalf("timed out waiting for migration operation")
	var zero T
	return zero
}

func releaseMigrationAndSettle(t *testing.T, app *nsgotest.App, release func()) {
	t.Helper()
	finished := make(chan struct{})
	go func() {
		release()
		close(finished)
	}()
	waitMigrationResult(t, app, finished, 3*time.Second)
}

func TestLauncherHostMigrationBarrierClosesAndBlocksPlugin(t *testing.T) {
	hostReady := make(chan *launcherHost, 1)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		runner := newPluginRunner(cx, pluginRunnerOptions{Mode: core.NewSignal(cx, panelModePlugin)})
		runner.currentID = migrationHostTestID
		runner.session = newFakePluginSession("old session")
		runner.phase.Set(pluginPhaseRunning)
		host := &launcherHost{
			cx: cx, live: []*launcherInstance{{runner: runner}},
			app: &Application{pluginInstall: installflow.Options{Policy: migrationHostPolicy()}},
		}
		hostReady <- host
	}, testDesktopEnvironment())
	host := <-hostReady
	result := make(chan struct {
		done    []<-chan struct{}
		release func()
		err     error
	}, 1)
	go func() {
		done, release, err := host.beginPluginMigration(t.Context(), migrationHostTestID)
		result <- struct {
			done    []<-chan struct{}
			release func()
			err     error
		}{done: done, release: release, err: err}
	}()
	started := waitMigrationResult(t, app, result, 3*time.Second)
	if started.err != nil || started.release == nil || len(started.done) != 1 {
		t.Fatalf("beginPluginMigration() = %+v", started)
	}
	select {
	case <-started.done[0]:
	default:
		t.Fatal("old plugin session was not closed")
	}
	blocked := make(chan error, 1)
	app.Post(func() {
		if !host.pluginMigrationActive(migrationHostTestID) {
			blocked <- errors.New("migration barrier was not active")
			return
		}
		blocked <- host.openPluginEntry(search.Entry{
			ID: "plugin:" + migrationHostTestID, Kind: search.Plugin,
		})
	})
	app.Settle()
	if err := <-blocked; !errors.Is(err, errPluginMigrationActive) {
		t.Fatalf("openPluginEntry() during migration = %v, want migration active", err)
	}
	releaseMigrationAndSettle(t, app, started.release)
	cleared := make(chan bool, 1)
	app.Post(func() { cleared <- !host.pluginMigrationActive(migrationHostTestID) })
	app.Settle()
	if !<-cleared {
		t.Fatal("migration barrier remained after release")
	}
}

func TestLauncherHostRunsCandidateMigrationBeforeCommit(t *testing.T) {
	requireWindowsStore(t)
	root := t.TempDir()
	store, err := install.OpenStore(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})
	policy := migrationHostPolicy()
	oldPackage := migrationHostPackage(t, "old.nspp", "1.0.0", 1, `export {};`)
	previous := commitMigrationFixture(t, store, policy, oldPackage)
	originalStorage, err := store.PluginStorage(migrationHostTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := originalStorage.SetItem(t.Context(), "schema", "1"); err != nil {
		t.Fatal(err)
	}
	updatedPackage := migrationHostPackage(t, "updated.nspp", "2.0.0", 2, `import { host } from "nsgo";
(async () => {
  await host.call("plugin.storage.setItem", {version: 1, key: "schema", value: "2"});
  host.post("plugin.entry.complete");
})();`)
	session, err := install.PrepareSession(t.Context(), store, updatedPackage, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("Session.Close() = %v", err)
		}
	})

	result := make(chan struct {
		migration *pluginstorage.DataMigration
		release   func()
		err       error
	}, 1)
	application := New(nil, nil, nil, nil, nil, installflow.Options{Policy: policy})
	hostReady := make(chan *launcherHost, 1)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		hostReady <- &launcherHost{cx: cx, app: application}
	}, testDesktopEnvironment())
	host := <-hostReady
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	go func() {
		migration, release, err := host.runDataMigration(ctx, session)
		result <- struct {
			migration *pluginstorage.DataMigration
			release   func()
			err       error
		}{migration: migration, release: release, err: err}
	}()

	var migrated struct {
		migration *pluginstorage.DataMigration
		release   func()
		err       error
	}
	migrated = waitMigrationResult(t, app, result, 8*time.Second)
	if migrated.release != nil {
		defer migrated.release()
	}
	if migrated.err != nil || migrated.migration == nil || migrated.release == nil {
		t.Fatalf("runDataMigration() = (%v, %v)", migrated.migration, migrated.err)
	}
	if previous.Manifest.Version != "1.0.0" {
		t.Fatalf("previous fixture record = %+v", previous)
	}
	temporaryStorage, err := migrated.migration.Plugin()
	if err != nil {
		t.Fatal(err)
	}
	if value, found, err := temporaryStorage.GetItem(t.Context(), "schema"); err != nil || !found || value != "2" {
		t.Fatalf("temporary migrated data = (%q, %v, %v)", value, found, err)
	}
	committed, err := session.ConfirmWithDataMigration(t.Context(), migrated.migration)
	if err != nil || !committed.Committed || committed.Record.Manifest.Version != "2.0.0" {
		t.Fatalf("ConfirmWithDataMigration() = %+v, %v", committed, err)
	}
	releaseMigrationAndSettle(t, app, migrated.release)
	if value, found, err := originalStorage.GetItem(t.Context(), "schema"); err != nil || !found || value != "2" {
		t.Fatalf("committed data = (%q, %v, %v)", value, found, err)
	}
}

func TestLauncherHostMigrationTimeoutRollsBackAndKeepsOldData(t *testing.T) {
	requireWindowsStore(t)
	root := t.TempDir()
	store, err := install.OpenStore(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})
	policy := migrationHostPolicy()
	oldPackage := migrationHostPackage(t, "old.nspp", "1.0.0", 1, `export {};`)
	commitMigrationFixture(t, store, policy, oldPackage)
	originalStorage, err := store.PluginStorage(migrationHostTestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := originalStorage.SetItem(t.Context(), "schema", "1"); err != nil {
		t.Fatal(err)
	}
	updatedPackage := migrationHostPackage(t, "updated.nspp", "2.0.0", 2, `import { host } from "nsgo";
(async () => {
  await host.call("plugin.storage.setItem", {version: 1, key: "schema", value: "temporary"});
})();`)
	session, err := install.PrepareSession(t.Context(), store, updatedPackage, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("Session.Close() = %v", err)
		}
	})

	application := New(nil, nil, nil, nil, nil, installflow.Options{Policy: policy})
	hostReady := make(chan *launcherHost, 1)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		hostReady <- &launcherHost{cx: cx, app: application}
	}, testDesktopEnvironment())
	host := <-hostReady
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan struct {
		migration *pluginstorage.DataMigration
		release   func()
		err       error
	}, 1)
	go func() {
		migration, release, err := host.runDataMigration(ctx, session)
		result <- struct {
			migration *pluginstorage.DataMigration
			release   func()
			err       error
		}{migration: migration, release: release, err: err}
	}()
	completed := waitMigrationResult(t, app, result, 8*time.Second)
	migration, release, err := completed.migration, completed.release, completed.err
	if release != nil {
		defer release()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runDataMigration() error = %v, want context deadline", err)
	}
	if migration != nil {
		if err := session.Close(); err != nil {
			t.Fatalf("Session.Close() after timeout = %v", err)
		}
	}
	if release != nil {
		releaseMigrationAndSettle(t, app, release)
	}
	if value, found, err := originalStorage.GetItem(t.Context(), "schema"); err != nil || !found || value != "1" {
		t.Fatalf("original data after timeout = (%q, %v, %v)", value, found, err)
	}
}
