package install

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// bundleTestSource 故意不能执行成功；只读加载应原样返回，不解析或执行 JS。
const bundleTestSource = `throw new Error("bundle reading must not execute code");`

// bundleFixture 只在隔离目录构造自制已提交记录，不读取真实用户插件。
// enabled 是既有记录状态的夹具，不新增生产启用或授权入口。
func bundleFixture(t *testing.T, enabled bool, change ...func(*catalog.Record)) (*Store, catalog.Record) {
	t.Helper()
	requireStorePlatform(t)

	root := t.TempDir()
	record := storeRecord(t, "1.0.0", storeTestTx, enabled)
	if len(change) != 0 {
		change[0](&record)
	}
	writeVersionTree(t, root, record)
	if len(change) != 0 {
		writeBundleFixtureManifest(t, root, record)
	}
	writeCurrentFile(t, root, record)
	writeBundleFixtureFile(t, versionDir(root, record), record.Manifest.Entry, []byte(bundleTestSource))
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})

	return store, record
}

func TestReadBundleRevalidatesDeclaredProcessResources(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true, func(record *catalog.Record) {
		record.Manifest.Processes = []manifest.Process{{ID: "helper", Path: "tools/helper.exe"}}
	})
	if _, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy()); !errors.Is(err, ErrInvalidProcess) {
		t.Fatalf("ReadBundle(missing helper) error = %v, want ErrInvalidProcess", err)
	}
	writeBundleFixtureFile(t, store.rootPath, record.Directory+"/tools/helper.exe", []byte("not executed"))
	if _, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy()); err != nil {
		t.Fatalf("ReadBundle(valid helper) error = %v", err)
	}
}

// bundleTestPolicy 显式沿用小型测试宿主，不把生产默认策略带入读取函数。
func bundleTestPolicy() BundlePolicy {
	return BundlePolicy{
		ManifestBytes: 1 << 16,
		BundleBytes:   1 << 16,
		Host:          testPolicy().Host,
	}
}

func TestReadCandidateBundleReadsOnlyPreparedContent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := openStore(t, root)
	packagePath := storePackage(t, t.TempDir(), "candidate.nspp", "1.0.0")
	prepared := mustPrepare(t, store, packagePath)
	t.Cleanup(func() {
		if err := prepared.Close(); err != nil {
			t.Errorf("Prepared.Close() = %v", err)
		}
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() = %v", err)
		}
	})

	got, err := prepared.ReadCandidateBundle(t.Context(), bundleTestPolicy())
	if err != nil {
		t.Fatalf("ReadCandidateBundle() error = %v", err)
	}
	if got.Source != "console.log('1.0.0');" || !reflect.DeepEqual(got.Manifest, prepared.Manifest()) {
		t.Fatalf("ReadCandidateBundle() = %+v, want prepared manifest and source", got)
	}
	if got.Manifest.ID != storeTestID {
		t.Fatalf("candidate manifest id = %q, want %q", got.Manifest.ID, storeTestID)
	}

	got.Manifest.Capabilities[0] = "modified"
	got.Source = "modified"
	again, err := prepared.ReadCandidateBundle(t.Context(), bundleTestPolicy())
	if err != nil || again.Source != "console.log('1.0.0');" || again.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("second ReadCandidateBundle() = %+v, %v; result alias leaked", again, err)
	}
}

func TestReadCandidateBundleRejectsClosedOrCommittedPrepared(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := openStore(t, root)
	packagePath := storePackage(t, t.TempDir(), "candidate.nspp", "1.0.0")
	prepared := mustPrepare(t, store, packagePath)
	if err := prepared.Close(); err != nil {
		t.Fatalf("Prepared.Close() = %v", err)
	}
	if _, err := prepared.ReadCandidateBundle(t.Context(), bundleTestPolicy()); !errors.Is(err, ErrPreparedClosed) {
		t.Fatalf("ReadCandidateBundle(closed) error = %v, want ErrPreparedClosed", err)
	}

	packagePath = storePackage(t, t.TempDir(), "candidate-committed.nspp", "2.0.0")
	prepared = mustPrepare(t, store, packagePath)
	result := mustCommit(t, store, prepared, "")
	if _, err := prepared.ReadCandidateBundle(t.Context(), bundleTestPolicy()); !errors.Is(err, ErrPreparedClosed) {
		t.Fatalf("ReadCandidateBundle(committed) error = %v, want ErrPreparedClosed", err)
	}
	if !result.Committed {
		t.Fatal("commit result is not committed")
	}
	if err := store.Close(); err != nil {
		t.Errorf("Store.Close() = %v", err)
	}
}

func TestReadCandidateBundleRejectsStagedManifestChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := openStore(t, root)
	packagePath := storePackage(t, t.TempDir(), "candidate.nspp", "1.0.0")
	prepared := mustPrepare(t, store, packagePath)
	t.Cleanup(func() {
		_ = prepared.Close()
		_ = store.Close()
	})

	manifestPath := filepath.Join(prepared.Directory(), manifest.Filename)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"name": "Demo"`, `"name": "Changed"`, 1))
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepared.ReadCandidateBundle(t.Context(), bundleTestPolicy()); !errors.Is(err, ErrManifestMismatch) {
		t.Fatalf("ReadCandidateBundle(changed manifest) error = %v, want ErrManifestMismatch", err)
	}
}

// writeBundleFixtureFile 仅替换本测试已知路径，所有父目录都在隔离版本根下。
func writeBundleFixtureFile(t *testing.T, root, logical string, data []byte) {
	t.Helper()
	local, err := localizeResource(logical)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, local)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeBundleFixtureManifest 保持根内清单与记录同步，结构验证仍由 manifest.Parse 完成。
func writeBundleFixtureManifest(t *testing.T, root string, record catalog.Record) {
	t.Helper()
	data, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	writeBundleFixtureFile(t, versionDir(root, record), manifest.Filename, data)
}

func TestReadBundleReturnsFixedVersionWithoutExecuting(t *testing.T) {
	t.Parallel()

	store, record := bundleFixture(t, true)
	currentPath := filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)
	before, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if err != nil {
		t.Fatalf("ReadBundle() = %v", err)
	}
	if got.Source != bundleTestSource || !reflect.DeepEqual(got.Record, record) {
		t.Fatalf("ReadBundle() = %+v; want fixed record and exact throw source", got)
	}
	after, err := os.ReadFile(currentPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("ReadBundle changed current: %q, %v", after, err)
	}
	if snapshot := store.Snapshot(); len(snapshot) != 1 || !reflect.DeepEqual(snapshot[0], record) {
		t.Fatalf("ReadBundle changed snapshot: %+v", snapshot)
	}
	assertDirEmpty(t, filepath.Join(store.rootPath, stagingDirname))

	// 切片必须深复制；字符串不携带原生句柄，修改返回记录不影响后续读取。
	got.Record.Manifest.Capabilities[0] = "modified"
	got.Record.Manifest.Name = "modified"
	again, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if err != nil || !reflect.DeepEqual(again.Record, record) || again.Source != bundleTestSource {
		t.Fatalf("second ReadBundle() = %+v, %v; result alias leaked", again, err)
	}
}

func TestReadBundleAcceptsTextWithoutJSParsing(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	const notJS = "const = { 这不是 JavaScript"
	writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Entry, []byte(notJS))
	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if err != nil || got.Source != notJS {
		t.Fatalf("ReadBundle(text) = %+v, %v; want unparsed text", got, err)
	}
}

func TestReadBundleAcceptsNestedEntryAndAbsentIcon(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)
	root := t.TempDir()
	record := storeRecord(t, "1.0.0", storeTestTx, true)
	record.Manifest.Entry = "ui/main.js"
	record.Manifest.Icon = ""
	writeVersionTree(t, root, record)
	writeBundleFixtureManifest(t, root, record)
	writeBundleFixtureFile(t, versionDir(root, record), record.Manifest.Entry, []byte(bundleTestSource))
	writeCurrentFile(t, root, record)
	store := openStore(t, root)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() = %v", err)
		}
	})
	got, err := store.ReadBundle(nil, record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if err != nil || got.Source != bundleTestSource || !reflect.DeepEqual(got.Record, record) {
		t.Fatalf("ReadBundle(nested) = %+v, %v", got, err)
	}
}

func TestReadBundleRejectsMissingDisabledAndWrongTransaction(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
		id      string
		tx      string
		want    error
	}{
		{
			name: "not installed", enabled: true, id: "dev.example.missing",
			tx: storeTestTx, want: ErrPluginNotInstalled,
		},
		{
			name: "path is not an id", enabled: true, id: "../outside",
			tx: storeTestTx, want: ErrPluginNotInstalled,
		},
		{
			name: "disabled", id: storeTestID,
			tx: storeTestTx, want: ErrPluginDisabled,
		},
		{
			name: "empty transaction", enabled: true, id: storeTestID,
			want: ErrTransactionConflict,
		},
		{
			name: "stale transaction", enabled: true, id: storeTestID,
			tx: strings.Repeat("C", 26), want: ErrTransactionConflict,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, _ := bundleFixture(t, tt.enabled)
			got, err := store.ReadBundle(t.Context(), tt.id, tt.tx, bundleTestPolicy())
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want zero Bundle and %v", got, err, tt.want)
			}
		})
	}
}

func TestReadBundleRejectsChangedDiskCurrent(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*testing.T, *catalog.Record)
		want   error
	}{
		{
			name:   "disabled on disk",
			change: func(_ *testing.T, r *catalog.Record) { r.Enabled = false },
			want:   ErrPluginDisabled,
		},
		{
			name:   "source changed",
			change: func(_ *testing.T, r *catalog.Record) { r.Source.Name = "changed.nspp" },
			want:   ErrTransactionConflict,
		},
		{
			name:   "manifest changed",
			change: func(_ *testing.T, r *catalog.Record) { r.Manifest.Name = "Changed" },
			want:   ErrTransactionConflict,
		},
		{
			name: "transaction changed",
			change: func(t *testing.T, r *catalog.Record) {
				t.Helper()
				r.TransactionID = strings.Repeat("C", 26)
				var err error
				r.Directory, err = catalog.VersionDirectory(r.Manifest.ID, r.Manifest.Version, r.TransactionID)
				if err != nil {
					t.Fatal(err)
				}
			},
			want: ErrTransactionConflict,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			changed := record.Clone()
			tt.change(t, &changed)
			writeCurrentFile(t, store.rootPath, changed)
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle(changed current) = %+v, %v; want %v", got, err, tt.want)
			}
			if loaded, _ := store.Lookup(record.Manifest.ID); !reflect.DeepEqual(loaded, record) {
				t.Fatalf("ReadBundle changed catalog instead of rejecting: %+v", loaded)
			}
		})
	}
}

func TestReadBundleRejectsInvalidCurrentAndManifest(t *testing.T) {
	for _, tt := range []struct {
		name    string
		logical string
		data    string
		want    error
	}{
		{
			name: "invalid current", logical: "current", data: "{",
			want: catalog.ErrInvalidRecord,
		},
		{
			name: "empty current", logical: "current", data: "",
			want: ErrInvalidMetadata,
		},
		{
			name: "wrong current identity", logical: "current",
			data: strings.Replace(mustBundleRecordJSON(t), storeTestID, "dev.other.plugin", 1),
			want: catalog.ErrInvalidDirectory,
		},
		{
			name: "invalid manifest", logical: manifest.Filename, data: "{",
			want: manifest.ErrInvalidManifest,
		},
		{
			name: "changed manifest", logical: manifest.Filename,
			data: strings.Replace(storeManifest("1.0.0"), `"name": "Demo"`, `"name": "Changed"`, 1),
			want: ErrManifestMismatch,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			root, logical := versionDir(store.rootPath, record), tt.logical
			if logical == "current" {
				root, logical = store.rootPath, record.Manifest.ID+"/"+currentFilename
			}
			writeBundleFixtureFile(t, root, logical, []byte(tt.data))
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// mustBundleRecordJSON 生成合法 JSON 字符串，用于测试记录身份被篡改时的拒绝。
func mustBundleRecordJSON(t *testing.T) string {
	t.Helper()
	data, err := catalog.Encode(storeRecord(t, "1.0.0", storeTestTx, true))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReadBundleRejectsMissingAndNonRegularResources(t *testing.T) {
	for _, tt := range []struct {
		name    string
		logical string
		dir     bool
		want    error
	}{
		{name: "missing entry", logical: "bundle.js", want: ErrMissingEntry},
		{name: "entry directory", logical: "bundle.js", dir: true, want: ErrInvalidEntry},
		{name: "missing icon", logical: "assets/icon.png", want: ErrMissingIcon},
		{name: "icon directory", logical: "assets/icon.png", dir: true, want: ErrMissingIcon},
		{name: "missing manifest", logical: manifest.Filename, want: ErrMissingManifest},
		{
			name: "manifest directory", logical: manifest.Filename, dir: true,
			want: manifest.ErrInvalidManifest,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			path := filepath.Join(versionDir(store.rootPath, record), filepath.FromSlash(tt.logical))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if tt.dir {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestReadBundleByteAndEncodingBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name  string
		data  []byte
		limit int64
		want  error
	}{
		{name: "exact limit", data: []byte("abcd"), limit: 4},
		{name: "over limit", data: []byte("abcde"), limit: 4, want: ErrBundleTooLarge},
		{name: "empty", limit: 4, want: ErrInvalidEntry},
		{name: "invalid utf8", data: []byte{0xff, 0xfe}, limit: 4, want: ErrInvalidEntry},
		{name: "unicode exact bytes", data: []byte("中文"), limit: 6},
		{name: "unicode exceeds bytes", data: []byte("中文"), limit: 5, want: ErrBundleTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Entry, tt.data)
			policy := bundleTestPolicy()
			policy.BundleBytes = tt.limit
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy)
			if tt.want == nil {
				if err != nil || got.Source != string(tt.data) {
					t.Fatalf("ReadBundle() = %+v, %v", got, err)
				}
			} else if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestReadBundleManifestByteBoundary(t *testing.T) {
	for _, name := range []string{"exact limit", "over limit"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			policy := bundleTestPolicy()
			policy.ManifestBytes = int64(len(storeManifest("1.0.0")))
			if name == "over limit" {
				policy.ManifestBytes--
			}
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy)
			if name == "exact limit" {
				if err != nil || got.Source != bundleTestSource {
					t.Fatalf("ReadBundle(exact manifest) = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrManifestTooLarge) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle(over manifest) = %+v, %v", got, err)
			}
		})
	}
}

func TestReadBundleCompatibility(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*manifest.Host)
		want   error
	}{
		{
			name: "unset host api", change: func(h *manifest.Host) { h.APIVersion = 0 },
			want: manifest.ErrIncompatibleHostAPI,
		},
		{
			name: "wrong host api", change: func(h *manifest.Host) { h.APIVersion = 2 },
			want: manifest.ErrIncompatibleHostAPI,
		},
		{
			name: "wrong runtime", change: func(h *manifest.Host) { h.NSGoVersion = "0.4.0" },
			want: manifest.ErrIncompatibleNSGo,
		},
		{
			name: "unsupported capability", change: func(h *manifest.Host) { h.Capabilities = []string{} },
			want: manifest.ErrUnsupportedCapability,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
			policy := bundleTestPolicy()
			tt.change(&policy.Host)
			got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy)
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestReadBundlePolicy(t *testing.T) {
	for _, tt := range []struct {
		name   string
		policy BundlePolicy
		valid  bool
	}{
		{name: "zero"},
		{name: "zero manifest", policy: BundlePolicy{BundleBytes: 1}},
		{name: "zero bundle", policy: BundlePolicy{ManifestBytes: 1}},
		{name: "negative manifest", policy: BundlePolicy{ManifestBytes: -1, BundleBytes: 1}},
		{name: "negative bundle", policy: BundlePolicy{ManifestBytes: 1, BundleBytes: -1}},
		{
			name: "manifest upper bound", valid: true,
			policy: BundlePolicy{ManifestBytes: maxMetadataFileBytes, BundleBytes: 1},
		},
		{
			name: "bundle upper bound", valid: true,
			policy: BundlePolicy{ManifestBytes: 1, BundleBytes: maxBundleReadBytes},
		},
		{
			name:   "manifest over upper bound",
			policy: BundlePolicy{ManifestBytes: maxMetadataFileBytes + 1, BundleBytes: 1},
		},
		{
			name:   "bundle over upper bound",
			policy: BundlePolicy{ManifestBytes: 1, BundleBytes: maxBundleReadBytes + 1},
		},
		{name: "manifest overflow", policy: BundlePolicy{ManifestBytes: math.MaxInt64, BundleBytes: 1}},
		{name: "bundle overflow", policy: BundlePolicy{ManifestBytes: 1, BundleBytes: math.MaxInt64}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateBundlePolicy(tt.policy)
			if tt.valid && err != nil {
				t.Fatalf("valid policy error = %v", err)
			}
			if !tt.valid && !errors.Is(err, ErrInvalidBundlePolicy) {
				t.Fatalf("invalid policy error = %v", err)
			}
		})
	}
}

func TestReadBundleRejectsUnavailableStoreAndCancellation(t *testing.T) {
	for _, name := range []string{"nil", "zero", "closed", "needs recovery", "pre canceled", "canceled waiting"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := bundleFixture(t, true)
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
			case "canceled waiting":
				release, err := store.acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				cancel()
				want = context.Canceled
			}
			got, err := store.ReadBundle(ctx, record.Manifest.ID, record.TransactionID, bundleTestPolicy())
			if !errors.Is(err, want) || !reflect.DeepEqual(got, Bundle{}) {
				t.Fatalf("ReadBundle() = %+v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestReadBundleAfterUpdateDoesNotSubstituteNewVersion(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	pkg := storePackage(t, t.TempDir(), "update.nspp", "2.0.0")
	updated := mustCommit(t, store, mustPrepare(t, store, pkg), record.TransactionID)
	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if !errors.Is(err, ErrTransactionConflict) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("ReadBundle(old expected) = %+v, %v", got, err)
	}
	got, err = store.ReadBundle(t.Context(), record.Manifest.ID, updated.Record.TransactionID, bundleTestPolicy())
	if err != nil || got.Record.TransactionID != updated.Record.TransactionID || got.Source != "console.log('2.0.0');" {
		t.Fatalf("ReadBundle(new expected) = %+v, %v", got, err)
	}
	old, err := os.ReadFile(filepath.Join(versionDir(store.rootPath, record), record.Manifest.Entry))
	if err != nil || string(old) != bundleTestSource {
		t.Fatalf("old bundle changed: %q, %v", old, err)
	}
}

func TestReadBundleChecksCurrentAgainAfterReading(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	changed := record.Clone()
	changed.Source.Name = "changed-after-read.nspp"
	reads := 0

	// 先调用真实文件读取并确认入口字节，再同步改变 current。
	// 若删除生产路径的第二次 current 复核，此测试会错误成功而失败。
	readFile := func(ctx context.Context, root *os.Root, logical string, limit int64,
		missing, invalid, tooLarge error) ([]byte, error) {
		data, err := readBundleFile(ctx, root, logical, limit, missing, invalid, tooLarge)
		if err != nil {
			return nil, err
		}
		if logical != record.Manifest.Entry || string(data) != bundleTestSource {
			t.Fatalf("read boundary = %q, %q; want actual entry contents", logical, data)
		}
		reads++
		writeCurrentFile(t, store.rootPath, changed)

		return data, nil
	}
	got, err := store.readBundle(t.Context(), record.Manifest.ID, record.TransactionID,
		bundleTestPolicy(), readFile)
	if reads != 1 || !errors.Is(err, ErrTransactionConflict) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("readBundle(current changed after read) = %+v, %v; reads=%d", got, err, reads)
	}
}

func TestReadBundleRejectsCanceledRead(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	readFile := func(ctx context.Context, root *os.Root, logical string, limit int64,
		missing, invalid, tooLarge error) ([]byte, error) {
		data, err := readBundleFile(ctx, root, logical, limit, missing, invalid, tooLarge)
		if err != nil {
			return nil, err
		}
		if logical != record.Manifest.Entry || string(data) != bundleTestSource {
			t.Fatalf("read boundary = %q, %q; want actual entry contents", logical, data)
		}
		reads++
		cancel()

		return data, nil
	}
	got, err := store.readBundle(ctx, record.Manifest.ID, record.TransactionID,
		bundleTestPolicy(), readFile)
	if reads != 1 || !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("readBundle(canceled after read) = %+v, %v; reads=%d", got, err, reads)
	}
}

func TestReadBundleMissingCurrentPreservesCause(t *testing.T) {
	t.Parallel()
	store, record := bundleFixture(t, true)
	path := filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy())
	if !errors.Is(err, ErrInvalidMetadata) || !errors.Is(err, fs.ErrNotExist) || !reflect.DeepEqual(got, Bundle{}) {
		t.Fatalf("ReadBundle(missing current) = %+v, %v", got, err)
	}
}
