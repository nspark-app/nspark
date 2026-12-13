package syncdata

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestStoreLargeValidPayloadSurvivesReopen(test *testing.T) {
	requireStorePlatform(test)
	directory := test.TempDir()
	key := testStoreKey(test)
	store := openTestStore(test, directory, key)
	var records Records
	for index := range 10 {
		records.Secrets = append(records.Secrets, Secret{
			ID: "item-" + strconv.Itoa(index), Kind: "token", Value: strings.Repeat("a", maxSecretValueBytes),
		})
	}
	committed, err := store.Replace(test.Context(), "", records)
	if err != nil {
		test.Fatalf("大载荷加密后保存失败: %v", err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	reopened := openTestStore(test, directory, key)
	state, err := reopened.Snapshot()
	if err != nil || state.Revision != committed.Revision || !Equal(state.Records, records) {
		test.Fatal("重新打开后未能还原完整载荷")
	}
}

func TestStoreLifecycleSurvivesReopen(t *testing.T) {
	requireStorePlatform(t)
	directory := t.TempDir()
	key := testStoreKey(t)
	store := openTestStore(t, directory, key)

	initial, err := store.Snapshot()
	if err != nil || initial.Revision != "" || !reflect.DeepEqual(initial.Records, Records{}) {
		t.Fatalf("initial Snapshot() = %+v, %v", initial, err)
	}
	if _, err := os.Stat(filepath.Join(directory, storeFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenStore created an empty data file: %v", err)
	}

	want := Records{
		Commands: []Command{{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}},
		Aliases:  []Alias{{ID: "settings", Alias: "设置", Target: "app-settings", Enabled: true}},
		Secrets:  []Secret{{ID: "github-token", Kind: "token", Value: "private-value"}},
	}
	committed, err := store.Replace(t.Context(), initial.Revision, want)
	if err != nil || committed.Revision == "" || !reflect.DeepEqual(committed.Records, want) {
		t.Fatalf("Replace() = %+v, %v", committed, err)
	}

	data, err := os.ReadFile(filepath.Join(directory, storeFilename))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("private-value")) {
		t.Fatal("local data file contains the secret in plaintext")
	}
	if len(data) == 0 || !bytes.Contains(data, []byte(storeFormat)) {
		t.Fatal("local data file is not a valid envelope")
	}

	unchanged, err := store.Replace(t.Context(), committed.Revision, want)
	if err != nil || unchanged.Revision != committed.Revision {
		t.Fatalf("idempotent Replace() = %+v, %v", unchanged, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestStore(t, directory, key)
	got, err := reopened.Snapshot()
	if err != nil || !reflect.DeepEqual(got, committed) {
		t.Fatalf("reopened Snapshot() = %+v, %v; want %+v", got, err, committed)
	}
}

func TestStoreRejectsStaleRevisionWithoutChangingState(t *testing.T) {
	requireStorePlatform(t)
	store := openTestStore(t, t.TempDir(), testStoreKey(t))
	committed, err := store.Replace(t.Context(), "", testStoreRecords())
	if err != nil {
		t.Fatal(err)
	}

	changed := testStoreRecords()
	changed.Commands[0].Name = "第二个名称"
	if _, err := store.Replace(t.Context(), "stale", changed); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("stale Replace() = %v, want ErrStoreConflict", err)
	}
	got, err := store.Snapshot()
	if err != nil || !reflect.DeepEqual(got, committed) {
		t.Fatalf("Snapshot() after stale Replace() = %+v, %v; want %+v", got, err, committed)
	}
}

func TestStoreVerifiedSnapshotChecksLiveFile(test *testing.T) {
	requireStorePlatform(test)
	for _, scenario := range []string{"missing", "corrupt", "changed revision", "changed records"} {
		test.Run(scenario, func(test *testing.T) {
			directory := test.TempDir()
			store := openTestStore(test, directory, testStoreKey(test))
			if initial, err := store.VerifiedSnapshot(test.Context()); err != nil || initial.Revision != "" {
				test.Fatalf("首次读取空目录失败: %v", err)
			}
			state, err := store.Replace(test.Context(), "", testStoreRecords())
			if err != nil {
				test.Fatal(err)
			}
			ctx, cancel := context.WithCancel(test.Context())
			cancel()
			if _, err := store.VerifiedSnapshot(ctx); !errors.Is(err, context.Canceled) {
				test.Fatalf("取消核验返回 %v", err)
			}
			if got, err := store.VerifiedSnapshot(test.Context()); err != nil || !reflect.DeepEqual(got, state) {
				test.Fatalf("取消核验影响后续读取: %v", err)
			}
			path := filepath.Join(directory, storeFilename)
			switch scenario {
			case "missing":
				err = os.Remove(path)
			case "corrupt":
				err = os.WriteFile(path, []byte("invalid"), 0o600)
			default:
				if scenario == "changed revision" {
					state.Revision = strings.Repeat("A", 26)
				} else {
					state.Records.Commands[0].Name = "另一个名称"
				}
				encoded, encodeErr := store.encode(state)
				if encodeErr != nil {
					test.Fatal(encodeErr)
				}
				err = os.WriteFile(path, encoded, 0o600)
			}
			if err != nil {
				test.Fatal(err)
			}
			if got, err := store.VerifiedSnapshot(test.Context()); !errors.Is(err, ErrStoreUncertain) || got.Revision != "" {
				test.Fatalf("外部文件变化后核验返回 %v", err)
			}
			if _, err := store.Snapshot(); !errors.Is(err, ErrStoreUncertain) {
				test.Fatalf("文件变化后仍允许读取缓存: %v", err)
			}
		})
	}
}

func TestStoreRejectsWrongKeyAndTampering(t *testing.T) {
	requireStorePlatform(t)
	directory := t.TempDir()
	key := testStoreKey(t)
	store := openTestStore(t, directory, key)
	if _, err := store.Replace(t.Context(), "", testStoreRecords()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	wrongKey := testStoreKey(t)
	if other, err := OpenStore(t.Context(), directory, wrongKey); !errors.Is(err, ErrStoreFormat) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("OpenStore(wrong key) = %v, want ErrStoreFormat", err)
	}

	data, err := os.ReadFile(filepath.Join(directory, storeFilename))
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(filepath.Join(directory, storeFilename), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if other, err := OpenStore(t.Context(), directory, key); !errors.Is(err, ErrStoreFormat) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("OpenStore(tampered) = %v, want ErrStoreFormat", err)
	}
}

func TestStoreReplacementFailureRequiresReopen(t *testing.T) {
	requireStorePlatform(t)
	directory := t.TempDir()
	key := testStoreKey(t)
	store := openTestStore(t, directory, key)
	store.replace = func(string, string) error { return errors.New("injected replacement failure") }

	if _, err := store.Replace(t.Context(), "", testStoreRecords()); !errors.Is(err, ErrStoreUncertain) {
		t.Fatalf("Replace() = %v, want ErrStoreUncertain", err)
	}
	if _, err := store.Snapshot(); !errors.Is(err, ErrStoreUncertain) {
		t.Fatalf("Snapshot() after uncertain replacement = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestStore(t, directory, key)
	state, err := reopened.Snapshot()
	if err != nil || state.Revision != "" || !reflect.DeepEqual(state.Records, Records{}) {
		t.Fatalf("reopened state after failed replacement = %+v, %v", state, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != storeLockname {
		t.Fatalf("temporary files remain after failed replacement: %+v", entries)
	}
}

func TestStoreClosedAndCanceled(t *testing.T) {
	requireStorePlatform(t)
	store := openTestStore(t, t.TempDir(), testStoreKey(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Replace(ctx, "", testStoreRecords()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Replace() = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Snapshot(); !errors.Is(err, ErrStore) {
		t.Fatalf("closed Snapshot() = %v", err)
	}
	if _, err := store.Replace(t.Context(), "", Records{}); !errors.Is(err, ErrStore) {
		t.Fatalf("closed Replace() = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireStorePlatform(t *testing.T) {
	t.Helper()
	if !storePlatformSupported {
		t.Skip("自定义数据 Store 当前仅支持 Windows")
	}
}

func openTestStore(t *testing.T, directory string, key []byte) *Store {
	t.Helper()
	store, err := OpenStore(t.Context(), directory, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func testStoreKey(t *testing.T) []byte {
	t.Helper()
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testStoreRecords() Records {
	return Records{Commands: []Command{{ID: "first", Name: "第一条", Trigger: "one", Action: "one", Enabled: true}}}
}
