package installflow

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// requireWindowsStore 跳过非 Windows 环境，避免把平台不支持当成根检查结果。
func requireWindowsStore(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("install.Store 仅在 Windows 实现")
	}
}

// openTestPluginStore 打开测试安装根，并在清理阶段幂等关闭。
func openTestPluginStore(t *testing.T, dataDir string) *install.Store {
	t.Helper()

	store, err := OpenLocalStore(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("OpenLocalStore(%q) error = %v", dataDir, err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	})

	return store
}

// TestDefaultPolicyContract 固定本轮宿主兼容基线与归档限额。
func TestDefaultPolicyContract(t *testing.T) {
	policy := DefaultPolicy()
	limits := policy.Limits

	cases := []struct {
		name string
		got  int64
		want int64
	}{
		{"ArchiveBytes", limits.ArchiveBytes, 256 << 20},
		{"DirectoryReadBytes", limits.DirectoryReadBytes, 8 << 20},
		{"FileBytes", limits.FileBytes, 128 << 20},
		{"TotalBytes", limits.TotalBytes, 512 << 20},
		{"ManifestBytes", policy.ManifestBytes, 256 << 10},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	if limits.Entries != 4096 {
		t.Errorf("Limits.Entries = %d, want 4096", limits.Entries)
	}
	if limits.PathBytes != 512 {
		t.Errorf("Limits.PathBytes = %d, want 512", limits.PathBytes)
	}
	if limits.Depth != 20 {
		t.Errorf("Limits.Depth = %d, want 20", limits.Depth)
	}
	if limits.CompressionRatio != 1000 {
		t.Errorf("Limits.CompressionRatio = %d, want 1000", limits.CompressionRatio)
	}
	if policy.Host.APIVersion != 1 {
		t.Errorf("Host.APIVersion = %d, want 1", policy.Host.APIVersion)
	}
	if policy.Host.NSGoVersion != "0.5.0" {
		t.Errorf("Host.NSGoVersion = %q, want %q", policy.Host.NSGoVersion, "0.5.0")
	}
	if policy.Host.Capabilities == nil {
		t.Error("Host.Capabilities = nil, want empty slice")
	}
	if len(policy.Host.Capabilities) != 0 {
		t.Errorf("Host.Capabilities = %v, want empty", policy.Host.Capabilities)
	}
}

// TestDefaultPolicyReturnsIndependentCopies 验证调用方修改副本
// 不会污染后续调用或共享可变切片。
func TestDefaultPolicyReturnsIndependentCopies(t *testing.T) {
	first := DefaultPolicy()
	second := DefaultPolicy()

	first.Limits.ArchiveBytes = 1
	first.Host.NSGoVersion = "changed"
	first.Host.Capabilities = append(first.Host.Capabilities, "filesystem")

	if second.Limits.ArchiveBytes != 256<<20 {
		t.Errorf("second.Limits.ArchiveBytes = %d, want %d", second.Limits.ArchiveBytes, 256<<20)
	}
	if second.Host.NSGoVersion != "0.5.0" {
		t.Errorf("second.Host.NSGoVersion = %q, want %q", second.Host.NSGoVersion, "0.5.0")
	}
	if len(second.Host.Capabilities) != 0 {
		t.Errorf("second.Host.Capabilities = %v, want empty", second.Host.Capabilities)
	}
}

// TestOpenLocalStoreCreatesAndReleasesFixedRoot 验证固定 plugins 目录
// 的创建、真实 Store 打开以及关闭后的锁释放。
func TestOpenLocalStoreCreatesAndReleasesFixedRoot(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	store := openTestPluginStore(t, dataDir)

	pluginDir := filepath.Join(dataDir, storeDirname)
	info, err := os.Lstat(pluginDir)
	if err != nil {
		t.Fatalf("Lstat(%q) error = %v", pluginDir, err)
	}
	if !info.IsDir() {
		t.Fatalf("Lstat(%q).IsDir() = false, want true", pluginDir)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}

	// 关闭后应释放写入锁，第二次打开必须成功。
	reopened, err := OpenLocalStore(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("reopen after Close error = %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("reopened Close() error = %v", err)
	}
}

// TestOpenLocalStorePreservesExistingRoot 验证已有安装根中的哨兵文件
// 在打开和关闭后保持不变，不接管、不删除未知目录内容。
func TestOpenLocalStorePreservesExistingRoot(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	pluginDir := filepath.Join(dataDir, storeDirname)
	if err := os.Mkdir(pluginDir, 0o700); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", pluginDir, err)
	}
	sentinel := filepath.Join(pluginDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", sentinel, err)
	}

	store := openTestPluginStore(t, dataDir)
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}

	content, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", sentinel, err)
	}
	if string(content) != "keep me" {
		t.Errorf("sentinel content = %q, want %q", content, "keep me")
	}
}

// TestOpenLocalStorePreCanceledCreatesNothing 验证预取消调用不创建根。
func TestOpenLocalStorePreCanceledCreatesNothing(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := OpenLocalStore(ctx, dataDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenLocalStore() error = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("plugins Lstat() error = %v, want fs.ErrNotExist", err)
	}
}

// TestOpenLocalStorePreStoppedKeepsCancellation 验证预取消、超时不附加目录错误。
// 即使安装目录本身尚未存在，也应先返回 context 原因且不创建 plugins。
func TestOpenLocalStorePreStoppedKeepsCancellation(t *testing.T) {
	requireWindowsStore(t)

	for _, tc := range []struct {
		name    string
		context func() (context.Context, context.CancelFunc)
		want    error
		message string
		isError bool
	}{
		{
			name: "canceled",
			context: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				return ctx, cancel
			},
			want: context.Canceled, message: MessageCanceled,
		},
		{
			name: "deadline",
			context: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Unix(0, 0))
			},
			want: context.DeadlineExceeded, message: MessageTimeout, isError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.context()
			defer cancel()
			dataDir := t.TempDir()
			for _, target := range []string{dataDir, filepath.Join(dataDir, "missing")} {
				_, err := OpenLocalStore(ctx, target)
				if !errors.Is(err, tc.want) || errors.Is(err, errInvalidPluginDataDir) {
					t.Fatalf("OpenLocalStore() error = %v, want context reason without directory context", err)
				}
				phase, message, isError, blocked := failureState(err)
				if phase != Idle || message != tc.message || isError != tc.isError || blocked {
					t.Fatalf("failureState() = %q/%q/error %v/blocked %v, want context classification",
						phase, message, isError, blocked)
				}
				if _, err := os.Lstat(filepath.Join(target, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("plugins Lstat() error = %v, want fs.ErrNotExist", err)
				}
			}
		})
	}
}

// TestOpenLocalStoreStoreErrorsKeepContext 固定 install.OpenStore 返回边界。
// 加锁失败不能附加目录哨兵；释放锁后应能重开，证明未遗留验证句柄。
func TestOpenLocalStoreStoreErrorsKeepContext(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	store := openTestPluginStore(t, dataDir)
	_, err := OpenLocalStore(t.Context(), dataDir)
	if !errors.Is(err, install.ErrStoreLocked) || errors.Is(err, errInvalidPluginDataDir) {
		t.Fatalf("OpenLocalStore() error = %v, want Store lock reason without directory context", err)
	}
	phase, message, isError, blocked := failureState(err)
	if phase != Unavailable || message != MessageInstallLocked || !isError || blocked {
		t.Fatalf("failureState() = %q/%q/error %v/blocked %v, want unavailable/locked/true/false",
			phase, message, isError, blocked)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}
	reopened := openTestPluginStore(t, dataDir)
	if err := reopened.Close(); err != nil {
		t.Fatalf("reopened Store.Close() error = %v", err)
	}
}

// TestOpenLocalStoreRejectsSameNameFile 验证同名普通文件不会被接管。
func TestOpenLocalStoreRejectsSameNameFile(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	pluginPath := filepath.Join(dataDir, storeDirname)
	if err := os.WriteFile(pluginPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", pluginPath, err)
	}

	_, err := OpenLocalStore(context.Background(), dataDir)
	if !errors.Is(err, errInvalidPluginDataDir) {
		t.Fatalf("OpenLocalStore() error = %v, want errInvalidPluginDataDir", err)
	}
	content, readErr := os.ReadFile(pluginPath)
	if readErr != nil {
		t.Fatalf("ReadFile(%q) error = %v", pluginPath, readErr)
	}
	if string(content) != "not a directory" {
		t.Errorf("same-name file content = %q, want unchanged", content)
	}
}

// TestOpenLocalStoreRejectsInvalidDataDir 验证相对、缺失和普通文件
// 路径都不会被当作已存在的数据目录。
func TestOpenLocalStoreRejectsInvalidDataDir(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	missing := filepath.Join(dataDir, "missing")
	regular := filepath.Join(dataDir, "regular")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", regular, err)
	}

	cases := []struct {
		name    string
		dataDir string
	}{
		{"empty", ""},
		{"relative", "relative-data-dir"},
		{"missing", missing},
		{"file", regular},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := OpenLocalStore(context.Background(), tc.dataDir); !errors.Is(err, errInvalidPluginDataDir) {
				t.Fatalf("OpenLocalStore(%q) error = %v, want errInvalidPluginDataDir", tc.dataDir, err)
			}
		})
	}
}

// TestOpenLocalStoreRejectsSymlinkDataDir 验证链接目录不被当作数据根；
// 缺少创建符号链接权限时明确跳过。
func TestOpenLocalStoreRejectsSymlinkDataDir(t *testing.T) {
	requireWindowsStore(t)

	realDir := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "data-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("创建符号链接权限缺失: %v", err)
	}

	if _, err := OpenLocalStore(context.Background(), link); !errors.Is(err, errInvalidPluginDataDir) {
		t.Fatalf("OpenLocalStore(link) error = %v, want errInvalidPluginDataDir", err)
	}
	if _, err := os.Lstat(filepath.Join(realDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("target plugins Lstat() error = %v, want fs.ErrNotExist", err)
	}
}

// TestOpenLocalStoreRejectsSymlinkPlugins 验证已有的链接 plugins 子目录
// 不被跟随或替换；缺少符号链接权限时明确跳过。
func TestOpenLocalStoreRejectsSymlinkPlugins(t *testing.T) {
	requireWindowsStore(t)

	dataDir := t.TempDir()
	target := filepath.Join(dataDir, "elsewhere")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", target, err)
	}
	if err := os.WriteFile(filepath.Join(target, "sentinel.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("WriteFile(sentinel) error = %v", err)
	}
	pluginPath := filepath.Join(dataDir, storeDirname)
	if err := os.Symlink(target, pluginPath); err != nil {
		t.Skipf("创建符号链接权限缺失: %v", err)
	}

	if _, err := OpenLocalStore(context.Background(), dataDir); !errors.Is(err, errInvalidPluginDataDir) {
		t.Fatalf("OpenLocalStore() error = %v, want errInvalidPluginDataDir", err)
	}
	if _, err := os.Lstat(filepath.Join(target, "sentinel.txt")); err != nil {
		t.Fatalf("target sentinel Lstat() error = %v, want preserved", err)
	}
}

// TestOpenLocalStoreUnsupportedPlatform 验证非 Windows 明确沿用既有哨兵。
func TestOpenLocalStoreUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 已实现 Store")
	}

	dataDir := t.TempDir()
	if _, err := OpenLocalStore(context.Background(), dataDir); !errors.Is(err, install.ErrUnsupportedPlatform) {
		t.Fatalf("OpenLocalStore() error = %v, want install.ErrUnsupportedPlatform", err)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("plugins Lstat() error = %v, want fs.ErrNotExist", err)
	}
}

// TestOptionsWiring 验证冻结的注入结构可直接接本地默认实现。
func TestOptionsWiring(t *testing.T) {
	options := Options{
		Policy:    DefaultPolicy(),
		OpenStore: OpenLocalStore,
	}
	if options.Policy.Host.NSGoVersion != "0.5.0" {
		t.Errorf("Policy.Host.NSGoVersion = %q, want %q", options.Policy.Host.NSGoVersion, "0.5.0")
	}
	if options.OpenStore == nil {
		t.Fatal("OpenStore = nil, want OpenLocalStore")
	}
}
