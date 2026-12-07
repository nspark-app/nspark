package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// assertEnabledRecord 同时检查磁盘与内存的完整记录，不只检查状态位。
func assertEnabledRecord(t *testing.T, store *Store, want catalog.Record) {
	t.Helper()
	got, ok := store.Lookup(want.Manifest.ID)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("Lookup() = %+v, %v; want %+v", got, ok, want)
	}
	if got := readCurrentRecord(t, store.rootPath, want.Manifest.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("disk current = %+v; want %+v", got, want)
	}
}

// assertEnabledError 验证零结果和公开提交状态，不把 false 误作完整回滚。
func assertEnabledError(t *testing.T, result CommitResult, err, want error, state CommitState) {
	t.Helper()
	if !errors.Is(err, want) || !reflect.DeepEqual(result, CommitResult{}) {
		t.Fatalf("SetEnabled() = %+v, %v; want zero result and %v", result, err, want)
	}
	if state != "" {
		commitErr, ok := errors.AsType[*CommitError](err)
		if !ok || commitErr.State != state || commitErr.Committed {
			t.Fatalf("CommitError = %+v; want %s, not published", commitErr, state)
		}
	}
}

// enabledTempPaths 只用于断言临时证据，绝不据此删除文件。
func enabledTempPaths(t *testing.T, store *Store, id string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(store.rootPath, id))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), enabledTempPrefix) {
			paths = append(paths, filepath.Join(store.rootPath, id, entry.Name()))
		}
	}
	return paths
}

func TestSetEnabledPersistsOnlyStateAndReturnsCopies(t *testing.T) {
	t.Parallel()
	store, original := bundleFixture(t, false)
	root := store.rootPath
	// 另一插件的记录不能被状态快照发布覆盖。
	other := original.Clone()
	other.Manifest.ID = "dev.example.other"
	var err error
	other.Directory, err = catalog.VersionDirectory(other.Manifest.ID, other.Manifest.Version, other.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	writeVersionTree(t, root, other)
	writeBundleFixtureManifest(t, root, other)
	writeCurrentFile(t, root, other)
	if err := store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	const sentinel = "persistent data must stay unchanged"
	dataPath := filepath.Join(root, "plugin-data.txt")
	if err := os.WriteFile(dataPath, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := store.SetEnabled(nil, original, true, testPolicy().Host)
	target := original.Clone()
	target.Enabled = true
	if err != nil || !got.Committed || !reflect.DeepEqual(got.Record, target) {
		t.Fatalf("enable = %+v, %v", got, err)
	}
	assertEnabledRecord(t, store, target)
	assertEnabledRecord(t, store, other)
	// 返回值与 expected、Catalog 互不共享清单切片。
	got.Record.Manifest.Capabilities[0] = "changed"
	assertEnabledRecord(t, store, target)
	if original.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatal("expected shares returned manifest")
	}
	if data, err := os.ReadFile(filepath.Join(versionDir(root, target), target.Manifest.Entry)); err != nil || string(data) != bundleTestSource {
		t.Fatalf("bundle modified = %q, %v", data, err)
	}
	if data, err := os.ReadFile(dataPath); err != nil || string(data) != sentinel {
		t.Fatalf("data modified = %q, %v", data, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close reopened Store: %v", err)
		}
	})
	assertEnabledRecord(t, store, target)

	disabled, err := store.SetEnabled(t.Context(), target, false, manifest.Host{})
	if err != nil || !disabled.Committed || !reflect.DeepEqual(disabled.Record, original) {
		t.Fatalf("disable = %+v, %v", disabled, err)
	}
	assertEnabledRecord(t, store, original)
	assertEnabledRecord(t, store, other)
	if paths := enabledTempPaths(t, store, original.Manifest.ID); len(paths) != 0 {
		t.Fatalf("unexpected temp files: %v", paths)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, root)
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	assertEnabledRecord(t, reopened, original)
}

func TestSetEnabledSameValueDoesNotWrite(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, enabled)
			before, err := os.ReadFile(filepath.Join(store.rootPath, record.Manifest.ID, currentFilename))
			if err != nil {
				t.Fatal(err)
			}
			// 所有写边界都失败，同值请求仍应完成对应的只读复核。
			store.ops.createFile = func(*os.Root, string, []byte) (bool, error) {
				t.Error("same-value request created a file")
				return false, errInjected
			}
			store.ops.replace = func(*os.Root, string, string) error {
				t.Error("same-value request replaced current")
				return errInjected
			}
			store.ops.remove = func(*os.Root, string) error {
				t.Error("same-value request removed a file")
				return errInjected
			}
			got, err := store.SetEnabled(t.Context(), record, enabled, testPolicy().Host)
			if err != nil || got.Committed || !reflect.DeepEqual(got.Record, record) {
				t.Fatalf("same value = %+v, %v", got, err)
			}
			got.Record.Manifest.Capabilities[0] = "changed"
			assertEnabledRecord(t, store, record)
			after, err := os.ReadFile(filepath.Join(store.rootPath, record.Manifest.ID, currentFilename))
			if err != nil || !slices.Equal(before, after) {
				t.Fatalf("same-value request changed bytes: %v", err)
			}
		})
	}
}

func TestSetEnabledUpdatePreservesStateAndRejectsOldVersion(t *testing.T) {
	t.Parallel()
	store, original := bundleFixture(t, false)
	enabled, err := store.SetEnabled(t.Context(), original, true, testPolicy().Host)
	if err != nil {
		t.Fatal(err)
	}
	update := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, t.TempDir(), "update.nspark", "2.0.0")), original.TransactionID)
	if !update.Record.Enabled {
		t.Fatal("update did not preserve enabled state")
	}
	got, err := store.SetEnabled(t.Context(), enabled.Record, false, testPolicy().Host)
	assertEnabledError(t, got, err, ErrTransactionConflict, "")
	assertEnabledRecord(t, store, update.Record)
	if _, err := os.Stat(versionDir(store.rootPath, original)); err != nil {
		t.Fatalf("old version removed: %v", err)
	}
}

func TestSetEnabledValidatesExpectedAndFullRecords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*catalog.Record)
		want   error
	}{
		{name: "invalid format", change: func(r *catalog.Record) { r.FormatVersion++ }, want: catalog.ErrUnsupportedFormatVersion},
		{name: "invalid directory", change: func(r *catalog.Record) { r.Directory = "../outside" }, want: catalog.ErrInvalidDirectory},
		{name: "invalid manifest", change: func(r *catalog.Record) { r.Manifest.Entry = "../bundle.js" }, want: manifest.ErrInvalidPath},
		{name: "missing plugin", change: func(r *catalog.Record) {
			r.Manifest.ID = "dev.example.missing"
			r.Directory, _ = catalog.VersionDirectory(r.Manifest.ID, r.Manifest.Version, r.TransactionID)
		}, want: ErrPluginNotInstalled},
		{name: "different state same transaction", change: func(r *catalog.Record) { r.Enabled = true }, want: ErrTransactionConflict},
		{name: "different source same transaction", change: func(r *catalog.Record) { r.Source.Name = "other.nspark" }, want: ErrTransactionConflict},
		{name: "different manifest same transaction", change: func(r *catalog.Record) { r.Manifest.Name = "other" }, want: ErrTransactionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			expected := record.Clone()
			tc.change(&expected)
			got, err := store.SetEnabled(t.Context(), expected, true, testPolicy().Host)
			assertEnabledError(t, got, err, tc.want, "")
			assertEnabledRecord(t, store, record)
		})
	}
}

func TestSetEnabledRejectsChangedDiskAndSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*catalog.Record)
	}{
		{name: "state", change: func(r *catalog.Record) { r.Enabled = true }},
		{name: "source", change: func(r *catalog.Record) { r.Source.Name = "changed.nspark" }},
		{name: "manifest", change: func(r *catalog.Record) { r.Manifest.Name = "Changed" }},
		{name: "transaction", change: func(r *catalog.Record) {
			r.TransactionID = storeTestTxAlt
			r.Directory, _ = catalog.VersionDirectory(r.Manifest.ID, r.Manifest.Version, r.TransactionID)
		}},
	} {
		for _, disk := range []bool{false, true} {
			where := map[bool]string{false: "snapshot", true: "disk"}[disk]
			t.Run(where+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				store, record := bundleFixture(t, false)
				changed := record.Clone()
				tc.change(&changed)
				if disk {
					writeCurrentFile(t, store.rootPath, changed)
				} else if err := store.catalog.Replace([]catalog.Record{changed}); err != nil {
					t.Fatal(err)
				}
				got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
				assertEnabledError(t, got, err, ErrTransactionConflict, "")
				wantDisk, wantSnapshot := record, changed
				if disk {
					wantDisk, wantSnapshot = changed, record
				}
				if got := readCurrentRecord(t, store.rootPath, record.Manifest.ID); !reflect.DeepEqual(got, wantDisk) {
					t.Fatal("conflict overwrote disk current")
				}
				if got, _ := store.Lookup(record.Manifest.ID); !reflect.DeepEqual(got, wantSnapshot) {
					t.Fatal("conflict overwrote catalog")
				}
			})
		}
	}
}

func TestSetEnabledRechecksCurrentBeforePublish(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	changed := record.Clone()
	changed.Source.Name = "changed-after-temp.nspark"
	create := store.ops.createFile
	store.ops.createFile = func(root *os.Root, logical string, data []byte) (bool, error) {
		created, err := create(root, logical, data)
		if err == nil {
			writeCurrentFile(t, store.rootPath, changed)
		}
		return created, err
	}
	got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
	assertEnabledError(t, got, err, ErrTransactionConflict, CommitNotCommitted)
	if got := readCurrentRecord(t, store.rootPath, record.Manifest.ID); !reflect.DeepEqual(got, changed) {
		t.Fatal("changed current was overwritten")
	}
	if got, _ := store.Lookup(record.Manifest.ID); !reflect.DeepEqual(got, record) {
		t.Fatal("conflict published a snapshot")
	}
	if paths := enabledTempPaths(t, store, record.Manifest.ID); len(paths) != 0 {
		t.Fatalf("prepublish conflict leaked temp files: %v", paths)
	}
}

func TestSetEnabledRevalidatesActualVersionAndHost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Store, catalog.Record, *manifest.Host)
		want   error
	}{
		{name: "changed manifest", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			r.Manifest.Name = "Changed"
			writeBundleFixtureManifest(t, s.rootPath, r)
		}, want: ErrManifestMismatch},
		{name: "invalid manifest", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			writeBundleFixtureFile(t, versionDir(s.rootPath, r), manifest.Filename, []byte("{broken"))
		}, want: manifest.ErrInvalidManifest},
		{name: "oversized manifest", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			writeBundleFixtureFile(t, versionDir(s.rootPath, r), manifest.Filename, []byte(strings.Repeat(" ", maxMetadataFileBytes+1)))
		}, want: ErrManifestTooLarge},
		{name: "missing manifest", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			renameEnabledFixtureFile(t, s, r.Directory+"/"+manifest.Filename)
		}, want: ErrMissingManifest},
		{name: "missing entry", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			renameEnabledFixtureFile(t, s, r.Directory+"/"+r.Manifest.Entry)
		}, want: ErrMissingEntry},
		{name: "empty entry", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			writeBundleFixtureFile(t, versionDir(s.rootPath, r), r.Manifest.Entry, nil)
		}, want: ErrInvalidEntry},
		{name: "directory entry", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			renameEnabledFixtureFile(t, s, r.Directory+"/"+r.Manifest.Entry)
			if err := os.Mkdir(filepath.Join(versionDir(s.rootPath, r), r.Manifest.Entry), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: ErrInvalidEntry},
		{name: "missing icon", change: func(t *testing.T, s *Store, r catalog.Record, _ *manifest.Host) {
			renameEnabledFixtureFile(t, s, r.Directory+"/"+r.Manifest.Icon)
		}, want: ErrMissingIcon},
		{name: "host api unset", change: func(_ *testing.T, _ *Store, _ catalog.Record, h *manifest.Host) {
			h.APIVersion = 0
		}, want: manifest.ErrIncompatibleHostAPI},
		{name: "host api mismatch", change: func(_ *testing.T, _ *Store, _ catalog.Record, h *manifest.Host) {
			h.APIVersion++
		}, want: manifest.ErrIncompatibleHostAPI},
		{name: "runtime mismatch", change: func(_ *testing.T, _ *Store, _ catalog.Record, h *manifest.Host) {
			h.NSGoVersion = "0.5.1"
		}, want: manifest.ErrIncompatibleNSGo},
		{name: "unsupported capability", change: func(_ *testing.T, _ *Store, _ catalog.Record, h *manifest.Host) {
			h.Capabilities = nil
		}, want: manifest.ErrUnsupportedCapability},
	} {
		// 同值启用也必须复核，不能因状态已经为 true 而跳过内容检查。
		for _, currentEnabled := range []bool{false, true} {
			name := map[bool]string{false: "enable", true: "same_value"}[currentEnabled]
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				store, record := bundleFixture(t, currentEnabled)
				host := testPolicy().Host
				tc.change(t, store, record, &host)
				got, err := store.SetEnabled(t.Context(), record, true, host)
				assertEnabledError(t, got, err, tc.want, "")
				assertEnabledRecord(t, store, record)
				if paths := enabledTempPaths(t, store, record.Manifest.ID); len(paths) != 0 {
					t.Fatalf("revalidation failure created temp: %v", paths)
				}
			})
		}
	}
}

// renameEnabledFixtureFile 只移动隔离根内已存在的已知文件，用于模拟缺失而保留证据。
func renameEnabledFixtureFile(t *testing.T, store *Store, logical string) {
	t.Helper()
	path := filepath.Join(store.rootPath, filepath.FromSlash(logical))
	rel, err := filepath.Rel(store.rootPath, path)
	if err != nil || !filepath.IsAbs(path) || !filepath.IsLocal(rel) || rel == "." {
		t.Fatalf("test fixture is outside root: %q", path)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("test fixture must be an existing regular file: %q, %v", path, err)
	}
	if err := os.Rename(path, path+".backup"); err != nil {
		t.Fatal(err)
	}
}

func TestSetEnabledDisableDamagedVersionWithoutReadingContent(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	// Store 已打开后内容损坏仍可停用，但不改变既有重开/恢复的完整版本复核。
	writeBundleFixtureFile(t, versionDir(store.rootPath, record), manifest.Filename, []byte("{broken"))
	renameEnabledFixtureFile(t, store, record.Directory+"/"+record.Manifest.Entry)
	renameEnabledFixtureFile(t, store, record.Directory+"/"+record.Manifest.Icon)
	got, err := store.SetEnabled(t.Context(), record, false, manifest.Host{})
	target := record.Clone()
	target.Enabled = false
	if err != nil || !got.Committed || !reflect.DeepEqual(got.Record, target) {
		t.Fatalf("disable damaged version = %+v, %v", got, err)
	}
	assertEnabledRecord(t, store, target)
	got, err = store.SetEnabled(t.Context(), target, false, manifest.Host{})
	if err != nil || got.Committed || !reflect.DeepEqual(got.Record, target) {
		t.Fatalf("same-value disable damaged version = %+v, %v", got, err)
	}
	_, err = store.ReadBundle(t.Context(), target.Manifest.ID, target.TransactionID, bundleTestPolicy())
	if !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("ReadBundle(disabled) = %v", err)
	}
	_, err = store.ReadResource(t.Context(), target.Manifest.ID, target.TransactionID, "data.bin", resourceTestPolicy())
	if !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("ReadResource(disabled) = %v", err)
	}
	got, err = store.SetEnabled(t.Context(), target, true, testPolicy().Host)
	assertEnabledError(t, got, err, manifest.ErrInvalidManifest, "")
	if err := store.Recover(t.Context()); !errors.Is(err, ErrRecovery) {
		t.Fatalf("Recover(damaged version) = %v; must retain full version revalidation", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := OpenStore(t.Context(), store.rootPath); !errors.Is(err, ErrRecovery) {
		if reopened != nil {
			t.Cleanup(func() {
				if closeErr := reopened.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			})
		}
		t.Fatalf("OpenStore(damaged disabled version) = %v", err)
	}
}

func TestSetEnabledEmptyOptionalIconDoesNotDecode(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Icon, nil)
	got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
	if err != nil || !got.Committed {
		t.Fatalf("empty regular icon = %+v, %v", got, err)
	}
}

func TestSetEnabledCreateFailuresDoNotDeleteForeignFiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		created  bool
		contents string
	}{
		{name: "create rejected", created: false},
		{name: "collision", created: false, contents: "foreign evidence"},
		{name: "partial write", created: true, contents: "{partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			var tempLogical string
			store.ops.createFile = func(root *os.Root, logical string, _ []byte) (bool, error) {
				tempLogical = logical
				if tc.contents != "" {
					if err := writeMetadataFile(root, logical, []byte(tc.contents)); err != nil {
						t.Fatal(err)
					}
				}
				return tc.created, errInjected
			}
			got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
			assertEnabledError(t, got, err, errInjected, CommitNotCommitted)
			assertEnabledRecord(t, store, record)
			path := filepath.Join(store.rootPath, filepath.FromSlash(tempLogical))
			if !tc.created && tc.contents != "" {
				if data, err := os.ReadFile(path); err != nil || string(data) != tc.contents {
					t.Fatalf("foreign collision file changed = %q, %v", data, err)
				}
			} else {
				assertPathMissing(t, path)
			}
		})
	}
}

func TestSetEnabledReplaceOutcomesIgnoreCallerCancellation(t *testing.T) {
	for _, outcome := range []string{"old", "target", "different record", "corrupt", "missing"} {
		for _, canceled := range []bool{false, true} {
			name := map[bool]string{false: "active", true: "canceled"}[canceled]
			t.Run(name+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				store, record := bundleFixture(t, false)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				target := record.Clone()
				target.Enabled = true
				replace := store.ops.replace
				store.ops.replace = func(root *os.Root, temp, current string) error {
					switch outcome {
					case "target":
						if err := replace(root, temp, current); err != nil {
							t.Fatal(err)
						}
					case "different record":
						changed := target.Clone()
						changed.Source.Name = "unknown.nspark"
						writeCurrentFile(t, store.rootPath, changed)
					case "corrupt":
						if err := os.WriteFile(filepath.Join(store.rootPath, record.Manifest.ID, currentFilename), []byte("{broken"), 0o644); err != nil {
							t.Fatal(err)
						}
					case "missing":
						renameEnabledFixtureFile(t, store, current)
					}
					if canceled {
						cancel()
					}
					return errInjected
				}
				got, err := store.SetEnabled(ctx, record, true, testPolicy().Host)
				if !errors.Is(err, errInjected) {
					t.Fatalf("replace outcome error = %v", err)
				}
				switch outcome {
				case "old":
					assertEnabledError(t, got, err, errInjected, CommitNotCommitted)
					assertEnabledRecord(t, store, record)
					if err := store.checkWritable(); err != nil {
						t.Fatal(err)
					}
				case "target":
					commitErr, ok := errors.AsType[*CommitError](err)
					if !ok || commitErr.State != CommitPublished || !commitErr.Committed || !got.Committed || !reflect.DeepEqual(got.Record, target) {
						t.Fatalf("published outcome = %+v, %v", got, err)
					}
					assertEnabledRecord(t, store, target)
				default:
					assertEnabledError(t, got, err, ErrUncertainCommit, CommitUncertain)
					if err := store.checkWritable(); !errors.Is(err, ErrNeedsRecovery) {
						t.Fatalf("uncertain Store remained writable: %v", err)
					}
					if got, _ := store.Lookup(record.Manifest.ID); !reflect.DeepEqual(got, record) {
						t.Fatal("uncertain outcome changed last-good snapshot")
					}
					paths := enabledTempPaths(t, store, record.Manifest.ID)
					if len(paths) != 1 {
						t.Fatalf("uncertain outcome did not retain temp: %v", paths)
					}
					// 修复 current 后复用 Recover；残留文件不是恢复删除指令。
					writeCurrentFile(t, store.rootPath, record)
					if err := store.Recover(t.Context()); err != nil {
						t.Fatal(err)
					}
					assertEnabledRecord(t, store, record)
					if _, err := os.Stat(paths[0]); err != nil {
						t.Fatalf("Recover removed unknown state temp: %v", err)
					}
				}
			})
		}
	}
}

func TestSetEnabledCleanupFailuresPreserveCommitStateAndEvidence(t *testing.T) {
	for _, published := range []bool{false, true} {
		name := map[bool]string{false: "before_publish", true: "after_publish"}[published]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			create := store.ops.createFile
			var tempLogical string
			store.ops.createFile = func(root *os.Root, logical string, data []byte) (bool, error) {
				tempLogical = logical
				created, err := create(root, logical, data)
				if !published && err == nil {
					err = errInjected
				}
				return created, err
			}
			remove := store.ops.remove
			store.ops.remove = func(*os.Root, string) error { return errInjected }
			got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
			want := record.Clone()
			want.Enabled = published
			if published {
				state, ok := errors.AsType[*CommitError](err)
				if !errors.Is(err, errInjected) || !ok || state.State != CommitPublished || !state.Committed || !got.Committed || !reflect.DeepEqual(got.Record, want) {
					t.Fatalf("published cleanup error = %+v, %v", got, err)
				}
			} else {
				assertEnabledError(t, got, err, ErrNeedsRecovery, CommitNotCommitted)
			}
			assertEnabledRecord(t, store, want)
			if err := store.checkWritable(); !errors.Is(err, ErrNeedsRecovery) {
				t.Fatalf("cleanup failure did not block writes: %v", err)
			}
			store.ops.remove = remove
			if err := store.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertEnabledRecord(t, store, want)
			if !published {
				if _, err := os.Stat(filepath.Join(store.rootPath, filepath.FromSlash(tempLogical))); err != nil {
					t.Fatalf("Recover deleted unbound state evidence: %v", err)
				}
			}
			if err := store.checkWritable(); err != nil {
				t.Fatalf("healthy current was not recovered: %v", err)
			}
		})
	}
}

func TestSetEnabledCancellation(t *testing.T) {
	for _, phase := range []string{"before_start", "waiting_token", "after_temp", "after_replace"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch phase {
			case "before_start":
				cancel()
			case "waiting_token":
				release, err := store.acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				// 令牌仍被持有时从另一 goroutine 取消，不依赖 sleep 或轮询。
				go cancel()
			case "after_temp":
				create := store.ops.createFile
				store.ops.createFile = func(root *os.Root, logical string, data []byte) (bool, error) {
					created, err := create(root, logical, data)
					cancel()
					return created, err
				}
			case "after_replace":
				replace := store.ops.replace
				store.ops.replace = func(root *os.Root, temp, current string) error {
					err := replace(root, temp, current)
					cancel()
					return err
				}
			}
			got, err := store.SetEnabled(ctx, record, true, testPolicy().Host)
			if phase == "after_replace" {
				target := record.Clone()
				target.Enabled = true
				if err != nil || !got.Committed || !reflect.DeepEqual(got.Record, target) {
					t.Fatalf("postpublish cancellation hid commit = %+v, %v", got, err)
				}
				assertEnabledRecord(t, store, target)
			} else {
				assertEnabledError(t, got, err, context.Canceled, "")
				assertEnabledRecord(t, store, record)
			}
			if paths := enabledTempPaths(t, store, record.Manifest.ID); len(paths) != 0 {
				t.Fatalf("canceled call leaked temp = %v", paths)
			}
		})
	}
}

func TestSetEnabledConcurrentCompareAndSwap(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	const requests = 8
	results := make(chan CommitResult, requests)
	errs := make(chan error, requests)
	var workers sync.WaitGroup
	for range requests {
		workers.Go(func() {
			result, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
			results <- result
			errs <- err
		})
	}
	workers.Wait()
	close(results)
	close(errs)
	committed, conflicts := 0, 0
	for result := range results {
		if result.Committed {
			committed++
		}
	}
	for err := range errs {
		if errors.Is(err, ErrTransactionConflict) {
			conflicts++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if committed != 1 || conflicts != requests-1 {
		t.Fatalf("commits = %d, conflicts = %d", committed, conflicts)
	}
	target := record.Clone()
	target.Enabled = true
	assertEnabledRecord(t, store, target)
}

func TestSetEnabledClosedAndRecoveryStates(t *testing.T) {
	for _, name := range []string{"nil", "zero", "closed", "needs_recovery"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			want := ErrStoreClosed
			switch name {
			case "nil":
				store = nil
			case "zero":
				store = &Store{}
			case "closed":
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
			case "needs_recovery":
				store.markNeedsRecovery()
				want = ErrNeedsRecovery
			}
			got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
			assertEnabledError(t, got, err, want, "")
		})
	}
}

func TestSetEnabledRecoverPreservesUnboundStateTemps(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	for name, contents := range map[string]string{
		enabledTempPrefix + storeTestTx + ".tmp": "{partial",
		enabledTempPrefix + "unrecognized.tmp":   "unknown evidence",
	} {
		path := filepath.Join(store.rootPath, record.Manifest.ID, name)
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store.markNeedsRecovery()
	if err := store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertEnabledRecord(t, store, record)
	if err := store.checkWritable(); err != nil {
		t.Fatalf("valid current could not recover: %v", err)
	}
	if paths := enabledTempPaths(t, store, record.Manifest.ID); len(paths) != 2 {
		t.Fatalf("Recover changed unknown evidence: %v", paths)
	}
	got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
	if err != nil || !got.Committed {
		t.Fatalf("enable with unrelated evidence = %+v, %v", got, err)
	}
	if paths := enabledTempPaths(t, store, record.Manifest.ID); len(paths) != 2 {
		t.Fatalf("new state change deleted unrelated evidence: %v", paths)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, store.rootPath)
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	assertEnabledRecord(t, reopened, got.Record)
	if paths := enabledTempPaths(t, reopened, record.Manifest.ID); len(paths) != 2 {
		t.Fatalf("OpenStore changed unknown evidence: %v", paths)
	}
}

func TestSetEnabledCanonicalizesEmptySlices(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	expected := record.Clone()
	// omitempty 集合的空切片经 Catalog 校验采用同一表示，不构成版本变化。
	expected.Manifest.Keywords = []string{}
	got, err := store.SetEnabled(t.Context(), expected, true, testPolicy().Host)
	if err != nil || !got.Committed {
		t.Fatalf("equivalent empty slices = %+v, %v", got, err)
	}
}

func TestSetEnabledRejectsMissingCurrent(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, false)
	renameEnabledFixtureFile(t, store, record.Manifest.ID+"/"+currentFilename)
	got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
	assertEnabledError(t, got, err, ErrTransactionConflict, "")
	if _, err := os.Stat(filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing current was recreated: %v", err)
	}
}

func TestSetEnabledRejectsInvalidCurrent(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want error
	}{
		{name: "corrupt", data: []byte("{broken"), want: catalog.ErrInvalidRecord},
		{name: "empty", data: nil, want: ErrInvalidMetadata},
		{name: "oversized", data: []byte(strings.Repeat(" ", maxMetadataFileBytes+1)), want: ErrMetadataLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, false)
			path := filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)
			if err := os.WriteFile(path, tc.data, 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := store.SetEnabled(t.Context(), record, true, testPolicy().Host)
			assertEnabledError(t, got, err, tc.want, "")
			after, err := os.ReadFile(path)
			if err != nil || !slices.Equal(after, tc.data) {
				t.Fatalf("invalid current overwritten: %v", err)
			}
		})
	}
}
