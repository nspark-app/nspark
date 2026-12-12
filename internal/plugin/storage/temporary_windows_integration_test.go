//go:build windows && integration

package storage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestTemporaryDirectoryRejectsWindowsJunction 在测试根创建真实 junction；不修改真实插件目录。
func TestTemporaryDirectoryRejectsWindowsJunction(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	outside := test.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	link := filepath.Join(root, pluginTemporaryDirname)
	createTemporaryJunction(test, root, link, outside)
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	if _, err := plugin.TemporaryDirectory(test.Context()); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("junction 临时根查询 = %v", err)
	}
	if err := registry.RemovePluginTemp(test.Context(), plugin.id); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("junction 临时根清理 = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		test.Fatal("junction 目标标记被删除")
	}
}

func TestTemporaryCleanupDoesNotFollowWindowsJunction(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	directory, err := plugin.TemporaryDirectory(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	outside := test.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	createTemporaryJunction(test, root, filepath.Join(directory, "linked"), outside)
	if err := registry.Close(); err != nil {
		test.Fatal(err)
	}
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("关闭后临时目录未清理")
	}
	if _, err := os.Stat(marker); err != nil {
		test.Fatal("递归清理跟随 junction 删除了外部标记")
	}
}

func createTemporaryJunction(test *testing.T, root, link, outside string) {
	test.Helper()
	relative, err := filepath.Rel(root, link)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		test.Fatal("junction 不在测试根内")
	}
	ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
	defer cancel()
	const script = `New-Item -ItemType Junction -Path $env:NSPARK_TEMP_TEST_LINK -Target $env:NSPARK_TEMP_TEST_TARGET -ErrorAction Stop | Out-Null`
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	command.Env = append(os.Environ(), "NSPARK_TEMP_TEST_LINK="+link, "NSPARK_TEMP_TEST_TARGET="+outside)
	if output, err := command.CombinedOutput(); err != nil {
		test.Fatalf("创建测试 junction：%v\n%s", err, output)
	}
	test.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			test.Error(err)
		}
	})
}
