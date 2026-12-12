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

func TestPreferenceGuardKeepsBarrierThroughApplicationAndFinalization(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		before, err := ReadPreferenceState(root)
		if err != nil {
			test.Fatal(err)
		}
		guard, err := BeginPreferenceGuard(test.Context(), root)
		if err != nil {
			test.Fatal(err)
		}
		defer guard.Close()
		captured, err := guard.State()
		if err != nil || !reflect.DeepEqual(captured, before) {
			test.Fatal("guard did not capture authoritative state")
		}
		captured.Values[appearanceStorageKey] = "light"
		for name, save := range map[string]func() error{
			"theme":    func() error { return saveAppearance(root, core.AppearanceDark) },
			"material": func() error { return SaveWindowMaterial(root, desktop.WindowMaterialMica) },
			"hotkey":   func() error { return SaveHotkey(root, DefaultHotkey) },
			"recovery": func() error { return SavePluginRecovery(root, time.Minute) },
			"paste":    func() error { return SaveAutoPaste(root, 5*time.Second) },
			"updates":  func() error { return SavePluginUpdateCheck(root, false) },
			"backup":   func() error { return restoreBackupValues(root, map[string]string{}) },
		} {
			if err := save(); !errors.Is(err, ErrPreferenceBusy) {
				test.Fatalf("%s bypassed preview barrier: %v", name, err)
			}
		}
		if _, err := BeginPreferenceGuard(test.Context(), root); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("overlapping preview accepted")
		}
		if _, err := ReadPreferenceState(root); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("unowned state capture accepted")
		}
		if _, err := captureBackupValues(root); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("backup capture bypassed preview barrier")
		}
		if _, err := CaptureSyncPreferences(root); err == nil {
			test.Fatal("unowned synchronization capture bypassed barrier")
		}
		stored, err := preferenceOwner.Use(root).store.Snapshot()
		if err != nil || !reflect.DeepEqual(stored, before) {
			test.Fatal("guard acquisition or state mutation wrote preferences")
		}
		values := map[string]string{appearanceStorageKey: "dark", autoPasteStorageKey: "5"}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: before.Revision, Values: values, Guard: guard,
		})
		if err != nil {
			test.Fatal(err)
		}
		if _, err := guard.State(); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("guard exposed in-flight platform application")
		}
		committed, err := update.Commit(test.Context())
		if err != nil || committed.Revision == before.Revision {
			test.Fatal(err)
		}
		current, err := guard.State()
		if err != nil || current.Revision != committed.Revision || !maps.Equal(current.Values, values) {
			test.Fatal("guard did not record confirmed local revision")
		}
		committed.Values[appearanceStorageKey] = "light"
		current.Values[appearanceStorageKey] = "light"
		if err := SavePluginUpdateCheck(root, false); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("local commit released barrier before journal finalization")
		}
		if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: current.Revision, Guard: guard,
		}); !errors.Is(err, ErrPreferenceConsumed) {
			test.Fatal("guard permitted a second candidate")
		}
		guard.Close()
		guard.Close()
		current, err = ReadPreferenceState(root)
		if err != nil || !maps.Equal(current.Values, values) {
			test.Fatal("finalization lost values or retained barrier")
		}
		if err := SavePluginUpdateCheck(root, false); err != nil {
			test.Fatal("finalization left ordinary settings locked")
		}
	})
}

func TestPreferenceGuardRejectsInvalidForeignAndConsumedUse(test *testing.T) {
	test.Parallel()
	root, other := preferenceUpdateRoot(test), preferenceUpdateRoot(test)
	var guard *PreferenceGuard
	var before PreferenceState
	root.Run(func() {
		var err error
		guard, err = BeginPreferenceGuard(test.Context(), root)
		if err != nil {
			test.Fatal(err)
		}
		before, err = guard.State()
		if err != nil {
			test.Fatal(err)
		}
		for _, change := range []PreferenceChange{
			{Revision: "stale", Guard: guard},
			{Revision: before.Revision, Values: map[string]string{"unexpected": "value"}, Guard: guard},
		} {
			if _, err := BeginPreferenceUpdate(test.Context(), root, change); err == nil {
				test.Fatal("invalid candidate accepted")
			}
			if guard.used {
				test.Fatal("rejected candidate consumed guard")
			}
		}
	})
	other.Run(func() {
		if _, err := BeginPreferenceUpdate(test.Context(), other, PreferenceChange{
			Revision: before.Revision, Guard: guard,
		}); !errors.Is(err, ErrPreferenceConflict) {
			test.Fatal("foreign preference binding borrowed guard")
		}
	})
	root.Run(func() {
		guard.Close()
		if _, err := guard.State(); !errors.Is(err, ErrPreferenceConsumed) {
			test.Fatal("closed guard returned usable snapshot")
		}
		if _, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: before.Revision, Guard: guard,
		}); !errors.Is(err, ErrPreferenceConsumed) {
			test.Fatal("closed guard accepted late candidate")
		}
		for _, invalid := range []*PreferenceGuard{nil, {}} {
			invalid.Close()
			if _, err := invalid.State(); !errors.Is(err, ErrPreferenceConsumed) {
				test.Fatal("uninitialized guard accepted")
			}
		}
	})
}

func TestPreferenceGuardCancellationAndScopeCleanup(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		ctx, cancel := context.WithCancel(test.Context())
		cancel()
		if _, err := BeginPreferenceGuard(ctx, root); !errors.Is(err, context.Canceled) {
			test.Fatal("canceled request acquired guard")
		}
		ctx, cancel = context.WithCancel(test.Context())
		defer cancel()
		guard, err := BeginPreferenceGuard(ctx, root)
		if err != nil {
			test.Fatal(err)
		}
		cancel()
		if _, err := guard.State(); !errors.Is(err, context.Canceled) {
			test.Fatal("canceled preview exposed usable snapshot")
		}
		if err := SavePluginUpdateCheck(root, false); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("cancellation released guard before worker cleanup")
		}
		guard.Close()
		owner := root.Child()
		guard, err = BeginPreferenceGuard(test.Context(), owner)
		if err != nil {
			test.Fatal(err)
		}
		state, err := guard.State()
		if err != nil {
			test.Fatal(err)
		}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{Revision: state.Revision, Guard: guard})
		if err != nil {
			test.Fatal(err)
		}
		owner.Dispose()
		if err := SavePluginUpdateCheck(root, false); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("owner cleanup allowed writes while platform application remained in flight")
		}
		if _, err := update.Commit(test.Context()); err == nil {
			test.Fatal("application committed after preview owner closed")
		}
		if err := SavePluginUpdateCheck(root, false); err != nil {
			test.Fatal("application cleanup failed to release remaining barrier")
		}
	})
}

func TestPreferenceGuardUncertainPersistenceRemainsFailClosed(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		guard, err := BeginPreferenceGuard(test.Context(), root)
		if err != nil {
			test.Fatal(err)
		}
		defer guard.Close()
		state, err := guard.State()
		if err != nil {
			test.Fatal(err)
		}
		store := preferenceOwner.Use(root).store
		store.replace = func(source, target string) error {
			if err := store.root.Rename(source, target); err != nil {
				test.Fatal(err)
			}
			return errors.New("unknown commit result")
		}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: state.Revision, Guard: guard, Values: map[string]string{appearanceStorageKey: "dark"},
		})
		if err != nil {
			test.Fatal(err)
		}
		if _, err := update.Commit(test.Context()); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("uncertain persistence accepted")
		}
		if _, err := guard.State(); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("guard exposed unconfirmed state")
		}
		guard.Close()
		if _, err := BeginPreferenceGuard(test.Context(), root); !errors.Is(err, ErrPreferenceUncertain) {
			test.Fatal("new preview bypassed uncertain persistence")
		}
	})
}

func TestPreferenceGuardLateCancellationDoesNotUndoConfirmedWrite(test *testing.T) {
	test.Parallel()
	root := preferenceUpdateRoot(test)
	root.Run(func() {
		ctx, cancel := context.WithCancel(test.Context())
		defer cancel()
		guard, err := BeginPreferenceGuard(ctx, root)
		if err != nil {
			test.Fatal(err)
		}
		defer guard.Close()
		before, err := guard.State()
		if err != nil {
			test.Fatal(err)
		}
		store := preferenceOwner.Use(root).store
		store.replace = func(source, target string) error {
			err := store.root.Rename(source, target)
			cancel()
			return err
		}
		update, err := BeginPreferenceUpdate(test.Context(), root, PreferenceChange{
			Revision: before.Revision, Guard: guard, Values: map[string]string{appearanceStorageKey: "dark"},
		})
		if err != nil {
			test.Fatal(err)
		}
		committed, err := update.Commit(test.Context())
		if err != nil || committed.Values[appearanceStorageKey] != "dark" {
			test.Fatal("late preview cancellation denied confirmed persistence")
		}
		if err := SavePluginUpdateCheck(root, false); !errors.Is(err, ErrPreferenceBusy) {
			test.Fatal("late cancellation released finalization barrier")
		}
		guard.Close()
		current, err := ReadPreferenceState(root)
		if err != nil || current.Revision != committed.Revision || current.Values[appearanceStorageKey] != "dark" {
			test.Fatal("guard cleanup undid confirmed persistence")
		}
	})
}
