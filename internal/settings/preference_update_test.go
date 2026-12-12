//go:build windows

package settings

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

func preferenceUpdateRoot(test *testing.T) *core.Scope {
	test.Helper()
	root := core.NewRoot(core.RootOptions{DataDir: test.TempDir()})
	test.Cleanup(root.Dispose)
	root.Run(func() {
		if err := BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
	})
	return root
}

func TestPreferenceUpdateFreezesValuesAndBlocksOtherWriters(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		before, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		values := map[string]string{appearanceStorageKey: "dark", hotkeyStorageKey: "ctrl+alt+k"}
		want := maps.Clone(values)
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: before.Revision, Values: values})
		if err != nil || update.Hotkey() != "ctrl+alt+k" {
			test.Fatal(err)
		}
		defer update.Close()
		values[appearanceStorageKey] = "light"
		if _, err := ReadPreferenceState(root); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("capture allowed while waiting for platform registration")
		}
		if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: before.Revision}); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("second update acquired edit barrier")
		}
		for name, save := range map[string]func() error{
			"theme":    func() error { return saveAppearance(root, core.AppearanceLight) },
			"material": func() error { return SaveWindowMaterial(root, desktop.WindowMaterialMica) },
			"hotkey":   func() error { return SaveHotkey(root, DefaultHotkey) },
			"recovery": func() error { return SavePluginRecovery(root, time.Minute) },
			"paste":    func() error { return SaveAutoPaste(root, 5*time.Second) },
			"updates":  func() error { return SavePluginUpdateCheck(root, false) },
			"backup":   func() error { return restoreBackupValues(root, map[string]string{appearanceStorageKey: "light"}) },
		} {
			if err := save(); !errors.Is(err, ErrPreferenceBusy) {
				test.Fatalf("%s bypassed barrier: %v", name, err)
			}
		}
		if _, err := CaptureSyncPreferences(root); err == nil {
			test.Fatal("synchronization captured an in-flight application")
		}
		saved, err := preferenceOwner.Use(root).store.Snapshot()
		if err != nil || !reflect.DeepEqual(saved, before) {
			test.Fatal("beginning update wrote preferences")
		}
		committed, err := update.Commit(test.Context())
		if err != nil || !maps.Equal(committed.Values, want) || committed.Revision == before.Revision {
			test.Fatalf("frozen commit = %+v, %v", committed, err)
		}
		committed.Values[appearanceStorageKey] = "system"
		current, err := ReadPreferenceState(root)
		if err != nil || !maps.Equal(current.Values, want) {
			test.Fatal("returned state aliases saved values or barrier remained")
		}
		if _, err := update.Commit(test.Context()); !errors.Is(err, ErrPreferenceConsumed) {
			test.Fatal("consumed update committed twice")
		}
	})
}

func TestPreferenceUpdateRejectsStaleAndInvalidCandidates(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		before, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		if err := saveAppearance(root, core.AppearanceDark); err != nil {
			test.Fatal(err)
		}
		if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: before.Revision}); !errors.Is(err, ErrPreferenceConflict) {
			test.Fatal("old request overwrote a newer local edit")
		}
		current, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		for _, values := range []map[string]string{
			{appearanceStorageKey: "unknown"}, {"private.token": "not-allowed"}, {hotkeyStorageKey: "invalid"},
		} {
			if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: current.Revision, Values: values}); !errors.Is(err, ErrBackupValue) {
				test.Fatal("invalid candidate acquired edit barrier")
			}
		}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: current.Revision})
		if err != nil || update.Hotkey() != DefaultHotkey {
			test.Fatal("rejected candidate kept barrier or omitted hotkey did not use default")
		}
		state, err := update.Commit(test.Context())
		if err != nil || len(state.Values) != 0 || readSavedAppearance(root) != core.AppearanceSystem {
			test.Fatal("whole candidate did not remove omitted values")
		}
	})
}

func TestPreferenceUpdateCancellationAndOwnerCleanupReleaseBarrier(test *testing.T) {
	test.Parallel()
	for _, cancelRequest := range []bool{true, false} {
		name := "commit context"
		if cancelRequest {
			name = "original request context"
		}
		test.Run(name, func(test *testing.T) {
			root := preferenceUpdateRoot(test)
			root.Run(func() {
				before, err := ReadPreferenceState(root)
				if err != nil {
					test.Fatal(err)
				}
				ctx, cancel := context.WithCancel(test.Context())
				defer cancel()
				requestContext, commitContext := test.Context(), ctx
				if cancelRequest {
					requestContext, commitContext = ctx, test.Context()
				}
				update, err := BeginPreferenceUpdate(requestContext, root, PreferenceChange{
					Revision: before.Revision, Values: map[string]string{appearanceStorageKey: "dark"},
				})
				if err != nil {
					test.Fatal(err)
				}
				cancel()
				if _, err := update.Commit(commitContext); !errors.Is(err, context.Canceled) {
					test.Fatal("canceled update committed")
				}
				current, err := ReadPreferenceState(root)
				if err != nil || !reflect.DeepEqual(current, before) {
					test.Fatal("cancellation changed preferences or retained barrier")
				}
				owner := root.Child()
				update, err = BeginPreferenceUpdate(test.Context(), owner, PreferenceChange{Revision: current.Revision})
				if err != nil {
					test.Fatal(err)
				}
				owner.Dispose()
				if _, err := update.Commit(test.Context()); !errors.Is(err, ErrPreferenceConsumed) {
					test.Fatal("disposed request owner committed late result")
				}
				if err := saveAppearance(root, core.AppearanceDark); err != nil {
					test.Fatal("owner cleanup left an edit barrier")
				}
			})
		})
	}
}

func TestPreferenceUpdateUncertainWriteStopsLaterChanges(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		before, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		binding := preferenceOwner.Use(root)
		binding.store.replace = func(source, target string) error {
			if err := binding.store.root.Rename(source, target); err != nil {
				test.Fatal(err)
			}
			return errors.New("unknown result")
		}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: before.Revision, Values: map[string]string{appearanceStorageKey: "dark"},
		})
		if err != nil {
			test.Fatal(err)
		}
		if _, err := update.Commit(test.Context()); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("uncertain commit reported success")
		}
		if readSavedAppearance(root) != core.AppearanceSystem || binding.update != nil || binding.problem.GetUntracked() == "" {
			test.Fatal("uncertain value published or transaction was not released")
		}
		if _, err := ReadPreferenceState(root); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("uncertain file captured as authoritative")
		}
		if err := SavePluginUpdateCheck(root, false); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("later write overwrote uncertain state")
		}
	})
}

func TestPreferenceUpdateLateCancellationKeepsConfirmedCommit(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		before, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		ctx, cancel := context.WithCancel(test.Context())
		defer cancel()
		store := preferenceOwner.Use(root).store
		store.replace = func(source, target string) error {
			err := store.root.Rename(source, target)
			cancel()
			return err
		}
		update, err := BeginPreferenceUpdate(ctx, root, PreferenceChange{
			Revision: before.Revision, Values: map[string]string{appearanceStorageKey: "dark"},
		})
		if err != nil {
			test.Fatal(err)
		}
		state, err := update.Commit(ctx)
		if err != nil || state.Values[appearanceStorageKey] != "dark" {
			test.Fatal("late cancellation denied a confirmed file write")
		}
	})
}

func TestPreferenceUpdateUninitializedAndUnboundRejectSafely(test *testing.T) {
	test.Parallel()
	for _, update := range []*PreferenceUpdate{nil, {}} {
		update.Close()
		if _, err := update.Commit(test.Context()); !errors.Is(err, ErrPreferenceConsumed) {
			test.Fatal("uninitialized update committed")
		}
		if update.Hotkey() != DefaultHotkey {
			test.Fatal("uninitialized update produced an invalid key")
		}
	}
	root := core.NewRoot(core.RootOptions{})
	defer root.Dispose()
	root.Run(func() {
		if _, err := ReadPreferenceState(root); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal("unbound read fell back to asynchronous KV")
		}
		if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{}); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal("unbound update fell back to asynchronous KV")
		}
	})
}
