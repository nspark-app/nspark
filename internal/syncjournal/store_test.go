//go:build windows

package syncjournal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func openTestStore(test *testing.T, directory string) *Store {
	test.Helper()
	store, err := Open(directory, testProfile)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	})
	return store
}

func requireState(test *testing.T, store *Store, want State) {
	test.Helper()
	got, err := store.Load(test.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		test.Fatalf("Load = %+v, %v; want %+v", got, err, want)
	}
}

func TestStoreLifecycleSurvivesReopen(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestStore(test, directory)
	requireState(test, store, State{})
	if _, err := os.Stat(filepath.Join(directory, stateFilename)); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("Open must not create an empty state file")
	}
	pending := testPending(test)
	staged, err := store.Stage(test.Context(), "", pending)
	if err != nil || staged.Revision == "" || staged.Baseline != nil || staged.Pending == nil {
		test.Fatalf("Stage = %+v, %v", staged, err)
	}
	clear(pending.Before)
	clear(pending.Candidate)
	requireState(test, store, staged)
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	store = openTestStore(test, directory)
	requireState(test, store, staged)
	confirmed, err := store.Confirm(test.Context(), staged.Revision, `"remote-1"`)
	if err != nil || confirmed.Pending.ConfirmedVersion != `"remote-1"` || confirmed.Baseline != nil {
		test.Fatalf("Confirm = %+v, %v", confirmed, err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	store = openTestStore(test, directory)
	requireState(test, store, confirmed)
	completed, err := store.Complete(test.Context(), confirmed.Revision)
	if err != nil || completed.Pending != nil || string(completed.Baseline) != string(confirmed.Pending.Candidate) {
		test.Fatalf("Complete = %+v, %v", completed, err)
	}
	if completed.Revision == confirmed.Revision || confirmed.Revision == staged.Revision {
		test.Fatal("state revisions were reused")
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	store = openTestStore(test, directory)
	requireState(test, store, completed)
	next := testPending(test)
	next.RequireAbsent = false
	next.ExpectedVersion = `"remote-1"`
	staged, err = store.Stage(test.Context(), completed.Revision, next)
	if err != nil || string(staged.Baseline) != string(completed.Baseline) {
		test.Fatalf("second Stage = %+v, %v", staged, err)
	}
}

func TestStoreRejectsTransitionsWithoutChangingState(test *testing.T) {
	test.Parallel()
	store := openTestStore(test, test.TempDir())
	if _, err := store.Confirm(test.Context(), "", "v1"); !errors.Is(err, ErrNotConfirmed) {
		test.Fatal(err)
	}
	if _, err := store.Complete(test.Context(), ""); !errors.Is(err, ErrNotConfirmed) {
		test.Fatal(err)
	}
	pending := testPending(test)
	pending.ConfirmedVersion = "v1"
	if _, err := store.Stage(test.Context(), "", pending); !errors.Is(err, ErrInvalidState) {
		test.Fatal(err)
	}
	requireState(test, store, State{})
	pending.ConfirmedVersion = ""
	staged, err := store.Stage(test.Context(), "", pending)
	if err != nil {
		test.Fatal(err)
	}
	for _, testCase := range []struct {
		name string
		run  func() (State, error)
		want error
	}{
		{name: "stale stage", run: func() (State, error) { return store.Stage(test.Context(), "", pending) }, want: ErrConflict},
		{name: "pending stage", run: func() (State, error) { return store.Stage(test.Context(), staged.Revision, pending) }, want: ErrPending},
		{name: "stale confirm", run: func() (State, error) { return store.Confirm(test.Context(), "", "v1") }, want: ErrConflict},
		{name: "empty confirm", run: func() (State, error) { return store.Confirm(test.Context(), staged.Revision, "") }, want: ErrNotConfirmed},
		{name: "invalid confirm", run: func() (State, error) { return store.Confirm(test.Context(), staged.Revision, "v1\n") }, want: ErrInvalidState},
		{name: "unconfirmed complete", run: func() (State, error) { return store.Complete(test.Context(), staged.Revision) }, want: ErrNotConfirmed},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			if _, err := testCase.run(); !errors.Is(err, testCase.want) {
				test.Fatalf("got %v, want %v", err, testCase.want)
			}
			requireState(test, store, staged)
		})
	}
	confirmed, err := store.Confirm(test.Context(), staged.Revision, "v1")
	if err != nil {
		test.Fatal(err)
	}
	if _, err := store.Confirm(test.Context(), confirmed.Revision, "v2"); !errors.Is(err, ErrConflict) {
		test.Fatal(err)
	}
	requireState(test, store, confirmed)
}

func TestStoreReplaceFailuresRequireReload(test *testing.T) {
	test.Parallel()
	for _, applied := range []bool{false, true} {
		name := "before replacement"
		if applied {
			name = "replacement succeeded but reported error"
		}
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			store := openTestStore(test, directory)
			staged, err := store.Stage(test.Context(), "", testPending(test))
			if err != nil {
				test.Fatal(err)
			}
			store.replace = func(oldPath, newPath string) error {
				if applied {
					if err := store.root.Rename(oldPath, newPath); err != nil {
						test.Fatal(err)
					}
				}
				return errors.New("injected storage failure")
			}
			if _, err := store.Confirm(test.Context(), staged.Revision, "v1"); !errors.Is(err, ErrIO) {
				test.Fatal(err)
			}
			loaded, err := store.Load(test.Context())
			if err != nil {
				test.Fatal(err)
			}
			if !applied {
				requireState(test, store, staged)
			} else if loaded.Revision == staged.Revision || loaded.Pending.ConfirmedVersion != "v1" {
				test.Fatal("reload lost confirmed replacement")
			}
			entries, err := os.ReadDir(directory)
			if err != nil || len(entries) != 2 {
				test.Fatalf("temporary files leaked: %v, %v", entries, err)
			}
		})
	}
}

func TestStoreRefusesChangedOrOversizedState(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name string
		data []byte
	}{
		{name: "corrupted", data: []byte(`{"format":"other"}`)},
		{name: "oversized", data: bytes.Repeat([]byte(" "), maxStateBytes+1)},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			directory := test.TempDir()
			store := openTestStore(test, directory)
			if err := os.WriteFile(filepath.Join(directory, stateFilename), testCase.data, 0o600); err != nil {
				test.Fatal(err)
			}
			if _, err := store.Stage(test.Context(), "", testPending(test)); !errors.Is(err, ErrInvalidState) {
				test.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(directory, stateFilename))
			if err != nil || !bytes.Equal(data, testCase.data) {
				test.Fatal("invalid state was overwritten")
			}
		})
	}
}

func TestStoreCanceledAndClosed(test *testing.T) {
	test.Parallel()
	store := openTestStore(test, test.TempDir())
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := store.Load(ctx); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	if _, err := store.Stage(ctx, "", testPending(test)); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	requireState(test, store, State{})
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	for _, closed := range []*Store{store, nil, {}} {
		if _, err := closed.Load(test.Context()); !errors.Is(err, ErrClosed) {
			test.Fatal(err)
		}
		if _, err := closed.Stage(test.Context(), "", testPending(test)); !errors.Is(err, ErrClosed) {
			test.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			test.Fatal(err)
		}
	}
}

func TestStoreConcurrentCAS(test *testing.T) {
	test.Parallel()
	store := openTestStore(test, test.TempDir())
	pending := testPending(test)
	const callers = 16
	results := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Go(func() {
			_, err := store.Stage(test.Context(), "", pending)
			results <- err
		})
	}
	group.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrConflict) {
			test.Fatal(err)
		}
	}
	if succeeded != 1 {
		test.Fatalf("successful writers = %d", succeeded)
	}
}

func TestStoreRejectsUnsafeFiles(test *testing.T) {
	test.Parallel()
	for _, name := range []string{stateFilename, lockFilename} {
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			if err := os.Mkdir(filepath.Join(directory, name), 0o700); err != nil {
				test.Fatal(err)
			}
			if store, err := Open(directory, testProfile); err == nil {
				store.Close()
				test.Fatal("accepted directory instead of regular file")
			}
		})
	}
	for _, directory := range []string{"", ".", filepath.Join(test.TempDir(), "missing")} {
		if store, err := Open(directory, testProfile); !errors.Is(err, ErrInvalidRoot) {
			store.Close()
			test.Fatalf("invalid root = %v", err)
		}
	}
	directory := test.TempDir()
	if err := os.WriteFile(filepath.Join(directory, stateFilename), []byte(`{"secret":"plaintext"}`), 0o600); err != nil {
		test.Fatal(err)
	}
	if store, err := Open(directory, testProfile); !errors.Is(err, ErrInvalidState) {
		store.Close()
		test.Fatalf("corrupt state = %v", err)
	}
}

func TestStoreExclusiveOwnershipAndProfile(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestStore(test, directory)
	if other, err := Open(directory, testProfile); !errors.Is(err, ErrLocked) {
		other.Close()
		test.Fatalf("second owner = %v", err)
	}
	if _, err := store.Stage(test.Context(), "", testPending(test)); err != nil {
		test.Fatal(err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	if other, err := Open(directory, "bcdefghijklmnopqrstuvwxyzza"); !errors.Is(err, ErrInvalidState) {
		other.Close()
		test.Fatalf("different profile = %v", err)
	}
	openTestStore(test, directory)
}
