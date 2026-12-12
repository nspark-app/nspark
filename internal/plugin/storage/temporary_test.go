package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

func openTemporaryTestRegistry(test *testing.T) (*Registry, string) {
	test.Helper()
	root := test.TempDir()
	registry, err := Open(root)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if err := registry.Close(); err != nil {
			test.Error(err)
		}
	})
	return registry, root
}

func temporaryTestPlugin(test *testing.T, registry *Registry, id string) *Plugin {
	test.Helper()
	plugin, err := registry.Plugin(id)
	if err != nil {
		test.Fatal(err)
	}
	return plugin
}

func TestTemporaryDirectoriesShareIsolateAndClean(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	first := temporaryTestPlugin(test, registry, "dev.example.first")
	second := temporaryTestPlugin(test, registry, "dev.example.second")
	if err := first.SetItem(test.Context(), "persist", "keep"); err != nil {
		test.Fatal(err)
	}
	paths := make(chan string, 12)
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			directory, err := first.TemporaryDirectory(test.Context())
			if err != nil {
				test.Error(err)
				return
			}
			paths <- directory
		})
	}
	workers.Wait()
	close(paths)
	expected := filepath.Join(root, pluginTemporaryDirname, first.id)
	for path := range paths {
		if path != expected {
			test.Fatal("同插件的并发查询没有共享固定临时目录")
		}
	}
	other, err := second.TemporaryDirectory(test.Context())
	if err != nil || other != filepath.Join(root, pluginTemporaryDirname, second.id) || other == expected {
		test.Fatalf("不同插件临时目录未隔离：%v", err)
	}
	for _, directory := range []string{expected, other} {
		if err := os.WriteFile(filepath.Join(directory, "scratch"), []byte("temporary"), 0o600); err != nil {
			test.Fatal(err)
		}
	}
	if again, err := first.TemporaryDirectory(test.Context()); err != nil || again != expected {
		test.Fatal("再次查询改变了目录")
	}
	if data, err := os.ReadFile(filepath.Join(expected, "scratch")); err != nil || string(data) != "temporary" {
		test.Fatal("同一生命周期的重复查询误删临时数据")
	}
	if err := registry.Close(); err != nil {
		test.Fatal(err)
	}
	for _, directory := range []string{expected, other} {
		if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
			test.Fatal("关闭 Registry 未清理本次临时目录")
		}
	}
	if first.HasTemporaryDirectory() {
		test.Fatal("关闭后仍报告临时目录可用")
	}
	if _, err := first.TemporaryDirectory(test.Context()); !errors.Is(err, ErrClosed) {
		test.Fatal("关闭后的查询未被拒绝")
	}
	reopened, err := Open(root)
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	restored := temporaryTestPlugin(test, reopened, first.id)
	if value, found, err := restored.GetItem(test.Context(), "persist"); err != nil || !found || value != "keep" {
		test.Fatal("临时目录清理影响了持久化数据")
	}
}

func TestTemporaryDirectoryCleansOnlyRequestedResidue(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	unused := filepath.Join(root, pluginTemporaryDirname, "dev.example.unused")
	for _, directory := range []string{filepath.Join(root, pluginTemporaryDirname, plugin.id), unused} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			test.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "old"), []byte("keep unless requested"), 0o600); err != nil {
			test.Fatal(err)
		}
	}
	path, err := plugin.TemporaryDirectory(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
		test.Fatal("首次查询未清理该插件的旧残留")
	}
	if err := registry.RemovePluginTemp(test.Context(), plugin.id); err != nil {
		test.Fatal(err)
	}
	if _, err := plugin.TemporaryDirectory(test.Context()); err != nil {
		test.Fatal("显式清理后不能重新创建临时目录")
	}
	if err := registry.Close(); err != nil {
		test.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(unused, "old")); err != nil {
		test.Fatal("关闭 Registry 扫描清理了未请求的插件残留")
	}
}

func TestTemporaryDirectoryCancellationAndMigration(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := plugin.TemporaryDirectory(ctx); !errors.Is(err, context.Canceled) {
		test.Fatal("已取消查询未被拒绝")
	}
	if _, err := os.Lstat(filepath.Join(root, pluginTemporaryDirname)); !errors.Is(err, os.ErrNotExist) {
		test.Fatal("已取消的首次查询创建了目录")
	}
	migration, err := registry.PrepareMigration(test.Context(), plugin.id)
	if err != nil {
		test.Fatal(err)
	}
	defer migration.Close()
	staged, err := migration.Plugin()
	if err != nil {
		test.Fatal(err)
	}
	if staged.HasTemporaryDirectory() {
		test.Fatal("迁移代次不应访问正常插件临时目录")
	}
	if _, err := staged.TemporaryDirectory(test.Context()); !errors.Is(err, ErrTemporaryUnavailable) {
		test.Fatal("迁移代次的临时目录查询未被拒绝")
	}
}

func TestTemporaryDirectoryRefusesReplacedDirectory(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	path, err := plugin.TemporaryDirectory(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	if path != filepath.Join(root, pluginTemporaryDirname, plugin.id) {
		test.Fatal("临时目录未位于测试根")
	}
	if err := os.Rename(path, filepath.Join(root, "original-temporary")); err != nil {
		test.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		test.Fatal(err)
	}
	marker := filepath.Join(path, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	if _, err := plugin.TemporaryDirectory(test.Context()); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("目录被替换后查询 = %v", err)
	}
	if err := registry.RemovePluginTemp(test.Context(), plugin.id); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("目录被替换后清理 = %v", err)
	}
	if err := registry.Close(); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("目录被替换后关闭 = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		test.Fatal("清理误删了被替换的目录")
	}
}

func TestTemporaryDirectoryRejectsLinkedRoot(test *testing.T) {
	registry, root := openTemporaryTestRegistry(test)
	outside := test.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, pluginTemporaryDirname)); err != nil {
		test.Skipf("当前环境不能创建目录符号链接：%v", err)
	}
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	if _, err := plugin.TemporaryDirectory(test.Context()); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("链接临时根查询 = %v", err)
	}
	if err := registry.RemovePluginTemp(test.Context(), plugin.id); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("链接临时根清理 = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		test.Fatal("拒绝链接根时改动了外部数据")
	}
}

func TestTemporaryDirectoryRejectsOrPreventsReplacedInstallRoot(test *testing.T) {
	workspace := test.TempDir()
	root := filepath.Join(workspace, "install")
	if err := os.Mkdir(root, 0o700); err != nil {
		test.Fatal(err)
	}
	registry, err := Open(root)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { _ = registry.Close() })
	plugin := temporaryTestPlugin(test, registry, "dev.example.first")
	if _, err := plugin.TemporaryDirectory(test.Context()); err != nil {
		test.Fatal(err)
	}
	if err := os.Rename(root, filepath.Join(workspace, "original-install")); err != nil {
		// Windows 的存活 os.Root 句柄可直接阻止更名；只接受明确的共享冲突，不忽略其他错误。
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32)) {
			path, queryErr := plugin.TemporaryDirectory(test.Context())
			if queryErr != nil || path != filepath.Join(root, pluginTemporaryDirname, plugin.id) {
				test.Fatal("系统阻止根目录替换后，原临时目录不可用")
			}
			if err := registry.Close(); err != nil {
				test.Fatal(err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				test.Fatal("系统阻止根目录替换后未正常清理")
			}
			return
		}
		test.Fatal(err)
	}
	replacement := filepath.Join(root, pluginTemporaryDirname, plugin.id)
	if err := os.MkdirAll(replacement, 0o700); err != nil {
		test.Fatal(err)
	}
	marker := filepath.Join(replacement, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	if _, err := plugin.TemporaryDirectory(test.Context()); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("安装根被替换后查询 = %v", err)
	}
	if err := registry.Close(); !errors.Is(err, ErrUnsafeEntry) {
		test.Fatalf("安装根被替换后关闭 = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		test.Fatal("关闭时误删了替换安装根的数据")
	}
}
