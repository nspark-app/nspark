//go:build windows && integration

package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

func windowsResourcePolicy() ResourcePolicy {
	return ResourcePolicy{
		ManifestBytes: 64 << 10,
		ResourceBytes: 1 << 20,
		Host:          windowsBundleReadPolicy().Host,
	}
}

func windowsResourceFixture(t *testing.T, root string) (*Store, catalog.Record, []byte) {
	t.Helper()
	store, record, _ := windowsBundleFixture(t, root)
	data := []byte{0, 0xff, 0xfe, 2, 3}
	writeBundleFixtureFile(t, versionDir(root, record), "media/nested/data.bin", data)
	return store, record, data
}

// TestReadResourceWindowsRejectsJunctionSegments 使用真实 NTFS junction，不 mock 重解析属性。
// 目标仍位于测试目录，证明根内重解析点也被拒绝，且目标字节没有变化。
func TestReadResourceWindowsRejectsJunctionSegments(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(catalog.Record) string
	}{
		{name: "plugin directory", path: func(r catalog.Record) string { return r.Manifest.ID }},
		{name: "versions directory", path: func(r catalog.Record) string { return r.Manifest.ID + "/versions" }},
		{name: "version directory", path: func(r catalog.Record) string { return r.Directory }},
		{name: "resource directory", path: func(r catalog.Record) string { return r.Directory + "/media" }},
		{name: "nested directory", path: func(r catalog.Record) string { return r.Directory + "/media/nested" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			store, record, _ := windowsResourceFixture(t, root)
			link := filepath.Join(root, filepath.FromSlash(tc.path(record)))
			target := filepath.Join(root, "junction-target")
			// 只移动当前测试刚创建的目录，并先验证绝对路径确实位于测试根内。
			rel, err := filepath.Rel(root, link)
			if err != nil || !filepath.IsAbs(link) || !filepath.IsLocal(rel) || rel == "." {
				t.Fatalf("junction path outside fixture: %q", link)
			}
			if err := os.Rename(link, target); err != nil {
				t.Fatal(err)
			}
			createIconJunction(t, root, link, target)
			sentinel := filepath.Join(target, "sentinel.bin")
			wantBytes := []byte{0, 0xfe, 7}
			if err := os.WriteFile(sentinel, wantBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			before := store.Snapshot()
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "media/nested/data.bin", windowsResourcePolicy(),
			)
			assertZeroResource(t, got, err, ErrUnsafeMetadata)
			after, err := os.ReadFile(sentinel)
			if err != nil || !bytes.Equal(after, wantBytes) || !reflect.DeepEqual(store.Snapshot(), before) {
				t.Fatalf("rejected resource read changed target or catalog: %v", err)
			}
		})
	}
}

func TestReadResourceWindowsRejectsRootAncestorJunction(t *testing.T) {
	t.Parallel()
	base, target := t.TempDir(), t.TempDir()
	link := filepath.Join(base, "data")
	createIconJunction(t, base, link, target)
	root := filepath.Join(link, "plugins")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	store, record, _ := windowsResourceFixture(t, root)
	got, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "media/nested/data.bin", windowsResourcePolicy(),
	)
	assertZeroResource(t, got, err, ErrUnsafeMetadata)
}

func TestReadResourceWindowsRejectsFileSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, record, data := windowsResourceFixture(t, root)
	link := filepath.Join(root, filepath.FromSlash(record.Directory), "media", "nested", "data.bin")
	target := filepath.Join(root, "symlink-target.bin")
	rel, err := filepath.Rel(root, link)
	if err != nil || !filepath.IsAbs(link) || !filepath.IsLocal(rel) || rel == "." {
		t.Fatalf("symlink path outside fixture: %q", link)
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
	got, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "media/nested/data.bin", windowsResourcePolicy(),
	)
	assertZeroResource(t, got, err, ErrInvalidResource)
	if !errors.Is(err, ErrUnsafeMetadata) {
		t.Fatalf("symlink resource lost unsafe cause: %v", err)
	}
	after, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(after, data) {
		t.Fatalf("symlink target changed: %v", err)
	}
}

// TestReadResourceWindowsOccupiedAndReleased 用不共享的实际句柄制造失败，随后同一 Store 可重试。
func TestReadResourceWindowsOccupiedAndReleased(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, record, data := windowsResourceFixture(t, root)
	resourcePath := filepath.Join(root, filepath.FromSlash(record.Directory), "media", "nested", "data.bin")
	name, err := windows.UTF16PtrFromString(resourcePath)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(
		name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			if err := windows.CloseHandle(handle); err != nil {
				t.Errorf("close fixture resource: %v", err)
			}
		}
	})
	before := store.Snapshot()
	got, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "media/nested/data.bin", windowsResourcePolicy(),
	)
	assertZeroResource(t, got, err, windows.ERROR_SHARING_VIOLATION)
	if !reflect.DeepEqual(store.Snapshot(), before) {
		t.Fatal("failed resource read changed catalog")
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	handle = windows.InvalidHandle
	got, err = store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "media/nested/data.bin", windowsResourcePolicy(),
	)
	if err != nil || !bytes.Equal(got.Data, data) || !reflect.DeepEqual(got.Record, record) {
		t.Fatalf("resource retry = %+v, %v", got, err)
	}
	// 对成功和失败路径共同验证：本次打开的资源、元数据与版本根没有遗留句柄。
	for _, logical := range []string{
		record.Manifest.ID + "/" + currentFilename,
		record.Directory + "/manifest.json",
		record.Directory + "/" + record.Manifest.Icon,
		record.Directory + "/media/nested/data.bin",
		record.Directory,
	} {
		name, err := windows.UTF16PtrFromString(filepath.Join(root, filepath.FromSlash(logical)))
		if err != nil {
			t.Fatal(err)
		}
		flags := uint32(windows.FILE_ATTRIBUTE_NORMAL)
		if logical == record.Directory {
			flags = windows.FILE_FLAG_BACKUP_SEMANTICS
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, flags, 0)
		if err != nil {
			t.Fatalf("exclusive open after resource read %q: %v", logical, err)
		}
		if err := windows.CloseHandle(h); err != nil {
			t.Fatal(err)
		}
	}
}
