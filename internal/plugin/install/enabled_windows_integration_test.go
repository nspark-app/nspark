//go:build windows && integration

package install

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestSetEnabledWindowsCurrentOccupiedReplace 用真实不共享删除的句柄阻止
// current 替换；仅改变内部状态，不授权或执行隔离 fixture 中的入口。
func TestSetEnabledWindowsCurrentOccupiedReplace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enable", enabled: true},
		{name: "disable", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, record := bundleFixture(t, !tc.enabled)
			root := store.rootPath
			pluginPath := filepath.Join(root, record.Manifest.ID)
			currentPath := filepath.Join(pluginPath, currentFilename)
			before := readSetEnabledWindowsFile(t, currentPath)
			snapshot := store.Snapshot()
			versionBefore := snapshotSetEnabledWindowsTree(t, versionDir(root, record))
			release := holdSetEnabledWindowsFile(t, currentPath,
				windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)

			got, err := store.SetEnabled(t.Context(), record, tc.enabled, bundleTestPolicy().Host)
			var commitErr *CommitError
			if !errors.As(err, &commitErr) || commitErr.State != CommitNotCommitted || commitErr.Committed ||
				!reflect.DeepEqual(got, CommitResult{}) {
				t.Fatalf("SetEnabled(occupied current) = %#v, %v; want zero result and not_committed", got, err)
			}
			if errors.Is(err, ErrNeedsRecovery) {
				t.Fatalf("readable occupied current unexpectedly requires recovery: %v", err)
			}
			if !bytes.Equal(readSetEnabledWindowsFile(t, currentPath), before) ||
				!reflect.DeepEqual(store.Snapshot(), snapshot) {
				t.Fatal("failed replace changed current or catalog snapshot")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
			if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, versionDir(root, record)), versionBefore) {
				t.Fatal("failed replace changed version contents")
			}

			// 先检查失败返回的句柄释放，再以同一完整 expected 重试。
			release()
			assertSetEnabledWindowsExclusiveHandles(t, root, record)
			got, err = store.SetEnabled(t.Context(), record, tc.enabled, bundleTestPolicy().Host)
			want := record.Clone()
			want.Enabled = tc.enabled
			if err != nil || !got.Committed || !reflect.DeepEqual(got.Record, want) {
				t.Fatalf("SetEnabled(after release) = %#v, %v; want committed target record", got, err)
			}
			if !reflect.DeepEqual(readCurrentRecord(t, root, record.Manifest.ID), want) ||
				!reflect.DeepEqual(store.Snapshot(), []catalog.Record{want}) {
				t.Fatal("successful retry did not publish the exact target record")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
			if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, versionDir(root, record)), versionBefore) {
				t.Fatal("successful retry changed version contents")
			}
			assertSetEnabledWindowsExclusiveHandles(t, root, record)
		})
	}
}

// TestSetEnabledWindowsCurrentExclusive 验证 current 连读取也不允许时，
// 返回零结果且不写元数据或留下状态临时文件。
func TestSetEnabledWindowsCurrentExclusive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enable", enabled: true},
		{name: "disable", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, record := bundleFixture(t, !tc.enabled)
			root := store.rootPath
			pluginPath := filepath.Join(root, record.Manifest.ID)
			before := snapshotSetEnabledWindowsTree(t, pluginPath)
			snapshot := store.Snapshot()
			release := holdSetEnabledWindowsFile(t, filepath.Join(pluginPath, currentFilename), 0)

			got, err := store.SetEnabled(t.Context(), record, tc.enabled, bundleTestPolicy().Host)
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !reflect.DeepEqual(got, CommitResult{}) {
				t.Fatalf("SetEnabled(exclusive current) = %#v, %v; want zero result and sharing violation", got, err)
			}
			if !reflect.DeepEqual(store.Snapshot(), snapshot) {
				t.Fatal("unreadable current changed catalog snapshot")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
			release()
			if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, pluginPath), before) {
				t.Fatal("unreadable current changed the installed file tree")
			}
			assertSetEnabledWindowsExclusiveHandles(t, root, record)
		})
	}
}

// TestSetEnabledWindowsRejectsJunctionSegments 的 junction 目标仍在本测试根内，
// 排除只拦截越界链接的假阳性；禁用也不能绕过安装目录身份检查。
func TestSetEnabledWindowsRejectsJunctionSegments(t *testing.T) {
	for _, tc := range []struct {
		name         string
		path         func(catalog.Record) string
		checkDisable bool
	}{
		{name: "plugin directory", path: func(r catalog.Record) string { return r.Manifest.ID }, checkDisable: true},
		{name: "versions directory", path: func(r catalog.Record) string { return r.Manifest.ID + "/versions" }, checkDisable: true},
		{name: "version directory", path: func(r catalog.Record) string { return r.Directory }, checkDisable: true},
		{name: "entry parent", path: func(r catalog.Record) string { return r.Directory + "/ui" }},
		{name: "icon parent", path: func(r catalog.Record) string { return r.Directory + "/assets" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			store, record, _ := windowsBundleFixture(t, root)
			pluginPath := filepath.Join(root, record.Manifest.ID)
			currentPath := filepath.Join(pluginPath, currentFilename)
			currentBefore := readSetEnabledWindowsFile(t, currentPath)
			snapshot := store.Snapshot()
			link := filepath.Join(root, filepath.FromSlash(tc.path(record)))
			target := filepath.Join(root, "junction-target")
			moveSetEnabledWindowsFixture(t, root, link, target)
			createIconJunction(t, root, link, target)
			if err := os.WriteFile(filepath.Join(target, "sentinel.txt"),
				[]byte("SetEnabled must not modify the junction target"), 0o644); err != nil {
				t.Fatal(err)
			}
			targetBefore := snapshotSetEnabledWindowsTree(t, target)
			if tc.name == "plugin directory" {
				currentPath = filepath.Join(target, currentFilename)
			}

			for _, action := range []struct {
				name    string
				enabled bool
			}{
				{name: "enable", enabled: true},
				{name: "disable", enabled: false},
			} {
				if !action.enabled && !tc.checkDisable {
					continue // 禁用允许版本内容损坏，资源父目录不属于禁用复核范围。
				}
				t.Run(action.name, func(t *testing.T) {
					// 同值启用也必须完整复核，不能把 enabled=true 当成授权凭证。
					got, err := store.SetEnabled(t.Context(), record, action.enabled, windowsBundleReadPolicy().Host)
					if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, CommitResult{}) {
						t.Fatalf("SetEnabled(junction) = %#v, %v; want zero result and unsafe metadata", got, err)
					}
					if !bytes.Equal(readSetEnabledWindowsFile(t, currentPath), currentBefore) ||
						!reflect.DeepEqual(store.Snapshot(), snapshot) {
						t.Fatal("rejected junction changed current or catalog snapshot")
					}
					if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, target), targetBefore) {
						t.Fatal("rejected junction changed its target tree")
					}
					assertSetEnabledWindowsNoTemp(t, pluginPath)
				})
			}
		})
	}
}

// TestSetEnabledWindowsRejectsRootAncestorJunction 覆盖 OpenStore 接受叶目录
// 但祖先含 junction 的路径；测试不自动重建或修复该安装根。
func TestSetEnabledWindowsRejectsRootAncestorJunction(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "junction-target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "data")
	createIconJunction(t, base, link, target)
	root := filepath.Join(link, "plugins")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	store, record, _ := windowsBundleFixture(t, root)
	physicalRoot := filepath.Join(target, "plugins")
	pluginPath := filepath.Join(physicalRoot, record.Manifest.ID)
	before := snapshotSetEnabledWindowsTree(t, pluginPath)
	snapshot := store.Snapshot()

	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enable", enabled: true},
		{name: "disable", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.SetEnabled(t.Context(), record, tc.enabled, windowsBundleReadPolicy().Host)
			if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, CommitResult{}) {
				t.Fatalf("SetEnabled(root ancestor junction) = %#v, %v", got, err)
			}
			if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, pluginPath), before) ||
				!reflect.DeepEqual(store.Snapshot(), snapshot) {
				t.Fatal("rejected root ancestor junction changed its target or catalog snapshot")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
		})
	}
}

// TestSetEnabledWindowsRejectsFileSymlinks 使用真实文件链接；只在系统拒绝
// 创建链接的权限时跳过，不提权，也不以 mock 代替 Windows 实测。
func TestSetEnabledWindowsRejectsFileSymlinks(t *testing.T) {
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

			store, record := bundleFixture(t, false)
			root := store.rootPath
			pluginPath := filepath.Join(root, record.Manifest.ID)
			currentPath := filepath.Join(pluginPath, currentFilename)
			currentBefore := readSetEnabledWindowsFile(t, currentPath)
			snapshot := store.Snapshot()
			link := filepath.Join(root, filepath.FromSlash(tc.path(record)))
			target := filepath.Join(root, "symlink-target")
			targetBefore := readSetEnabledWindowsFile(t, link)
			moveSetEnabledWindowsFixture(t, root, link, target)
			if err := os.Symlink(target, link); err != nil {
				if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Skipf("Windows did not permit test symlink creation: %v", err)
				}
				t.Fatal(err)
			}
			before := snapshotSetEnabledWindowsTree(t, pluginPath)

			got, err := store.SetEnabled(t.Context(), record, true, bundleTestPolicy().Host)
			if !errors.Is(err, ErrUnsafeMetadata) || !reflect.DeepEqual(got, CommitResult{}) {
				t.Fatalf("SetEnabled(file symlink) = %#v, %v; want zero result and unsafe metadata", got, err)
			}
			if !bytes.Equal(readSetEnabledWindowsFile(t, target), targetBefore) ||
				!bytes.Equal(readSetEnabledWindowsFile(t, currentPath), currentBefore) ||
				!reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, pluginPath), before) ||
				!reflect.DeepEqual(store.Snapshot(), snapshot) {
				t.Fatal("rejected symlink changed its target, installed files or catalog snapshot")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
		})
	}
}

// TestSetEnabledWindowsClosesHandles 同时覆盖成功和版本复核失败的清理路径；
// 元数据、入口、图标及版本目录必须在返回后可独占重开。
func TestSetEnabledWindowsClosesHandles(t *testing.T) {
	for _, tc := range []struct {
		name             string
		initialEnabled   bool
		damage           func(*testing.T, *Store, catalog.Record)
		incompatibleHost bool
		occupyIcon       bool
		wantErr          error
	}{
		{name: "enable"},
		{
			name: "disable damaged contents", initialEnabled: true, incompatibleHost: true,
			damage: func(t *testing.T, store *Store, r catalog.Record) {
				root := versionDir(store.rootPath, r)
				writeBundleFixtureFile(t, root, manifest.Filename, []byte("not a manifest"))
				writeBundleFixtureFile(t, root, r.Manifest.Entry, nil)
				writeBundleFixtureFile(t, root, r.Manifest.Icon, nil)
			},
		},
		{
			name: "invalid manifest", wantErr: manifest.ErrInvalidManifest,
			damage: func(t *testing.T, store *Store, r catalog.Record) {
				writeBundleFixtureFile(t, versionDir(store.rootPath, r), manifest.Filename, []byte("{"))
			},
		},
		{
			name: "empty entry", wantErr: ErrInvalidEntry,
			damage: func(t *testing.T, store *Store, r catalog.Record) {
				writeBundleFixtureFile(t, versionDir(store.rootPath, r), r.Manifest.Entry, nil)
			},
		},
		{name: "incompatible host", incompatibleHost: true, wantErr: manifest.ErrIncompatibleHostAPI},
		{name: "occupied icon", occupyIcon: true, wantErr: windows.ERROR_SHARING_VIOLATION},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, record := bundleFixture(t, tc.initialEnabled)
			root := store.rootPath
			pluginPath := filepath.Join(root, record.Manifest.ID)
			currentPath := filepath.Join(pluginPath, currentFilename)
			if tc.damage != nil {
				tc.damage(t, store, record)
			}
			host := bundleTestPolicy().Host
			if tc.incompatibleHost {
				host.APIVersion++
			}
			before := readSetEnabledWindowsFile(t, currentPath)
			snapshot := store.Snapshot()
			versionBefore := snapshotSetEnabledWindowsTree(t, versionDir(root, record))
			release := func() {}
			if tc.occupyIcon {
				release = holdSetEnabledWindowsFile(t,
					filepath.Join(versionDir(root, record), filepath.FromSlash(record.Manifest.Icon)), 0)
			}

			got, err := store.SetEnabled(t.Context(), record, !tc.initialEnabled, host)
			release()
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || !reflect.DeepEqual(got, CommitResult{}) {
					t.Fatalf("SetEnabled() = %#v, %v; want zero result and %v", got, err, tc.wantErr)
				}
				if !bytes.Equal(readSetEnabledWindowsFile(t, currentPath), before) ||
					!reflect.DeepEqual(store.Snapshot(), snapshot) {
					t.Fatal("failed verification changed current or catalog snapshot")
				}
			} else {
				want := record.Clone()
				want.Enabled = !tc.initialEnabled
				if err != nil || !got.Committed || !reflect.DeepEqual(got.Record, want) ||
					!reflect.DeepEqual(readCurrentRecord(t, root, record.Manifest.ID), want) ||
					!reflect.DeepEqual(store.Snapshot(), []catalog.Record{want}) {
					t.Fatalf("SetEnabled() = %#v, %v; want exact committed target record", got, err)
				}
			}
			if !reflect.DeepEqual(snapshotSetEnabledWindowsTree(t, versionDir(root, record)), versionBefore) {
				t.Fatal("SetEnabled changed version contents")
			}
			assertSetEnabledWindowsNoTemp(t, pluginPath)
			assertSetEnabledWindowsExclusiveHandles(t, root, record)
		})
	}
}

// TestSetEnabledWindowsRejectsOversizedSparseEntry 只扩大稀疏入口的逻辑大小，
// 不生成或读取 128 MiB 正文；此边界不是性能或大资源压力测试。
func TestSetEnabledWindowsRejectsOversizedSparseEntry(t *testing.T) {
	t.Parallel()

	store, record := bundleFixture(t, false)
	root := store.rootPath
	pluginPath := filepath.Join(root, record.Manifest.ID)
	currentPath := filepath.Join(pluginPath, currentFilename)
	entryPath := filepath.Join(versionDir(root, record), filepath.FromSlash(record.Manifest.Entry))
	file, err := os.OpenFile(entryPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if file != nil {
			if err := file.Close(); err != nil {
				t.Errorf("close sparse fixture: %v", err)
			}
		}
	})
	var returned uint32
	if err := windows.DeviceIoControl(windows.Handle(file.Fd()), windows.FSCTL_SET_SPARSE,
		nil, 0, nil, 0, &returned, nil); err != nil {
		if errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) ||
			errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skipf("Windows file system did not permit a sparse fixture: %v", err)
		}
		t.Fatal(err)
	}
	var attributes windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &attributes); err != nil {
		t.Fatal(err)
	}
	if attributes.FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE == 0 {
		t.Skip("file system did not set the sparse flag; do not allocate a large fixture")
	}
	if err := file.Truncate(maxBundleReadBytes + 1); err != nil {
		if errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) ||
			errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skipf("Windows file system did not permit sparse truncation: %v", err)
		}
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	file = nil
	before := readSetEnabledWindowsFile(t, currentPath)
	snapshot := store.Snapshot()

	got, err := store.SetEnabled(t.Context(), record, true, bundleTestPolicy().Host)
	if !errors.Is(err, ErrBundleTooLarge) || !reflect.DeepEqual(got, CommitResult{}) {
		t.Fatalf("SetEnabled(oversized sparse entry) = %#v, %v; want zero result and bundle too large", got, err)
	}
	if !bytes.Equal(readSetEnabledWindowsFile(t, currentPath), before) ||
		!reflect.DeepEqual(store.Snapshot(), snapshot) {
		t.Fatal("rejected sparse entry changed current or catalog snapshot")
	}
	info, err := os.Stat(entryPath)
	if err != nil || info.Size() != maxBundleReadBytes+1 {
		t.Fatalf("sparse entry size after rejection = %v, %v", info, err)
	}
	assertSetEnabledWindowsNoTemp(t, pluginPath)
	assertSetEnabledWindowsExclusiveHandles(t, root, record)
}

// moveSetEnabledWindowsFixture 只移动本测试创建的节点，源和目标必须先经
// 绝对路径及同一临时根检查；不用 shell 移动或删除文件。
func moveSetEnabledWindowsFixture(t *testing.T, root, source, target string) {
	t.Helper()

	for _, path := range []string{source, target} {
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsAbs(root) || !filepath.IsAbs(path) || !filepath.IsLocal(rel) || rel == "." {
			t.Fatalf("fixture move path is outside test root: %q", path)
		}
	}
	if _, err := os.Lstat(source); err != nil {
		t.Fatalf("fixture source does not exist: %v", err)
	}
	assertPathMissing(t, target)
	if err := os.Rename(source, target); err != nil {
		t.Fatalf("move test fixture: %v", err)
	}
}

// holdSetEnabledWindowsFile 使用真实 Windows 共享标志，返回幂等释放函数。
// Cleanup 保证断言失败或跳过时也会先释放句柄，再清理 fixture。
func holdSetEnabledWindowsFile(t *testing.T, path string, share uint32) func() {
	t.Helper()

	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, share, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("hold test file %q: %v", path, err)
	}
	release := func() {
		if handle != windows.InvalidHandle {
			if err := windows.CloseHandle(handle); err != nil {
				t.Errorf("close occupied test file %q: %v", path, err)
			}
			handle = windows.InvalidHandle
		}
	}
	t.Cleanup(release)

	return release
}

// assertSetEnabledWindowsExclusiveHandles 不关闭 Store，确保检查的是每次
// SetEnabled 返回时的资源释放，而不是由 Store.Close 掩盖遗漏。
func assertSetEnabledWindowsExclusiveHandles(t *testing.T, root string, record catalog.Record) {
	t.Helper()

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
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil,
			windows.OPEN_EXISTING, flags, 0)
		if err != nil {
			t.Fatalf("exclusive open after SetEnabled(%q): %v", logical, err)
		}
		if err := windows.CloseHandle(handle); err != nil {
			t.Fatalf("close exclusive test handle %q: %v", logical, err)
		}
	}
}

// assertSetEnabledWindowsNoTemp 只检查隔离插件目录，不按模式删除任何证据。
func assertSetEnabledWindowsNoTemp(t *testing.T, pluginPath string) {
	t.Helper()

	entries, err := os.ReadDir(pluginPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), enabledTempPrefix) {
			t.Fatalf("SetEnabled left a state temporary file: %q", entry.Name())
		}
	}
}

func readSetEnabledWindowsFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read test fixture %q: %v", path, err)
	}

	return data
}

// setEnabledWindowsTreeEntry 记录 fixture 的目录/文件形态和普通文件字节，
// 用于证明拒绝或状态更新都不会修改版本及链接目标，不跟随文件符号链接。
type setEnabledWindowsTreeEntry struct {
	mode fs.FileMode
	data []byte
}

func snapshotSetEnabledWindowsTree(t *testing.T, root string) map[string]setEnabledWindowsTreeEntry {
	t.Helper()

	tree := make(map[string]setEnabledWindowsTreeEntry)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		node := setEnabledWindowsTreeEntry{mode: info.Mode()}
		if info.Mode().IsRegular() {
			node.data = readSetEnabledWindowsFile(t, path)
		}
		tree[rel] = node

		return nil
	})
	if err != nil {
		t.Fatalf("snapshot test fixture %q: %v", root, err)
	}

	return tree
}
