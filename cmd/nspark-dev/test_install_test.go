package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// fakeInstallStore 仅替换演练的外部边界，不启动插件或伪造安装落盘结果。
type fakeInstallStore struct {
	prepare func(context.Context, string, install.Policy) (*install.Prepared, error)
	close   func() error
}

func (s *fakeInstallStore) Prepare(ctx context.Context, filename string, policy install.Policy) (*install.Prepared, error) {
	if s.prepare != nil {
		return s.prepare(ctx, filename, policy)
	}
	return nil, errors.New("prepare should not be called")
}

func (*fakeInstallStore) Commit(context.Context, *install.Prepared, string) (install.CommitResult, error) {
	return install.CommitResult{}, errors.New("commit should not be called")
}

func (*fakeInstallStore) Lookup(string) (catalog.Record, bool) {
	return catalog.Record{}, false
}

func (*fakeInstallStore) Snapshot() []catalog.Record { return nil }

func (s *fakeInstallStore) Close() error {
	if s.close != nil {
		return s.close()
	}
	return nil
}

func TestRunTestInstallHelp(t *testing.T) {
	t.Parallel()

	for _, option := range []string{"-h", "--help"} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"test-install", option}, &stdout, &stderr)
			if code != exitOK {
				t.Fatalf("run() = %d, want %d; stderr = %q", code, exitOK, stderr.String())
			}
			for _, want := range []string{"-host-api", "-nsgo", "-capability", "-update", "默认启用", "不授予能力", "不执行插件", "退出码"} {
				if !strings.Contains(stdout.String()+stderr.String(), want) {
					t.Errorf("help does not contain %q", want)
				}
			}
		})
	}
}

func TestRunTestInstallUsage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
	}{
		{name: "missing package"},
		{name: "missing host API", args: []string{"-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "zero host API", args: []string{"-host-api", "0", "-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "host API overflow", args: []string{"-host-api", "4294967296", "-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "missing NSGo", args: []string{"-host-api", "1", "fixture.nspp"}},
		{name: "multiple packages", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "a.nspp", "b.nspp"}},
		{name: "empty capability", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-capability", "", "fixture.nspp"}},
		{name: "empty update", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-update", "", "fixture.nspp"}},
		{name: "blank update", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-update", "  ", "fixture.nspp"}},
		{name: "check only", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-release-tag", "v1.0.0", "fixture.nspp"}},
		{name: "unknown option", args: []string{"-root", "unused"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"test-install"}, tt.args...), &stdout, &stderr)
			if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("run() = %d, stdout = %q, stderr = %q; want usage error only", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestParseLocalPackageFlags(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	opts, err := parseLocalPackageFlags("test-install", []string{
		"-host-api", "3", "-nsgo", "1.2.3", "-capability", "clipboard.read", "-capability", "network",
		"-update", "next.nspp", "first.nspp",
	}, &stderr)
	if err != nil {
		t.Fatalf("parseLocalPackageFlags() error = %v", err)
	}
	if opts.filename != "first.nspp" || opts.update != "next.nspp" ||
		opts.hostAPIVersion != 3 || opts.nsgoVersion != "1.2.3" ||
		!slices.Equal(opts.capabilities, []string{"clipboard.read", "network"}) {
		t.Fatalf("unexpected parsed options: %+v", opts)
	}
	if _, err := parseCheckFlags([]string{"-update", "next.nspp"}, &stderr); !errors.Is(err, errUsage) {
		t.Fatalf("check accepted update option: %v", err)
	}
}

func TestTestInstallInOpenFailure(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	openErr := errors.New("open failed")
	open := func(context.Context, string) (localInstallStore, error) { return nil, openErr }
	var stdout bytes.Buffer
	err := testInstallIn(context.Background(), localPackageOptions{}, open, &stdout, base)
	if !errors.Is(err, openErr) || stdout.Len() != 0 {
		t.Fatalf("testInstallIn() error = %v, output = %q", err, stdout.String())
	}
	assertDirEmpty(t, base)
}

func TestTestInstallInPrepareFailure(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	prepareErr := errors.New("prepare failed")
	var closed bool
	store := &fakeInstallStore{
		prepare: func(ctx context.Context, filename string, policy install.Policy) (*install.Prepared, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("prepare did not receive deadline")
			}
			if filename != "fixture.nspp" || policy.Host.APIVersion != 3 || policy.Host.NSGoVersion != "1.2.3" ||
				!slices.Equal(policy.Host.Capabilities, []string{"network"}) {
				t.Error("prepare did not receive explicit package and host policy")
			}
			return nil, prepareErr
		},
		close: func() error { closed = true; return nil },
	}
	open := func(context.Context, string) (localInstallStore, error) { return store, nil }
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	err := testInstallIn(ctx, localPackageOptions{checkOptions: checkOptions{
		filename: "fixture.nspp", hostAPIVersion: 3, nsgoVersion: "1.2.3", capabilities: []string{"network"},
	}}, open, io.Discard, base)
	if !errors.Is(err, prepareErr) || !closed {
		t.Fatalf("testInstallIn() error = %v, closed = %v", err, closed)
	}
	assertDirEmpty(t, base)
}

// TestCommitTestPackageReleasesFailedPrepared 验证错误返回中的资源也会被释放，不进入 Commit。
func TestCommitTestPackageReleasesFailedPrepared(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	prepareErr := errors.New("injected preparation failure")
	var prepared *install.Prepared
	var directory string
	store := &fakeInstallStore{
		prepare: func(ctx context.Context, filename string, policy install.Policy) (*install.Prepared, error) {
			owner, err := install.Prepare(ctx, filename, parent, policy)
			if err != nil {
				return owner, err
			}
			prepared, directory = owner, owner.Directory()
			t.Cleanup(func() {
				if err := owner.Close(); err != nil {
					t.Errorf("释放隔离 Prepared: %v", err)
				}
			})

			return owner, prepareErr
		},
	}
	record, err := commitTestPackage(context.Background(), store, validTestPackage(t), newDevPolicy(1, "0.5.0", nil), "", "")
	if !errors.Is(err, prepareErr) || record.TransactionID != "" || prepared == nil {
		t.Fatalf("准备失败未原样报告: record=%+v error=%v owner=%v", record, err, prepared != nil)
	}
	if prepared.Directory() != "" {
		t.Fatalf("准备失败返回的资源未释放: %q", prepared.Directory())
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("准备失败后隔离暂存仍存在: %v", err)
	}
	assertDirEmpty(t, parent)
}

func TestTestInstallInCancellation(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	open := func(context.Context, string) (localInstallStore, error) {
		t.Fatal("canceled operation opened a store")
		return nil, nil
	}
	err := testInstallIn(ctx, localPackageOptions{}, open, io.Discard, base)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("testInstallIn() error = %v, want context.Canceled", err)
	}
	assertDirEmpty(t, base)
}

func TestShouldRetainInstall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "ordinary error", err: errors.New("ordinary"), want: false},
		{name: "not committed", err: &install.CommitError{State: install.CommitNotCommitted, Err: errors.New("before publish")}, want: false},
		{name: "uncertain", err: &install.CommitError{State: install.CommitUncertain, Err: errors.New("unknown")}, want: true},
		{name: "published cleanup failure", err: &install.CommitError{State: install.CommitPublished, Committed: true, Err: errors.New("cleanup")}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			wrapped := errors.Join(errors.New("context"), tt.err)
			if got := shouldRetainInstall(wrapped); got != tt.want {
				t.Fatalf("shouldRetainInstall() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestTestInstallInReopensAndUpdatesEnabledRecords 验证首装及更新重开后的启用状态、旧版本和清理结果。
func TestTestInstallInReopensAndUpdatesEnabledRecords(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "windows" {
		t.Skip("安装演练所用 Store 仅在 Windows 实现")
	}
	firstPackage := validTestPackage(t)
	updatedManifest := strings.Replace(testManifestJSON(), `"version":"1.0.0"`, `"version":"2.0.0"`, 1)
	updatedPackage := writeTestPackage(t, map[string]string{
		"manifest.json": updatedManifest,
		"bundle.js":     "not executed",
	})
	parent := t.TempDir()
	var first, updated catalog.Record
	var oldVersionRetained bool
	opened := 0
	open := func(ctx context.Context, root string) (localInstallStore, error) {
		opened++
		store, err := install.OpenStore(ctx, root)
		if err != nil {
			return nil, err
		}
		if opened > 1 {
			var ok bool
			var record catalog.Record
			record, ok = store.Lookup("dev.example.check")
			if !ok {
				_ = store.Close()
				return nil, errors.New("reopened store is missing the installed fixture")
			}
			if opened == 2 {
				first = record
			} else {
				updated = record
				info, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(first.Directory)))
				oldVersionRetained = statErr == nil && info.IsDir()
			}
		}
		return store, nil
	}
	var output bytes.Buffer
	err := testInstallIn(t.Context(), localPackageOptions{
		checkOptions: checkOptions{filename: firstPackage, hostAPIVersion: 1, nsgoVersion: "0.5.0"},
		update:       updatedPackage,
	}, open, &output, parent)
	if err != nil {
		t.Fatalf("testInstallIn() error = %v", err)
	}
	if !first.Enabled || !updated.Enabled || first.Manifest.Version != "1.0.0" ||
		updated.Manifest.Version != "2.0.0" || first.TransactionID == updated.TransactionID ||
		first.Manifest.ID != updated.Manifest.ID || !oldVersionRetained {
		t.Fatalf("reopened install/update records: first=%+v updated=%+v old retained=%v",
			first, updated, oldVersionRetained)
	}
	if opened != 3 || !strings.Contains(output.String(), "首装已启用") ||
		!strings.Contains(output.String(), "更新保留该状态") || !strings.Contains(output.String(), "临时文件已清理") {
		t.Fatalf("store reopen/output = %d / %q", opened, output.String())
	}
	assertDirEmpty(t, parent)
}

// TestTestInstallInUpdateIdentityFailureCleansTemporaryRoot 验证不同 ID 的更新被拒绝且临时根正常回收。
func TestTestInstallInUpdateIdentityFailureCleansTemporaryRoot(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "windows" {
		t.Skip("安装演练所用 Store 仅在 Windows 实现")
	}
	firstPackage := validTestPackage(t)
	otherManifest := strings.Replace(testManifestJSON(), `"id":"dev.example.check"`, `"id":"dev.example.other"`, 1)
	otherPackage := writeTestPackage(t, map[string]string{
		"manifest.json": otherManifest,
		"bundle.js":     "not executed",
	})
	parent := t.TempDir()
	var committed catalog.Record
	storeWrapper := func(ctx context.Context, root string) (localInstallStore, error) {
		store, err := install.OpenStore(ctx, root)
		if err != nil {
			return nil, err
		}
		return &captureInstallCommit{localInstallStore: store, committed: &committed}, nil
	}
	var output bytes.Buffer
	err := testInstallIn(t.Context(), localPackageOptions{
		checkOptions: checkOptions{filename: firstPackage, hostAPIVersion: 1, nsgoVersion: "0.5.0"},
		update:       otherPackage,
	}, storeWrapper, &output, parent)
	if err == nil || output.Len() != 0 || !strings.Contains(err.Error(), "同一插件 ID") {
		t.Fatalf("mismatched update package result = %v / %q", err, output.String())
	}
	if !committed.Enabled || committed.Manifest.ID != "dev.example.check" {
		t.Fatalf("initial commit was not retained as enabled metadata: %+v", committed)
	}
	assertDirEmpty(t, parent)
}

type captureInstallCommit struct {
	localInstallStore
	committed *catalog.Record
}

func (store *captureInstallCommit) Commit(ctx context.Context, prepared *install.Prepared,
	expectedTransactionID string,
) (install.CommitResult, error) {
	result, err := store.localInstallStore.Commit(ctx, prepared, expectedTransactionID)
	if err == nil && result.Committed {
		*store.committed = result.Record.Clone()
	}
	return result, err
}

// TestTestInstallInRejectsUnexpectedDisabledFirstInstall 验证过时的首装禁用结果不能被报告为成功。
func TestTestInstallInRejectsUnexpectedDisabledFirstInstall(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "windows" {
		t.Skip("安装演练所用 Store 仅在 Windows 实现")
	}
	filename := validTestPackage(t)
	base := t.TempDir()
	open := func(ctx context.Context, root string) (localInstallStore, error) {
		store, err := install.OpenStore(ctx, root)
		if err != nil {
			return nil, err
		}
		// 仅替换演练边界返回的确认快照，模拟一个不符合首装合同的 writer。
		// 底层隔离 Store 保持真实、打开状态，并由外层 Closer 正常关闭。
		return &disabledCommitInstallStore{localInstallStore: store}, nil
	}
	var output bytes.Buffer
	err := testInstallIn(t.Context(), localPackageOptions{checkOptions: checkOptions{
		filename: filename, hostAPIVersion: 1, nsgoVersion: "0.5.0",
	}}, open, &output, base)
	if err == nil || output.Len() != 0 || !strings.Contains(err.Error(), "首次安装演练应遵循默认启用策略") {
		t.Fatalf("unexpected disabled first install was not rejected honestly: %v / %q", err, output.String())
	}
	entries, readErr := os.ReadDir(base)
	if readErr != nil || len(entries) != 1 {
		t.Fatalf("unverified committed record must be retained for diagnosis: %v, %v", entries, readErr)
	}
}

type disabledCommitInstallStore struct{ localInstallStore }

func (store *disabledCommitInstallStore) Commit(ctx context.Context, prepared *install.Prepared,
	expectedTransactionID string,
) (install.CommitResult, error) {
	result, err := store.localInstallStore.Commit(ctx, prepared, expectedTransactionID)
	if err == nil && result.Committed {
		result.Record.Enabled = false
	}
	return result, err
}

func TestReleaseTestInstall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		closeErr error
		retain   bool
	}{
		{name: "close before cleanup"},
		{name: "close failure preserves files", closeErr: errors.New("close failed")},
		{name: "explicit retained state", retain: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			base := t.TempDir()
			name := "owned"
			dir := filepath.Join(base, name)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			parent, err := os.OpenRoot(base)
			if err != nil {
				t.Fatal(err)
			}
			store := &fakeInstallStore{close: func() error {
				if _, err := os.Stat(dir); err != nil {
					t.Errorf("files removed before store close: %v", err)
				}
				return tt.closeErr
			}}
			err = releaseTestInstall(parent, name, store, tt.retain)
			if tt.closeErr != nil && !errors.Is(err, tt.closeErr) {
				t.Fatalf("releaseTestInstall() error = %v, want close error", err)
			}
			if tt.closeErr == nil && err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(dir)
			if tt.retain || tt.closeErr != nil {
				if statErr != nil {
					t.Fatalf("retained directory missing: %v", statErr)
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("temporary directory not removed: %v", statErr)
			}
		})
	}
}
