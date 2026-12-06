//go:build windows && integration

package install

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// windowsBundleFixture 只在独立临时目录构造明确启用的安装记录。
// 启用仅用于测试读取门槛，不表示授权；入口故意抛错，测试不会执行它。
func windowsBundleFixture(t *testing.T, root string) (*Store, catalog.Record, string) {
	t.Helper()

	record := storeRecord(t, "1.0.0", storeTestTx, true)
	record.Manifest.Entry = "ui/bundle.js"
	record.Manifest.Capabilities = []string{}
	data, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	// 经正式解析得到规范清单，保持空切片等字段与磁盘比较语义一致。
	record.Manifest, err = manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	writeVersionTree(t, root, record)
	versionPath := filepath.Join(root, filepath.FromSlash(record.Directory))
	if err := os.WriteFile(filepath.Join(versionPath, manifest.Filename), data, 0o644); err != nil {
		t.Fatal(err)
	}
	entryPath := filepath.Join(versionPath, "ui", "bundle.js")
	if err := os.MkdirAll(filepath.Dir(entryPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "throw new Error('read-only loading must not execute this bundle');"
	if err := os.WriteFile(entryPath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCurrentFile(t, root, record)

	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close bundle fixture: %v", err)
		}
	})

	return store, record, source
}

// windowsBundleReadPolicy 为本组测试显式传入小读取上限和空宿主能力集合。
func windowsBundleReadPolicy() BundlePolicy {
	return BundlePolicy{
		ManifestBytes: 64 << 10,
		BundleBytes:   1 << 20,
		Host: manifest.Host{
			APIVersion:   1,
			NSGoVersion:  "0.5.0",
			Capabilities: []string{},
		},
	}
}

// TestReadBundleWindowsRejectsJunctionSegments 用真实 NTFS junction 覆盖安装
// 身份和资源路径。目标仍在同一测试根内，证明不是仅拦截越界链接。
func TestReadBundleWindowsRejectsJunctionSegments(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(catalog.Record) string
	}{
		{name: "plugin directory", path: func(r catalog.Record) string { return r.Manifest.ID }},
		{name: "versions directory", path: func(r catalog.Record) string { return r.Manifest.ID + "/versions" }},
		{name: "version directory", path: func(r catalog.Record) string { return r.Directory }},
		{name: "entry directory", path: func(r catalog.Record) string { return r.Directory + "/ui" }},
		{name: "icon directory", path: func(r catalog.Record) string { return r.Directory + "/assets" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			store, record, _ := windowsBundleFixture(t, root)
			before := store.Snapshot()
			link := filepath.Join(root, filepath.FromSlash(tc.path(record)))
			target := filepath.Join(root, "junction-target")
			// 所有移动都限定为本测试刚创建的绝对路径，不触及用户文件。
			rel, err := filepath.Rel(root, link)
			if err != nil || !filepath.IsAbs(link) || !filepath.IsLocal(rel) || rel == "." {
				t.Fatalf("junction fixture path is outside root: %q", link)
			}
			if err := os.Rename(link, target); err != nil {
				t.Fatal(err)
			}
			createIconJunction(t, root, link, target)
			const sentinelName = "read-only-sentinel.txt"
			const sentinel = "junction target must remain unchanged"
			sentinelPath := filepath.Join(target, sentinelName)
			if err := os.WriteFile(sentinelPath, []byte(sentinel), 0o644); err != nil {
				t.Fatal(err)
			}

			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
			if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle(junction) = %#v, %v; want zero bundle and unsafe metadata", got, err)
			}
			if !reflect.DeepEqual(store.Snapshot(), before) {
				t.Fatal("rejected read changed catalog")
			}
			data, err := os.ReadFile(sentinelPath)
			if err != nil || string(data) != sentinel {
				t.Fatalf("junction target changed: %q, %v", data, err)
			}
		})
	}
}

// TestReadBundleWindowsRejectsRootAncestorJunction 确认 OpenStore 只检查叶目录
// 时接受的祖先 junction 仍不能作为 bundle 读取路径，不自动重建或修复安装根。
func TestReadBundleWindowsRejectsRootAncestorJunction(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(base, "data")
	createIconJunction(t, base, link, target)
	root := filepath.Join(link, "plugins")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	store, record, _ := windowsBundleFixture(t, root)
	currentPath := filepath.Join(target, "plugins", record.Manifest.ID, currentFilename)
	before, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
	if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("ReadBundle(root ancestor junction) = %#v, %v", got, err)
	}
	after, err := os.ReadFile(currentPath)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("rejected read changed current: %v", err)
	}
}

// TestReadBundleWindowsRejectsFileSymlinks 验证四类最终文件的链接拒绝；系统
// 未授予符号链接创建权限时明确跳过，不以 headless mock 替代实测。
func TestReadBundleWindowsRejectsFileSymlinks(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(catalog.Record) string
	}{
		{name: "current", path: func(r catalog.Record) string { return r.Manifest.ID + "/" + currentFilename }},
		{name: "manifest", path: func(r catalog.Record) string { return r.Directory + "/" + manifest.Filename }},
		{name: "entry", path: func(r catalog.Record) string { return r.Directory + "/" + r.Manifest.Entry }},
		{name: "icon", path: func(r catalog.Record) string { return r.Directory + "/" + r.Manifest.Icon }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			store, record, _ := windowsBundleFixture(t, root)
			link := filepath.Join(root, filepath.FromSlash(tc.path(record)))
			target := filepath.Join(root, "symlink-target")
			before, err := os.ReadFile(link)
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(root, link)
			if err != nil || !filepath.IsAbs(link) || !filepath.IsLocal(rel) || rel == "." {
				t.Fatalf("symlink fixture path is outside root: %q", link)
			}
			if err := os.Rename(link, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Skipf("Windows did not permit test symlink creation: %v", err)
				}
				t.Fatal(err)
			}

			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
			if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle(file symlink) = %#v, %v", got, err)
			}
			after, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(after, before) {
				t.Fatalf("rejected read changed symlink target: %v", err)
			}
		})
	}
}

// TestReadBundleWindowsOccupiedEntry 用真实不共享句柄制造入口读取失败。
// 解除占用后同一 Store 可以重试，不改变 current，也不执行入口内容。
func TestReadBundleWindowsOccupiedEntry(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, record, source := windowsBundleFixture(t, root)
	entryPath := filepath.Join(root, filepath.FromSlash(record.Directory), filepath.FromSlash(record.Manifest.Entry))
	name, err := windows.UTF16PtrFromString(entryPath)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			if err := windows.CloseHandle(handle); err != nil {
				t.Errorf("close occupied entry: %v", err)
			}
		}
	})
	before := store.Snapshot()

	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("ReadBundle(occupied entry) = %#v, %v", got, err)
	}
	if !reflect.DeepEqual(store.Snapshot(), before) {
		t.Fatal("failed read changed catalog")
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	handle = windows.InvalidHandle

	got, err = store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
	if err != nil || got.Source != source || !reflect.DeepEqual(got.Record, record) {
		t.Fatalf("ReadBundle(after release) = %#v, %v", got, err)
	}
}

// TestReadBundleWindowsClosesReadHandles 验证成功返回后元数据、入口、图标和
// 版本目录可独占打开，不遗留阻碍重开的文件句柄；不覆盖 Close 故障注入。
func TestReadBundleWindowsClosesReadHandles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, record, source := windowsBundleFixture(t, root)
	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, windowsBundleReadPolicy())
	if err != nil || got.Source != source {
		t.Fatalf("ReadBundle() = %#v, %v", got, err)
	}

	for _, logical := range []string{
		record.Manifest.ID + "/" + currentFilename,
		record.Directory + "/" + manifest.Filename,
		record.Directory + "/" + record.Manifest.Entry,
		record.Directory + "/" + record.Manifest.Icon,
		record.Directory,
	} {
		path := filepath.Join(root, filepath.FromSlash(logical))
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		flags := uint32(windows.FILE_ATTRIBUTE_NORMAL)
		if logical == record.Directory {
			flags = windows.FILE_FLAG_BACKUP_SEMANTICS
		}
		handle, err := windows.CreateFile(
			name,
			windows.GENERIC_READ,
			0,
			nil,
			windows.OPEN_EXISTING,
			flags,
			0,
		)
		if err != nil {
			t.Fatalf("exclusive open after ReadBundle(%q): %v", logical, err)
		}
		if err := windows.CloseHandle(handle); err != nil {
			t.Fatal(err)
		}
	}
}
