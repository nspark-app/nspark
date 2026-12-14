//go:build windows && integration

package syncdata

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/nspark-dev/nspark/internal/testutil/crashtest"
)

// 父子进程共用固定测试密钥，不读取系统凭据或应用目录。
func crashStore(test *testing.T, directory string) *Store {
	test.Helper()
	return openTestStore(test, directory, bytes.Repeat([]byte{0x19}, storeKeyBytes))
}

func crashRecords() Records {
	return Records{
		Aliases: []Alias{{ID: "prefs", Alias: "偏好", Target: "app-settings", Enabled: true}},
		Secrets: []Secret{{ID: "fixture", Kind: "token", Value: "crash-test-sample-value"}},
	}
}

func TestStoreCrashChild(test *testing.T) {
	directory := crashtest.ChildDirectory()
	if directory == "" {
		return
	}
	store := crashStore(test, directory)
	state, err := store.Snapshot()
	if err != nil {
		test.Fatal(err)
	}
	store.replace = crashtest.PauseAtReplace(store.root)
	_, err = store.Replace(test.Context(), state.Revision, crashRecords())
	test.Fatalf("加密文件替换未按预期中断: %v", err)
}

func TestStoreReopensAfterForcedTermination(test *testing.T) {
	for _, stage := range []string{"before", "after"} {
		test.Run(stage, func(test *testing.T) {
			directory := test.TempDir()
			store := crashStore(test, directory)
			initial, err := store.Replace(test.Context(), "", testStoreRecords())
			if err != nil {
				test.Fatal(err)
			}
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			crashtest.Interrupt(test, "TestStoreCrashChild", directory, stage)
			// 包括替换前进程退出留下的临时文件。
			entries, err := os.ReadDir(directory)
			if err != nil {
				test.Fatal(err)
			}
			for _, entry := range entries {
				data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
				if err != nil || bytes.Contains(data, []byte(crashRecords().Secrets[0].Value)) {
					test.Fatalf("文件读取失败或包含测试明文: %s, %v", entry.Name(), err)
				}
			}
			reopened := crashStore(test, directory)
			state, err := reopened.VerifiedSnapshot(test.Context())
			if err != nil || state.Revision == "" {
				test.Fatalf("重开后数据认证失败: %v", err)
			}
			want := initial.Records
			if stage == "after" {
				want = crashRecords()
			}
			if (state.Revision == initial.Revision) != (stage == "before") || !Equal(state.Records, want) {
				test.Fatal("中断后加密数据与修订号不一致")
			}
			updated, err := reopened.Replace(test.Context(), state.Revision, Records{})
			if err != nil || updated.Revision == state.Revision || !Equal(updated.Records, Records{}) {
				test.Fatalf("重开后未能继续提交加密数据: %v", err)
			}
		})
	}
}
