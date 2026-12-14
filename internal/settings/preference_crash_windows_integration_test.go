//go:build windows && integration

package settings

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/nspark-dev/nspark/internal/testutil/crashtest"
)

func nextCrashPreferences() map[string]string {
	return map[string]string{appearanceStorageKey: "light", windowMaterialStorageKey: "mica"}
}

func TestPreferenceStoreCrashChild(test *testing.T) {
	directory := crashtest.ChildDirectory()
	if directory == "" {
		return
	}
	store := openTestPreferenceStore(test, directory)
	current, err := store.Snapshot()
	if err != nil {
		test.Fatal(err)
	}
	store.replace = crashtest.PauseAtReplace(store.root)
	_, err = store.Replace(test.Context(), current.Revision, nextCrashPreferences())
	test.Fatalf("偏好替换未按预期中断: %v", err)
}

func TestPreferenceStoreReopensAfterForcedTermination(test *testing.T) {
	for _, stage := range []string{"before", "after"} {
		test.Run(stage, func(test *testing.T) {
			directory := test.TempDir()
			store := openTestPreferenceStore(test, directory)
			initial, err := store.Replace(test.Context(), "", map[string]string{
				appearanceStorageKey: "dark", hotkeyStorageKey: "ctrl+space",
			})
			if err != nil {
				test.Fatal(err)
			}
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			crashtest.Interrupt(test, "TestPreferenceStoreCrashChild", directory, stage)
			reopened := openTestPreferenceStore(test, directory)
			current, err := reopened.Snapshot()
			if err != nil || current.Revision == "" {
				test.Fatalf("偏好重开失败: %v", err)
			}
			want := initial.Values
			if stage == "after" {
				want = nextCrashPreferences()
			}
			if (current.Revision == initial.Revision) != (stage == "before") || !maps.Equal(current.Values, want) {
				test.Fatalf("中断后偏好内容与修订号不一致: %+v", current)
			}
			updated, err := reopened.Replace(test.Context(), current.Revision, map[string]string{})
			if err != nil || updated.Revision == current.Revision || len(updated.Values) != 0 {
				test.Fatalf("重开后未能继续提交偏好: %v", err)
			}
		})
	}
}

func TestPreferenceStoreRecoveryCrashChild(test *testing.T) {
	directory := crashtest.ChildDirectory()
	if directory == "" {
		return
	}
	store, err := openPreferenceStore(test.Context(), directory, true)
	if err != nil {
		test.Fatal(err)
	}
	defer store.Close()
	store.replace = crashtest.PauseAtReplace(store.root)
	_, err = store.recoverDefaults(test.Context())
	test.Fatalf("恢复默认值未按预期中断: %v", err)
}

func TestPreferenceStoreRecoveryAfterForcedTermination(test *testing.T) {
	for _, stage := range []string{"before", "after"} {
		test.Run(stage, func(test *testing.T) {
			directory := test.TempDir()
			original := []byte(`{"format":"nspark.preferences",`)
			if err := os.WriteFile(filepath.Join(directory, preferenceFilename), original, 0o600); err != nil {
				test.Fatal(err)
			}
			crashtest.Interrupt(test, "TestPreferenceStoreRecoveryCrashChild", directory, stage)
			backups, err := filepath.Glob(filepath.Join(directory, "preferences-damaged-*.bak"))
			if err != nil || len(backups) != 1 {
				test.Fatalf("未找到唯一的损坏偏好备份: %v", err)
			}
			backup, err := os.ReadFile(backups[0])
			if err != nil || !bytes.Equal(backup, original) {
				test.Fatalf("备份与损坏文件不符: %v", err)
			}
			store, err := openPreferenceStore(test.Context(), directory, true)
			if err != nil {
				test.Fatal(err)
			}
			defer store.Close()
			if stage == "before" {
				if !bytes.Equal(store.damaged, original) {
					test.Fatal("替换前退出后未保留损坏原件")
				}
				if _, err := store.recoverDefaults(test.Context()); err != nil {
					test.Fatal(err)
				}
			}
			state, err := store.Snapshot()
			if err != nil || state.Revision == "" || len(state.Values) != 0 {
				test.Fatalf("未恢复默认偏好: %v", err)
			}
		})
	}
}
