//go:build windows

package settings

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func openTestPreferenceStore(test *testing.T, directory string) *PreferenceStore {
	test.Helper()
	store, err := OpenPreferenceStore(test.Context(), directory)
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

func TestPreferenceStoreWholeSnapshotReopens(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestPreferenceStore(test, directory)
	initial, err := store.Snapshot()
	if err != nil || initial.Revision != "" || len(initial.Values) != 0 {
		test.Fatalf("initial = %+v, %v", initial, err)
	}
	values := map[string]string{appearanceStorageKey: "dark", windowMaterialStorageKey: "mica", hotkeyStorageKey: "ctrl+space"}
	first, err := store.Replace(test.Context(), "", values)
	if err != nil || first.Revision == "" || !maps.Equal(first.Values, values) {
		test.Fatalf("first replace = %+v, %v", first, err)
	}
	values[appearanceStorageKey] = "light"
	first.Values[appearanceStorageKey] = "system"
	current, err := store.Snapshot()
	if err != nil || current.Values[appearanceStorageKey] != "dark" {
		test.Fatal("store retained caller maps")
	}
	same, err := store.Replace(test.Context(), current.Revision, current.Values)
	if err != nil || same.Revision != current.Revision {
		test.Fatal("no-op changed revision")
	}
	next, err := store.Replace(test.Context(), current.Revision, map[string]string{appearanceStorageKey: "light"})
	if err != nil || len(next.Values) != 1 || next.Revision == current.Revision {
		test.Fatalf("whole replacement = %+v, %v", next, err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	reopened := openTestPreferenceStore(test, directory)
	loaded, err := reopened.Snapshot()
	if err != nil || !reflect.DeepEqual(loaded, next) {
		test.Fatalf("reopened = %+v, %v", loaded, err)
	}
	cleared, err := reopened.Replace(test.Context(), loaded.Revision, map[string]string{})
	if err != nil || len(cleared.Values) != 0 || cleared.Revision == "" {
		test.Fatalf("defaults = %+v, %v", cleared, err)
	}
}

func TestPreferenceStoreRejectsInvalidAndStaleReplacement(test *testing.T) {
	test.Parallel()
	store := openTestPreferenceStore(test, test.TempDir())
	initial, err := store.Replace(test.Context(), "", map[string]string{appearanceStorageKey: "dark"})
	if err != nil {
		test.Fatal(err)
	}
	for _, values := range []map[string]string{
		{"secret.token": "private-value"},
		{appearanceStorageKey: "invalid"},
		{hotkeyStorageKey: "ctrl+ctrl+k"},
		{pluginRecoveryStorageKey: "1234"},
		{telemetryStorageKey: "0"},
	} {
		if _, err := store.Replace(test.Context(), initial.Revision, values); !errors.Is(err, ErrBackupValue) {
			test.Fatal(err)
		}
	}
	if _, err := store.Replace(test.Context(), "", initial.Values); !errors.Is(err, ErrPreferenceConflict) {
		test.Fatal(err)
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := store.Replace(ctx, initial.Revision, map[string]string{}); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	current, err := store.Snapshot()
	if err != nil || !reflect.DeepEqual(current, initial) {
		test.Fatal("rejected mutation changed preferences")
	}
}

func TestPreferenceStoreReplacementErrorRequiresReopen(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name    string
		applied bool
	}{
		{name: "not replaced"},
		{name: "replaced before error", applied: true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			directory := test.TempDir()
			store := openTestPreferenceStore(test, directory)
			initial, err := store.Replace(test.Context(), "", map[string]string{appearanceStorageKey: "dark"})
			if err != nil {
				test.Fatal(err)
			}
			store.replace = func(source, target string) error {
				if testCase.applied {
					if err := store.root.Rename(source, target); err != nil {
						test.Fatal(err)
					}
				}
				return errors.New("injected storage failure")
			}
			if _, err := store.Replace(test.Context(), initial.Revision, map[string]string{appearanceStorageKey: "light"}); !errors.Is(err, ErrPreferenceUncertain) {
				test.Fatal(err)
			}
			if _, err := store.Snapshot(); !errors.Is(err, ErrPreferenceUncertain) {
				test.Fatal("uncertain store returned an authoritative snapshot")
			}
			if _, err := store.Replace(test.Context(), initial.Revision, initial.Values); !errors.Is(err, ErrPreferenceUncertain) {
				test.Fatal("uncertain store accepted a later write")
			}
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			reopened := openTestPreferenceStore(test, directory)
			state, err := reopened.Snapshot()
			want := "dark"
			if testCase.applied {
				want = "light"
			}
			if err != nil || state.Values[appearanceStorageKey] != want {
				test.Fatalf("reopened = %+v, %v", state, err)
			}
			entries, err := os.ReadDir(directory)
			if err != nil || len(entries) != 2 {
				test.Fatal("temporary file leaked")
			}
		})
	}
}

func TestPreferenceStoreLateCancellationPreservesConfirmedWrite(test *testing.T) {
	test.Parallel()
	store := openTestPreferenceStore(test, test.TempDir())
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	store.replace = func(source, target string) error {
		err := store.root.Rename(source, target)
		cancel()
		return err
	}
	state, err := store.Replace(ctx, "", map[string]string{appearanceStorageKey: "dark"})
	if err != nil || state.Revision == "" {
		test.Fatalf("confirmed write lost to cancellation: %+v, %v", state, err)
	}
}

func TestPreferenceStoreConcurrentCAS(test *testing.T) {
	test.Parallel()
	store := openTestPreferenceStore(test, test.TempDir())
	const callers = 8
	results := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Go(func() {
			_, err := store.Replace(test.Context(), "", map[string]string{appearanceStorageKey: "dark"})
			results <- err
		})
	}
	group.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrPreferenceConflict) {
			test.Fatal(err)
		}
	}
	if succeeded != 1 {
		test.Fatalf("successful writers = %d", succeeded)
	}
}

func TestPreferenceStoreRejectsCorruptionAndExternalChanges(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestPreferenceStore(test, directory)
	state, err := store.Replace(test.Context(), "", map[string]string{appearanceStorageKey: "dark"})
	if err != nil {
		test.Fatal(err)
	}
	path := filepath.Join(directory, preferenceFilename)
	valid, err := os.ReadFile(path)
	if err != nil {
		test.Fatal(err)
	}
	for _, testCase := range []struct {
		name string
		data []byte
	}{
		{name: "truncated", data: valid[:len(valid)-1]},
		{name: "duplicate key", data: bytes.Replace(valid, []byte(`"format":`), []byte(`"format":"invalid","format":`), 1)},
		{name: "unknown key", data: bytes.Replace(valid, []byte(`"format":`), []byte(`"unknown":true,"format":`), 1)},
		{name: "bad payload", data: bytes.ReplaceAll(valid, []byte(`"dark"`), []byte(`"invalid"`))},
		{name: "oversized", data: bytes.Repeat([]byte(" "), maxPreferenceFile+1)},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			corruptDirectory := test.TempDir()
			if err := os.WriteFile(filepath.Join(corruptDirectory, preferenceFilename), testCase.data, 0o600); err != nil {
				test.Fatal(err)
			}
			if store, err := OpenPreferenceStore(test.Context(), corruptDirectory); !errors.Is(err, ErrPreferenceStore) {
				store.Close()
				test.Fatal("accepted invalid preference document")
			}
		})
	}
	if err := os.WriteFile(path, bytes.ReplaceAll(valid, []byte(`"dark"`), []byte(`"light"`)), 0o600); err != nil {
		test.Fatal(err)
	}
	if _, err := store.Replace(test.Context(), state.Revision, state.Values); !errors.Is(err, ErrPreferenceUncertain) {
		test.Fatal("same-revision external mutation was overwritten")
	}
}

func TestPreferenceStoreOwnershipAndClosedState(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestPreferenceStore(test, directory)
	if other, err := OpenPreferenceStore(test.Context(), directory); !errors.Is(err, ErrPreferenceStore) {
		other.Close()
		test.Fatal("multiple owners accepted")
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	openTestPreferenceStore(test, directory)
	for _, closed := range []*PreferenceStore{store, nil, {}} {
		if _, err := closed.Snapshot(); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal(err)
		}
		if _, err := closed.Replace(test.Context(), "", map[string]string{}); !errors.Is(err, ErrPreferenceStore) {
			test.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			test.Fatal(err)
		}
	}
}

func TestPreferenceRecoveryRejectsUnsupportedFiles(test *testing.T) {
	test.Parallel()
	for _, content := range [][]byte{
		[]byte(`{"format":"nspark.preferences","version":2}`),
		[]byte(`{"format":"other.product","version":1}`),
		bytes.Repeat([]byte("x"), maxPreferenceFile+1),
	} {
		directory := test.TempDir()
		path := filepath.Join(directory, preferenceFilename)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			test.Fatal(err)
		}
		store, err := openPreferenceStore(test.Context(), directory, true)
		if store != nil || !errors.Is(err, ErrPreferenceStore) {
			store.Close()
			test.Fatal("不支持的文档进入了可覆盖的恢复模式")
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, content) {
			test.Fatal("原文档发生变化")
		}
	}
}

func TestPreferenceRecoveryChecksOriginalAndKeepsBackup(test *testing.T) {
	test.Parallel()
	for _, scenario := range []string{"empty", "changed", "removed", "canceled", "uncertain"} {
		test.Run(scenario, func(test *testing.T) {
			directory := test.TempDir()
			path := filepath.Join(directory, preferenceFilename)
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				test.Fatal(err)
			}
			store, err := openPreferenceStore(test.Context(), directory, true)
			if err != nil {
				test.Fatal(err)
			}
			defer store.Close()
			if _, err := store.Snapshot(); !errors.Is(err, ErrPreferenceStore) {
				test.Fatal("损坏文件被当成正常的空配置")
			}
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			var want error
			switch scenario {
			case "changed":
				if err := os.WriteFile(path, []byte("external"), 0o600); err != nil {
					test.Fatal(err)
				}
				want = ErrPreferenceConflict
			case "removed":
				if err := os.Remove(path); err != nil {
					test.Fatal(err)
				}
				want = ErrPreferenceConflict
			case "canceled":
				cancel()
				want = context.Canceled
			case "uncertain":
				store.replace = func(string, string) error { return errors.New("replace failed") }
				want = ErrPreferenceUncertain
			}
			state, err := store.recoverDefaults(ctx)
			if !errors.Is(err, want) {
				test.Fatalf("恢复返回 %v，期望 %v", err, want)
			}
			backups, err := filepath.Glob(filepath.Join(directory, "preferences-damaged-*.bak"))
			wantBackups := 0
			if want == nil || want == ErrPreferenceUncertain {
				wantBackups = 1
			}
			if err != nil || len(backups) != wantBackups {
				test.Fatalf("备份不符合预期 %v，错误 %v", backups, err)
			}
			if want != nil {
				if _, err := store.Snapshot(); err == nil {
					test.Fatal("失败后错误发布了新偏好")
				}
				return
			}
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			reopened := openTestPreferenceStore(test, directory)
			got, err := reopened.Snapshot()
			if err != nil || state.Revision == "" || !reflect.DeepEqual(got, state) || len(got.Values) != 0 {
				test.Fatalf("重启后偏好 = %+v，错误 %v", got, err)
			}
		})
	}
}

func TestPreferenceStoreRejectsDirectoryEntries(test *testing.T) {
	test.Parallel()
	for _, name := range []string{preferenceFilename, preferenceLockname} {
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			if err := os.Mkdir(filepath.Join(directory, name), 0o700); err != nil {
				test.Fatal(err)
			}
			if store, err := OpenPreferenceStore(test.Context(), directory); !errors.Is(err, ErrPreferenceStore) {
				store.Close()
				test.Fatal("accepted directory instead of regular file")
			}
		})
	}
}

func TestPreferenceStoreCanceledOpenLeavesDirectoryUntouched(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	store, err := OpenPreferenceStore(ctx, directory)
	if !errors.Is(err, context.Canceled) || store != nil {
		store.Close()
		test.Fatalf("canceled open = %v, %v", store, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		test.Fatalf("canceled open left files: %v, %v", entries, err)
	}
	openTestPreferenceStore(test, directory)
}
