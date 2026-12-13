//go:build windows

package settings

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func TestPreferencesMigrateOnceAndKeepUnrelatedKV(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	seed := map[string]string{
		appearanceStorageKey: "dark", windowMaterialStorageKey: "mica", hotkeyStorageKey: "ctrl+space",
		pluginRecoveryStorageKey: "60", autoPasteStorageKey: "5", pluginUpdateCheckStorageKey: "0",
		telemetryStorageKey: "0", "private.token": "not-migrated",
	}
	backend := &hotkeyTestBackend{entries: maps.Clone(seed)}
	root := core.NewRoot(core.RootOptions{DataDir: directory, Storage: core.NewStore(backend)})
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		values, err := captureBackupValues(root)
		if err != nil || len(values) != 6 || values[appearanceStorageKey] != "dark" {
			test.Fatalf("migration = %v, %v", values, err)
		}
		if err := SaveHotkey(root, DefaultHotkey); err != nil {
			test.Fatal(err)
		}
		if err := saveAppearance(root, core.AppearanceLight); err != nil {
			test.Fatal(err)
		}
	})
	root.Dispose()
	if !maps.Equal(backend.entries, seed) {
		test.Fatal("migration or later save modified legacy storage")
	}
	backend.entries[appearanceStorageKey] = "system"
	root = core.NewRoot(core.RootOptions{DataDir: directory, Storage: core.NewStore(backend)})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		if readSavedAppearance(root) != core.AppearanceLight || ReadSavedHotkey(root) != DefaultHotkey {
			test.Fatal("reopen imported stale legacy values again")
		}
		if ReadSavedPluginRecovery(root) != time.Minute || ReadSavedAutoPaste(root) != 5*time.Second || ReadSavedPluginUpdateCheck(root) {
			test.Fatal("reopen lost other migrated preferences")
		}
	})
}

func TestPreferencesAllSaversUseOneSnapshot(test *testing.T) {
	test.Parallel()
	root := core.NewRoot(core.RootOptions{DataDir: test.TempDir()})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		for _, save := range []func() error{
			func() error { return saveAppearance(root, core.AppearanceDark) },
			func() error { return SaveWindowMaterial(root, desktop.WindowMaterialMica) },
			func() error { return SaveHotkey(root, "ctrl+space") },
			func() error { return SavePluginRecovery(root, time.Minute) },
			func() error { return SaveAutoPaste(root, 5*time.Second) },
			func() error { return SavePluginUpdateCheck(root, false) },
		} {
			if err := save(); err != nil {
				test.Fatal(err)
			}
		}
		values, err := captureBackupValues(root)
		if err != nil || len(values) != 6 || len(root.Storage().Keys()) != 0 {
			test.Fatalf("savers did not share durable state: %v, %v", values, err)
		}
		for _, reset := range []func() error{
			func() error { return saveAppearance(root, core.AppearanceSystem) },
			func() error { return SaveWindowMaterial(root, desktop.WindowMaterialNone) },
			func() error { return SaveHotkey(root, DefaultHotkey) },
			func() error { return SavePluginRecovery(root, DefaultPluginRecovery) },
			func() error { return SaveAutoPaste(root, DefaultAutoPaste) },
			func() error { return SavePluginUpdateCheck(root, DefaultPluginUpdateCheck) },
		} {
			if err := reset(); err != nil {
				test.Fatal(err)
			}
		}
		values, err = captureBackupValues(root)
		if err != nil || len(values) != 0 {
			test.Fatal("default reset left stale fields")
		}
	})
}

func TestPreferencesBackupImportIsSingleCheckedReplacement(test *testing.T) {
	test.Parallel()
	root := core.NewRoot(core.RootOptions{DataDir: test.TempDir()})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		if err := SavePluginRecovery(root, time.Minute); err != nil {
			test.Fatal(err)
		}
		binding := preferenceOwner.Use(root)
		replacements := 0
		binding.store.replace = func(source, target string) error {
			replacements++
			return binding.store.root.Rename(source, target)
		}
		if err := restoreBackupValues(root, map[string]string{appearanceStorageKey: "dark", windowMaterialStorageKey: "mica"}); err != nil {
			test.Fatal(err)
		}
		if replacements != 1 || ReadSavedPluginRecovery(root) != time.Minute {
			test.Fatal("backup import was not one replacement or lost omitted values")
		}
		if err := restoreBackupValues(root, map[string]string{appearanceStorageKey: "light", hotkeyStorageKey: "invalid"}); err == nil {
			test.Fatal("invalid backup accepted")
		}
		if replacements != 1 || readSavedAppearance(root) != core.AppearanceDark {
			test.Fatal("invalid backup partially applied")
		}
	})
}

func TestPreferencesInitializationFailureNeverFallsBackToWritingKV(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	path, err := localPreferenceDirectory(test.Context(), directory)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, preferenceFilename), []byte("damaged"), 0o600); err != nil {
		test.Fatal(err)
	}
	backend := &hotkeyTestBackend{entries: map[string]string{appearanceStorageKey: "dark"}}
	root := core.NewRoot(core.RootOptions{DataDir: directory, Storage: core.NewStore(backend)})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal(err)
		}
		if err := saveAppearance(root, core.AppearanceLight); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal("failed persistence fell back to legacy storage")
		}
		if _, err := CaptureSyncPreferences(root); err == nil {
			test.Fatal("unreadable preferences were captured as defaults")
		}
	})
	if backend.entries[appearanceStorageKey] != "dark" {
		test.Fatal("legacy value was overwritten")
	}
	data, err := os.ReadFile(filepath.Join(path, preferenceFilename))
	if err != nil || string(data) != "damaged" {
		test.Fatal("damaged document was silently replaced")
	}
}

func TestPreferencesOwnedByApplicationAcrossWindows(test *testing.T) {
	var owner *core.Scope
	var setupErr error
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		owner = scope
		setupErr = BindLocalPreferences(scope)
		for _, title := range []string{"first", "second"} {
			desktop.OpenWindow(scope, desktop.WindowOptions{Title: title, Width: 200, Height: 100}, func(view *core.Scope) core.Node {
				return core.Text{TestID: "preference-theme", ContentFunc: func() string { return appearanceValue(readSavedAppearance(view)) }}
			})
		}
	}, testDesktopEnvironment())
	if setupErr != nil {
		test.Fatal(setupErr)
	}
	app.Post(func() {
		if err := saveAppearance(owner, core.AppearanceDark); err != nil {
			test.Error(err)
		}
	})
	app.Settle()
	observed := 0
	for _, surface := range app.Surfaces() {
		if !surface.Exists("id:preference-theme") {
			continue
		}
		observed++
		if surface.Find("id:preference-theme").Text != "dark" {
			test.Fatal("window did not observe app-owned committed preferences")
		}
	}
	if observed != 2 {
		test.Fatalf("observed windows = %d", observed)
	}
}

func TestPreferencesUncertainCommitKeepsDisplayAndBlocksCapture(test *testing.T) {
	test.Parallel()
	root := core.NewRoot(core.RootOptions{DataDir: test.TempDir()})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		if err := saveAppearance(root, core.AppearanceDark); err != nil {
			test.Fatal(err)
		}
		binding := preferenceOwner.Use(root)
		binding.store.replace = func(source, target string) error {
			if err := binding.store.root.Rename(source, target); err != nil {
				test.Fatal(err)
			}
			return errors.New("unknown replacement result")
		}
		if err := saveAppearance(root, core.AppearanceLight); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal(err)
		}
		if readSavedAppearance(root) != core.AppearanceDark || binding.problem.GetUntracked() == "" {
			test.Fatal("uncertain commit was published or no warning remained")
		}
		if _, err := CaptureSyncPreferences(root); err == nil {
			test.Fatal("uncertain preferences were uploaded as authoritative")
		}
		if err := SaveAutoPaste(root, 5*time.Second); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("uncertain binding allowed further modification")
		}
	})
}

func TestPreferenceDirectoryAndInvalidMigration(test *testing.T) {
	test.Parallel()
	for _, directory := range []string{"", "."} {
		if _, err := localPreferenceDirectory(test.Context(), directory); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal("accepted non-absolute directory")
		}
	}
	directory := filepath.Join(test.TempDir(), "new-data")
	created, err := localPreferenceDirectory(test.Context(), directory)
	if err != nil || created != filepath.Join(directory, "preferences") {
		test.Fatalf("create application directory = %q, %v", created, err)
	}
	root := core.NewRoot(core.RootOptions{
		DataDir: directory,
		Storage: core.NewStore(&hotkeyTestBackend{entries: map[string]string{appearanceStorageKey: "invalid"}}),
	})
	defer root.Dispose()
	root.Run(func() {
		if err := BindLocalPreferences(root); !errors.Is(err, ErrBackupValue) {
			test.Fatal("invalid legacy values were accepted")
		}
		if err := SaveHotkey(root, "ctrl+space"); err == nil {
			test.Fatal("failed migration allowed changes")
		}
	})
	if _, err := os.Stat(filepath.Join(created, preferenceFilename)); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("failed migration left an authoritative file")
	}
}

func TestPreferencesInitializationFailureIsVisible(test *testing.T) {
	var directory string
	var owner *core.Scope
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		owner = scope
		var err error
		directory, err = localPreferenceDirectory(scope.Context(), scope.DataDir())
		if err != nil {
			test.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, preferenceFilename), []byte("damaged"), 0o600); err != nil {
			test.Fatal(err)
		}
		if err := BindLocalPreferences(scope); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal("corrupt preferences accepted")
		}
		return generalSettingsPage(scope, Options{}, settingsColorsFor(false))
	})
	app.WaitFor("id:app-settings-preference-store-error", time.Second)
	if app.Find("id:app-settings-preference-store-error").Text != "设置恢复模式" {
		test.Fatal("损坏的偏好没有显示恢复模式")
	}
	app.Press("id:app-settings-preference-recover")
	app.Press("id:app-settings-preference-cancel")
	if data, err := os.ReadFile(filepath.Join(directory, preferenceFilename)); err != nil || string(data) != "damaged" {
		test.Fatal("取消恢复后损坏文件发生变化")
	}
	app.Press("id:app-settings-preference-recover")
	app.Press("id:app-settings-preference-confirm")
	app.WaitForGone("id:app-settings-preference-store-error", time.Second)
	backups, err := filepath.Glob(filepath.Join(directory, "preferences-damaged-*.bak"))
	if err != nil || len(backups) != 1 {
		test.Fatalf("损坏文件备份 = %v，错误 %v", backups, err)
	}
	if data, err := os.ReadFile(backups[0]); err != nil || string(data) != "damaged" {
		test.Fatal("备份未完整保留损坏内容")
	}
	app.Post(func() {
		state, err := ReadPreferenceState(owner)
		if err != nil || state.Revision == "" || len(state.Values) != 0 {
			test.Errorf("恢复后的偏好 = %+v，错误 %v", state, err)
		}
		if err := SavePluginUpdateCheck(owner, false); err != nil {
			test.Error(err)
		}
	})
	app.Settle()
}

func TestPreferenceRecoveryPreservesLegacyValuesOnRestart(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	legacy := map[string]string{appearanceStorageKey: "invalid", "unrelated": "untouched"}
	backend := &hotkeyTestBackend{entries: maps.Clone(legacy)}
	options := core.RootOptions{DataDir: directory, Storage: core.NewStore(backend)}
	root := core.NewRoot(options)
	root.Run(func() {
		if err := BindLocalPreferences(root); !errors.Is(err, ErrBackupValue) {
			test.Fatal(err)
		}
		binding := preferenceOwner.Use(root)
		binding.recoverDefaults(root)
		if _, err := CaptureSyncPreferences(root); err != nil {
			test.Fatal(err)
		}
	})
	root.Dispose()
	if !maps.Equal(backend.entries, legacy) {
		test.Fatal("恢复默认设置更改了旧 KV 数据")
	}
	reopened := core.NewRoot(options)
	defer reopened.Dispose()
	reopened.Run(func() {
		if err := BindLocalPreferences(reopened); err != nil {
			test.Fatal(err)
		}
		state, err := ReadPreferenceState(reopened)
		if err != nil || state.Revision == "" || len(state.Values) != 0 {
			test.Fatalf("重启后再次迁移了无效值，偏好 = %+v，错误 %v", state, err)
		}
	})
}

func TestPreferenceDirectoryCanceledBeforeCreation(test *testing.T) {
	test.Parallel()
	directory := filepath.Join(test.TempDir(), "canceled-data")
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := localPreferenceDirectory(ctx, directory); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("canceled initialization created a directory")
	}
}
