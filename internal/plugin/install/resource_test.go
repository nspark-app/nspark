package install

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// resourceTestPolicy 只为自制夹具声明兼容性与读取上限，不代表能力授权。
func resourceTestPolicy() ResourcePolicy {
	return ResourcePolicy{
		ManifestBytes: 64 << 10,
		ResourceBytes: 64 << 10,
		Host:          testPolicy().Host,
	}
}

// resourceFixture 复用正式已提交记录，二进制内容不解析、不执行。
func resourceFixture(t *testing.T, data []byte) (*Store, catalog.Record) {
	t.Helper()
	store, record := bundleFixture(t, true)
	writeBundleFixtureFile(t, versionDir(store.rootPath, record), "assets/data.bin", data)
	return store, record
}

func assertZeroResource(t *testing.T, got Resource, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || !reflect.DeepEqual(got, Resource{}) {
		t.Fatalf("ReadResource = %+v, %v; want zero Resource and %v", got, err, want)
	}
}

func TestReadResourceReturnsFixedBinaryWithoutSideEffects(t *testing.T) {
	t.Parallel()
	data := []byte{0, 0xff, 0xfe, '\n', 0x7f}
	store, record := resourceFixture(t, data)
	currentPath := filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)
	before, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(),
	)
	if err != nil || got.Path != "assets/data.bin" || !bytes.Equal(got.Data, data) || !reflect.DeepEqual(got.Record, record) {
		t.Fatalf("ReadResource = %+v, %v", got, err)
	}
	// 返回值不携带句柄，修改字节或元数据不得影响磁盘或目录快照。
	got.Data[0] = 42
	got.Record.Manifest.Name = "modified"
	got.Record.Manifest.Capabilities[0] = "modified"
	again, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(),
	)
	if err != nil || !bytes.Equal(again.Data, data) || !reflect.DeepEqual(again.Record, record) {
		t.Fatalf("read result alias affected later read: %+v, %v", again, err)
	}
	after, err := os.ReadFile(currentPath)
	if err != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(store.Snapshot(), []catalog.Record{record}) {
		t.Fatalf("resource read changed installation: %v", err)
	}
	assertDirEmpty(t, filepath.Join(store.rootPath, stagingDirname))
}

func TestReadResourceByteBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  []byte
		limit int64
		want  error
	}{
		{name: "empty", data: []byte{}, limit: 1},
		{name: "exact limit", data: []byte{0, 0xff, 1, 2}, limit: 4},
		{name: "over limit", data: []byte{0, 0xff, 1, 2, 3}, limit: 4, want: ErrResourceTooLarge},
		{name: "unicode bytes", data: []byte("中文"), limit: 6},
		{name: "unicode over bytes", data: []byte("中文"), limit: 5, want: ErrResourceTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, tc.data)
			policy := resourceTestPolicy()
			policy.ResourceBytes = tc.limit
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", policy,
			)
			if tc.want != nil {
				assertZeroResource(t, got, err, tc.want)
				return
			}
			if err != nil || !bytes.Equal(got.Data, tc.data) || !reflect.DeepEqual(got.Record, record) {
				t.Fatalf("ReadResource = %+v, %v", got, err)
			}
		})
	}
}

func TestReadResourceUsesLiteralCanonicalPaths(t *testing.T) {
	for _, name := range []string{"assets/中文.dat", "assets/%2e%2e.bin", "assets/a#b.bin", "manifest.json", "bundle.js"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			var data []byte
			switch name {
			case manifest.Filename, record.Manifest.Entry:
				var err error
				data, err = os.ReadFile(filepath.Join(versionDir(store.rootPath, record), name))
				if err != nil {
					t.Fatal(err)
				}
			default:
				data = []byte{0, 1, 0xff}
				writeBundleFixtureFile(t, versionDir(store.rootPath, record), name, data)
			}
			got, err := store.ReadResource(
				nil, record.Manifest.ID, record.TransactionID, name, resourceTestPolicy(),
			)
			if err != nil || got.Path != name || !bytes.Equal(got.Data, data) {
				t.Fatalf("ReadResource(%q) = %+v, %v", name, got, err)
			}
		})
	}
}

func TestReadResourceRejectsUnsafePaths(t *testing.T) {
	store, record := resourceFixture(t, []byte("private fixture"))
	for _, tc := range []struct{ name, path string }{
		{name: "empty"},
		{name: "parent", path: "../current.json"},
		{name: "nested parent", path: "assets/../data.bin"},
		{name: "dot", path: "./assets/data.bin"},
		{name: "empty segment", path: "assets//data.bin"},
		{name: "directory marker", path: "assets/"},
		{name: "absolute", path: "/assets/data.bin"},
		{name: "drive", path: "C:/outside.bin"},
		{name: "unc", path: "//server/share/file.bin"},
		{name: "backslash", path: `assets\data.bin`},
		{name: "alternate stream", path: "assets/data.bin:secret"},
		{name: "device", path: "assets/CON.txt"},
		{name: "trailing dot", path: "assets/data.bin."},
		{name: "trailing space", path: "assets/data.bin "},
		{name: "nul", path: "assets/a\x00.bin"},
		{name: "invalid utf8", path: "assets/\xff.bin"},
		{name: "file url", path: "file:///C:/outside.bin"},
		{name: "asset url", path: "asset:/assets/data.bin"},
		{name: "http url", path: "https://blocked.invalid/file.bin"},
		{name: "long", path: strings.Repeat("a", 1025)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, tc.path, resourceTestPolicy(),
			)
			assertZeroResource(t, got, err, ErrInvalidResourcePath)
		})
	}
}

// TestReadResourcePathUnicodeBoundaries 直接校验码点边界，不受 NTFS 单段长度限制影响。
func TestReadResourcePathUnicodeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		valid      bool
	}{
		{name: "ascii exact", path: strings.Repeat("a", 1024), valid: true},
		{name: "ascii over", path: strings.Repeat("a", 1025)},
		{name: "unicode exact", path: strings.Repeat("中", 1024), valid: true},
		{name: "unicode over", path: strings.Repeat("中", 1025)},
		{name: "supplementary exact", path: strings.Repeat("😀", 1024), valid: true},
		{name: "supplementary over", path: strings.Repeat("😀", 1025)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateResourcePath(tc.path)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidResourcePath) {
				t.Fatalf("path validation = %v", err)
			}
		})
	}
}

func TestReadResourceRejectsIneligibleInstallation(t *testing.T) {
	for _, name := range []string{
		"missing", "disabled", "empty transaction", "stale transaction", "disk disabled", "disk changed",
		"manifest changed", "missing manifest", "missing icon", "incompatible host", "incompatible runtime", "unsupported capability",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			id, tx := record.Manifest.ID, record.TransactionID
			policy := resourceTestPolicy()
			want := ErrTransactionConflict
			switch name {
			case "missing":
				id, want = "dev.fixture.missing", ErrPluginNotInstalled
			case "disabled":
				disabled := record.Clone()
				disabled.Enabled = false
				writeCurrentFile(t, store.rootPath, disabled)
				if err := store.catalog.Replace([]catalog.Record{disabled}); err != nil {
					t.Fatal(err)
				}
				want = ErrPluginDisabled
			case "empty transaction":
				tx = ""
			case "stale transaction":
				tx = strings.Repeat("D", 26)
			case "disk disabled":
				disabled := record.Clone()
				disabled.Enabled = false
				writeCurrentFile(t, store.rootPath, disabled)
				want = ErrPluginDisabled
			case "disk changed":
				changed := record.Clone()
				changed.Source.Name = "different.nspark"
				writeCurrentFile(t, store.rootPath, changed)
			case "manifest changed":
				changed := record.Clone()
				changed.Manifest.Name = "different"
				writeBundleFixtureManifest(t, store.rootPath, changed)
				want = ErrManifestMismatch
			case "missing manifest", "missing icon":
				logical := manifest.Filename
				want = ErrMissingManifest
				if name == "missing icon" {
					logical, want = record.Manifest.Icon, ErrMissingIcon
				}
				if err := os.Remove(filepath.Join(versionDir(store.rootPath, record), filepath.FromSlash(logical))); err != nil {
					t.Fatal(err)
				}
			case "incompatible host":
				policy.Host.APIVersion++
				want = manifest.ErrIncompatibleHostAPI
			case "incompatible runtime":
				policy.Host.NSGoVersion = "0.4.0"
				want = manifest.ErrIncompatibleNSGo
			case "unsupported capability":
				policy.Host.Capabilities = []string{}
				want = manifest.ErrUnsupportedCapability
			}
			got, err := store.ReadResource(t.Context(), id, tx, "assets/data.bin", policy)
			assertZeroResource(t, got, err, want)
		})
	}
}

func TestReadResourceRejectsUnavailableStoreAndCancellation(t *testing.T) {
	for _, name := range []string{"nil", "zero", "closed", "needs recovery", "pre canceled"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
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
			case "needs recovery":
				store.markNeedsRecovery()
				want = ErrNeedsRecovery
			case "pre canceled":
				cancel()
				want = context.Canceled
			}
			got, err := store.ReadResource(ctx, record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy())
			assertZeroResource(t, got, err, want)
		})
	}
}

// TestReadResourceCancelWhileWaiting 用 synctest 确认调用确实阻塞在串行令牌后再取消。
func TestReadResourceCancelWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, record := resourceFixture(t, []byte("fixture"))
		release, err := store.acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type result struct {
			resource Resource
			err      error
		}
		finished := make(chan result, 1)
		go func() {
			got, err := store.ReadResource(ctx, record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy())
			finished <- result{resource: got, err: err}
		}()
		synctest.Wait()
		select {
		case got := <-finished:
			t.Fatalf("read completed while token was held: %+v, %v", got.resource, got.err)
		default:
		}

		cancel()
		got := <-finished
		assertZeroResource(t, got.resource, got.err, context.Canceled)
	})
}

func TestReadResourceDoesNotReadEntry(t *testing.T) {
	for _, name := range []string{"missing", "empty", "invalid utf8"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			switch name {
			case "missing":
				if err := os.Remove(filepath.Join(versionDir(store.rootPath, record), record.Manifest.Entry)); err != nil {
					t.Fatal(err)
				}
			case "empty":
				writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Entry, []byte{})
			case "invalid utf8":
				writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Entry, []byte{0xff, 0xfe})
			}
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(),
			)
			if err != nil || string(got.Data) != "fixture" {
				t.Fatalf("resource read unexpectedly depends on entry contents: %+v, %v", got, err)
			}
		})
	}
}

func TestReadResourceMissingAndNonRegular(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		want       error
	}{
		{name: "missing", path: "assets/missing.bin", want: ErrMissingResource},
		{name: "directory", path: "assets", want: ErrInvalidResource},
		{name: "other case", path: "Assets/data.bin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, tc.path, resourceTestPolicy(),
			)
			// 读取器使用已安装文件系统语义，不宣称路径大小写构成权限隔离。
			if tc.want == nil {
				if err != nil || string(got.Data) != "fixture" || got.Path != tc.path {
					t.Fatalf("ReadResource(case) = %+v, %v", got, err)
				}
				return
			}
			assertZeroResource(t, got, err, tc.want)
			if tc.name == "missing" && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing resource lost filesystem cause: %v", err)
			}
		})
	}
}

func TestReadResourcePolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy ResourcePolicy
		valid  bool
	}{
		{name: "zero"},
		{name: "zero manifest", policy: ResourcePolicy{ResourceBytes: 1}},
		{name: "zero resource", policy: ResourcePolicy{ManifestBytes: 1}},
		{name: "negative manifest", policy: ResourcePolicy{ManifestBytes: -1, ResourceBytes: 1}},
		{name: "negative resource", policy: ResourcePolicy{ManifestBytes: 1, ResourceBytes: -1}},
		{name: "minimum", policy: ResourcePolicy{ManifestBytes: 1, ResourceBytes: 1}, valid: true},
		{name: "upper bounds", policy: ResourcePolicy{ManifestBytes: 1 << 20, ResourceBytes: 128 << 20}, valid: true},
		{name: "manifest over bound", policy: ResourcePolicy{ManifestBytes: 1<<20 + 1, ResourceBytes: 1}},
		{name: "resource over bound", policy: ResourcePolicy{ManifestBytes: 1, ResourceBytes: 128<<20 + 1}},
		{name: "manifest overflow", policy: ResourcePolicy{ManifestBytes: math.MaxInt64, ResourceBytes: 1}},
		{name: "resource overflow", policy: ResourcePolicy{ManifestBytes: 1, ResourceBytes: math.MaxInt64}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateResourcePolicy(tc.policy)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidResourcePolicy) {
				t.Fatalf("policy error = %v", err)
			}
		})
	}
}

func TestReadResourceManifestByteLimit(t *testing.T) {
	for _, name := range []string{"exact", "over"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			policy := resourceTestPolicy()
			policy.ManifestBytes = int64(len(storeManifest("1.0.0")))
			if name == "over" {
				policy.ManifestBytes--
			}
			got, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", policy,
			)
			if name == "over" {
				assertZeroResource(t, got, err, ErrManifestTooLarge)
				return
			}
			if err != nil || string(got.Data) != "fixture" {
				t.Fatalf("ReadResource = %+v, %v", got, err)
			}
		})
	}
}

// TestReadResourceRechecksAfterRead 在真实文件读取完成后同步制造变化，不依赖时序猜测。
func TestReadResourceRechecksAfterRead(t *testing.T) {
	for _, name := range []string{"record changed", "disabled", "canceled"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte{0, 0xff, 2})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads := 0
			readFile := func(ctx context.Context, root *os.Root, logical string, limit int64,
				missing, invalid, tooLarge error) ([]byte, error) {
				// 先走实际受限读取，再在返回边界改变状态，不用 mock 绕过路径/句柄检查。
				data, err := readResourceFile(ctx, root, logical, limit, missing, invalid, tooLarge)
				if err != nil {
					return nil, err
				}
				if logical != "assets/data.bin" || !bytes.Equal(data, []byte{0, 0xff, 2}) {
					t.Fatal("hook was not called at the requested resource")
				}
				reads++
				changed := record.Clone()
				switch name {
				case "record changed":
					changed.Source.Name = "changed-after-resource-read.nspark"
					writeCurrentFile(t, store.rootPath, changed)
				case "disabled":
					changed.Enabled = false
					writeCurrentFile(t, store.rootPath, changed)
				case "canceled":
					cancel()
				}
				return data, nil
			}
			got, err := store.readResource(
				ctx, record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(), readFile,
			)
			want := ErrTransactionConflict
			switch name {
			case "disabled":
				want = ErrPluginDisabled
			case "canceled":
				want = context.Canceled
			}
			assertZeroResource(t, got, err, want)
			if reads != 1 || !reflect.DeepEqual(store.Snapshot(), []catalog.Record{record}) {
				t.Fatalf("reads = %d or catalog changed", reads)
			}
		})
	}
}

// TestReadResourceDiscardsBytesOnFailure 确认读取失败或版本根不可用时都不返回部分结果。
func TestReadResourceDiscardsBytesOnFailure(t *testing.T) {
	for _, name := range []string{"read failure", "closed version root"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := resourceFixture(t, []byte("fixture"))
			injected := errors.New("controlled resource read failure")
			readFile := func(ctx context.Context, root *os.Root, logical string, limit int64,
				missing, invalid, tooLarge error) ([]byte, error) {
				data, err := readResourceFile(ctx, root, logical, limit, missing, invalid, tooLarge)
				if err != nil {
					return nil, err
				}
				if name == "read failure" {
					return data, injected
				}
				// 仅关闭本次版本根，再做实际读取取得 ErrClosed；重复 Root.Close 本身可幂等成功。
				if err := root.Close(); err != nil {
					t.Fatal(err)
				}
				_, closedErr := readResourceFile(ctx, root, logical, limit, missing, invalid, tooLarge)
				if !errors.Is(closedErr, os.ErrClosed) {
					t.Fatalf("closed root read = %v", closedErr)
				}
				return data, closedErr
			}
			got, err := store.readResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(), readFile,
			)
			if err == nil || !reflect.DeepEqual(got, Resource{}) {
				t.Fatalf("failed resource read returned bytes: %+v, %v", got, err)
			}
			if name == "read failure" && !errors.Is(err, injected) {
				t.Fatalf("resource failure lost cause: %v", err)
			}
			// 失败不污染 Store；下一次真实读取仍可以成功。
			again, err := store.ReadResource(
				t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(),
			)
			if err != nil || string(again.Data) != "fixture" {
				t.Fatalf("resource read retry = %+v, %v", again, err)
			}
		})
	}
}

func TestReadResourceAfterUpdateRejectsStaleTransaction(t *testing.T) {
	t.Parallel()
	store, record := resourceFixture(t, []byte("old"))
	pkg := storePackage(t, t.TempDir(), "update.nspark", "2.0.0")
	updated := mustCommit(t, store, mustPrepare(t, store, pkg), record.TransactionID)
	writeBundleFixtureFile(t, versionDir(store.rootPath, updated.Record), "assets/data.bin", []byte("new"))
	got, err := store.ReadResource(
		t.Context(), record.Manifest.ID, record.TransactionID, "assets/data.bin", resourceTestPolicy(),
	)
	assertZeroResource(t, got, err, ErrTransactionConflict)
	got, err = store.ReadResource(
		t.Context(), record.Manifest.ID, updated.Record.TransactionID, "assets/data.bin", resourceTestPolicy(),
	)
	if err != nil || string(got.Data) != "new" || !reflect.DeepEqual(got.Record, updated.Record) {
		t.Fatalf("new transaction resource = %+v, %v", got, err)
	}
	old, err := os.ReadFile(filepath.Join(versionDir(store.rootPath, record), "assets", "data.bin"))
	if err != nil || string(old) != "old" {
		t.Fatalf("old resource was changed: %q, %v", old, err)
	}
}
