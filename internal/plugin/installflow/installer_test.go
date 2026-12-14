package installflow

import (
	stdzip "archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

const testID = "dev.example.demo"

// testManifest 生成最小合法清单；capabilities 用于验证兼容性和深复制。
func testManifest(version string, withCapability bool) string {
	capabilities := "[]"
	if withCapability {
		capabilities = `["clipboard.read"]`
	}

	return fmt.Sprintf(`{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": %q,
  "name": "Worker Demo",
  "version": %q,
  "entry": "bundle.js",
  "icon": "assets/icon.png",
  "hostApiVersion": 1,
  "runtime": {"nsgo": "0.5.0"},
  "capabilities": %s
}`, testID, version, capabilities)
}

// testPackage 在内存中生成 .nspp 小包并写入隔离目录。
func testPackage(t *testing.T, dir, name, version string, withCapability bool) string {
	t.Helper()

	entries := []struct {
		name string
		data []byte
	}{
		{name: "manifest.json", data: []byte(testManifest(version, withCapability))},
		{name: "bundle.js", data: []byte("console.log('" + version + "');")},
		{name: "assets/icon.png", data: []byte("PNG-" + version)},
	}

	var buffer bytes.Buffer
	writer := stdzip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &stdzip.FileHeader{Name: entry.name, Method: stdzip.Deflate}
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("CreateHeader(%q) error = %v", entry.name, err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write %q error = %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", name, err)
	}

	return path
}

func migrationTestManifest(version string, schema uint32) string {
	entry := ""
	if schema > 1 {
		entry = `, "dataMigrationEntry": "migrate", "entries": [{"code": "migrate", "title": "迁移", "mode": "none"}]`
	}

	return fmt.Sprintf(`{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": %q,
  "name": "Migration Demo",
  "version": %q,
  "entry": "bundle.js",
  "hostApiVersion": 1,
  "runtime": {"nsgo": "0.5.0"},
  "capabilities": ["plugin.storage"],
  "dataSchemaVersion": %d%s
}`, testID, version, schema, entry)
}

func migrationTestPackage(t *testing.T, dir, name, version string, schema uint32) string {
	t.Helper()
	entries := []struct {
		name string
		data []byte
	}{
		{name: "manifest.json", data: []byte(migrationTestManifest(version, schema))},
		{name: "bundle.js", data: []byte("console.log('" + version + "');")},
	}
	var buffer bytes.Buffer
	writer := stdzip.NewWriter(&buffer)
	for _, entry := range entries {
		file, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("Create(%q) error = %v", entry.name, err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write %q error = %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buffer.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", name, err)
	}

	return path
}

func migrationTestOptions(run func(context.Context, *install.Session) (*pluginstorage.DataMigration, func(), error)) Options {
	options := testOptions()
	options.Policy.Host.Capabilities = append(options.Policy.Host.Capabilities, "plugin.storage")
	options.RunDataMigration = run

	return options
}

// testPolicy 支持测试清单中的 clipboard.read。
func testPolicy() install.Policy {
	return install.Policy{
		Limits: archive.Limits{
			ArchiveBytes:       1 << 20,
			DirectoryReadBytes: 1 << 20,
			Entries:            64,
			PathBytes:          512,
			Depth:              16,
			FileBytes:          1 << 20,
			TotalBytes:         1 << 20,
			CompressionRatio:   1000,
		},
		ManifestBytes: 1 << 16,
		Host: manifest.Host{
			APIVersion:   1,
			NSGoVersion:  "0.5.0",
			Capabilities: []string{"clipboard.read"},
		},
	}
}

// testOptions 返回接真实本地 Store 的注入依赖。
func testOptions() Options {
	return Options{Policy: testPolicy(), OpenStore: OpenLocalStore}
}

// pluginInstallRecorder 收集发布快照；回调自身不阻塞 worker。
type pluginInstallRecorder struct {
	mu     sync.Mutex
	states []State
}

func (r *pluginInstallRecorder) record(state State) {
	r.mu.Lock()
	r.states = append(r.states, state.Clone())
	r.mu.Unlock()
}

func (r *pluginInstallRecorder) snapshot() []State {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]State(nil), r.states...)
}

// requireWindows 跳过没有 Store 实现的平台。
func requireWindows(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "windows" {
		t.Skip("install.Store 仅在 Windows 实现")
	}
}

// newTestInstaller 创建实例并在测试结束时幂等关闭。
func newTestInstaller(t *testing.T, ctx context.Context, dataDir string,
	options Options,
) (*Installer, *pluginInstallRecorder) {
	t.Helper()

	recorder := &pluginInstallRecorder{}
	installer := New(ctx, dataDir, options, recorder.record)
	t.Cleanup(func() {
		if err := installer.Close(); err != nil {
			t.Errorf("Installer.Close() error = %v", err)
		}
	})

	return installer, recorder
}

// waitForState 轮询展示快照直到条件成立。
func waitForState(t *testing.T, installer *Installer, description string,
	predicate func(State) bool,
) State {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for {
		current := installer.Snapshot()
		if predicate(current) {
			return current
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %s 超时，最后状态: %+v", description, current)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestPluginWorkerFirstRefreshOpensRootLazily 验证构造不触碰磁盘，首次刷新才建根。
func TestPluginWorkerFirstRefreshOpensRootLazily(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	pluginDir := filepath.Join(dataDir, storeDirname)
	if _, err := os.Lstat(pluginDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("构造前 plugins Lstat() error = %v, want fs.ErrNotExist", err)
	}

	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())
	initial := installer.Snapshot()
	if initial.Phase != Idle {
		t.Fatalf("初始 phase = %q, want idle", initial.Phase)
	}
	if len(initial.Records) != 0 {
		t.Fatalf("初始 Records = %+v, want empty", initial.Records)
	}
	if _, err := os.Lstat(pluginDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("构造后 plugins Lstat() error = %v, want no disk I/O", err)
	}

	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	waitForState(t, installer, "首次刷新打开安装根", func(state State) bool {
		if state.Phase != Idle {
			return false
		}
		_, err := os.Lstat(pluginDir)

		return err == nil
	})
}

// TestPluginWorkerUnconfiguredIsUnavailable 验证未注入 OpenStore 时明确不可用。
func TestPluginWorkerUnconfiguredIsUnavailable(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	installer, _ := newTestInstaller(t, context.Background(), dataDir, Options{})
	state := installer.Snapshot()
	if state.Phase != Unavailable || state.Message != MessageInstallConfig {
		t.Fatalf("unconfigured state = %+v, want unavailable/config", state)
	}
	if err := installer.Prepare(filepath.Join(dataDir, "demo.nspp")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Prepare() error = %v, want ErrUnavailable", err)
	}
	if err := installer.Refresh(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Refresh() error = %v, want ErrUnavailable", err)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unconfigured installer touched disk: %v", err)
	}
}

// TestPluginWorkerUnavailableReasons 验证后台打开失败保留具体分类，不发布半成品预览。
func TestPluginWorkerUnavailableReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		message string
	}{
		{name: "locked", err: install.ErrStoreLocked, message: MessageInstallLocked},
		{name: "directory", err: errInvalidPluginDataDir, message: MessageInstallDirectory},
		{name: "metadata", err: install.ErrInvalidMetadata, message: MessageInstallMetadata},
		{name: "platform", err: install.ErrUnsupportedPlatform, message: MessageInstallPlatform},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options := testOptions()
			options.OpenStore = func(context.Context, string) (*install.Store, error) {
				return nil, fmt.Errorf(`D:\private\plugins: %w`, tc.err)
			}
			installer, _ := newTestInstaller(t, t.Context(), t.TempDir(), options)
			if err := installer.Refresh(); err != nil {
				t.Fatalf("Refresh() error = %v", err)
			}
			state := waitForState(t, installer, "具体不可用原因", func(state State) bool {
				return state.Revision >= 2 && state.Error && !state.Busy()
			})
			if state.Phase != Unavailable || state.Message != tc.message || state.RecoveryRequired || state.Preview != nil {
				t.Fatalf("打开失败改变不可用合同：%+v", state)
			}
		})
	}
}

// TestPluginWorkerLocalRootFailureReasons 用真实隔离目录复验锁占用及同名文件阻挡。
// 不删除锁文件或接管已有路径，失败后保留测试现场。
func TestPluginWorkerLocalRootFailureReasons(t *testing.T) {
	t.Parallel()
	requireWindows(t)
	for _, tc := range []struct {
		name    string
		message string
		prepare func(*testing.T, string)
	}{
		{
			name: "locked root", message: MessageInstallLocked,
			prepare: func(t *testing.T, dataDir string) {
				store, err := OpenLocalStore(t.Context(), dataDir)
				if err != nil {
					t.Fatalf("打开隔离根: %v", err)
				}
				t.Cleanup(func() {
					if err := store.Close(); err != nil {
						t.Errorf("关闭隔离根: %v", err)
					}
				})
			},
		},
		{
			name: "file blocks root", message: MessageInstallDirectory,
			prepare: func(t *testing.T, dataDir string) {
				filename := filepath.Join(dataDir, storeDirname)
				evidence := []byte("keep existing file")
				if err := os.WriteFile(filename, evidence, 0o600); err != nil {
					t.Fatalf("准备同名文件: %v", err)
				}
				t.Cleanup(func() {
					got, err := os.ReadFile(filename)
					if err != nil || !bytes.Equal(got, evidence) {
						t.Errorf("目录打开失败改变了同名文件: data=%q, error=%v", got, err)
					}
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			tc.prepare(t, dataDir)
			installer, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
			if err := installer.Refresh(); err != nil {
				t.Fatalf("Refresh() error = %v", err)
			}
			state := waitForState(t, installer, "真实目录失败", func(state State) bool {
				return state.Revision >= 2 && state.Error && !state.Busy()
			})
			if state.Phase != Unavailable || state.Message != tc.message || state.RecoveryRequired || state.Preview != nil {
				t.Fatalf("真实目录失败的分类或阶段不符: %+v", state)
			}
			if err := installer.Prepare(filepath.Join(dataDir, "unused.nspp")); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("不可用后不应接收新包: %v", err)
			}
		})
	}
}

// TestPluginWorkerRecoveryManifestMismatchIsUnavailable 复验真实恢复失败的状态与证据保留。
// 已安装清单与 current 不一致时，刷新或准备都不能误报预览冲突或继续接受安装。
func TestPluginWorkerRecoveryManifestMismatchIsUnavailable(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	installedPackage := testPackage(t, sourceDir, "installed.nspp", "1.0.0", true)
	incomingPackage := testPackage(t, sourceDir, "incoming.nspp", "2.0.0", true)
	seed, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
	if err := seed.Prepare(installedPackage); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	waitForState(t, seed, "预览待安装夹具", func(state State) bool { return state.Phase == Previewing })
	if err := seed.Confirm(); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	completed := waitForState(t, seed, "登记隔离夹具", func(state State) bool { return state.Phase == Complete })
	if completed.Error || len(completed.Records) != 1 {
		t.Fatalf("夹具安装未完成: %+v", completed)
	}
	record := completed.Records[0]
	if err := seed.Close(); err != nil {
		t.Fatalf("关闭夹具安装器: %v", err)
	}

	root := filepath.Join(dataDir, storeDirname)
	versionDir := filepath.Join(root, filepath.FromSlash(record.Directory))
	manifestPath := filepath.Join(versionDir, manifest.Filename)
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("读取已安装清单: %v", err)
	}
	// 保持 ID、版本与清单结构合法，只改变名称，固定与 current 记录不一致的恢复路径。
	changed := bytes.Replace(data, []byte(`"name": "Worker Demo"`), []byte(`"name": "Changed Worker Demo"`), 1)
	if bytes.Equal(data, changed) {
		t.Fatal("未找到待修改的夹具名称")
	}
	if _, err := manifest.Parse(changed); err != nil {
		t.Fatalf("修改后清单应保持合法: %v", err)
	}
	if err := os.WriteFile(manifestPath, changed, 0o644); err != nil {
		t.Fatalf("修改隔离版本清单: %v", err)
	}

	// 固定真实 OpenStore 错误链，避免用输入无效或其它根错误代替恢复冲突。
	store, openErr := OpenLocalStore(t.Context(), dataDir)
	if store != nil {
		if err := store.Close(); err != nil {
			t.Fatalf("关闭意外打开的 Store: %v", err)
		}
		t.Fatal("损坏记录不应成功打开 Store")
	}
	if !errors.Is(openErr, install.ErrRecovery) || !errors.Is(openErr, install.ErrManifestMismatch) {
		t.Fatalf("OpenLocalStore() error = %v, want recovery and manifest mismatch", openErr)
	}

	evidence := make(map[string][]byte)
	for _, filename := range []string{
		filepath.Join(root, testID, "current.json"),
		manifestPath,
		filepath.Join(versionDir, "bundle.js"),
		filepath.Join(versionDir, "assets", "icon.png"),
		incomingPackage,
	} {
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatalf("读取隔离证据: %v", err)
		}
		evidence[filename] = data
	}
	assertEvidence := func(t *testing.T) {
		t.Helper()
		for filename, expected := range evidence {
			got, err := os.ReadFile(filename)
			if err != nil || !bytes.Equal(got, expected) {
				t.Fatalf("恢复失败改变或删除了证据 %q: %v", filename, err)
			}
		}
		versions, err := os.ReadDir(filepath.Join(root, testID, "versions"))
		if err != nil || len(versions) != 1 {
			t.Fatalf("恢复失败改变版本目录: entries=%v, error=%v", versions, err)
		}
		entries, err := os.ReadDir(filepath.Join(root, "staging"))
		if err != nil || len(entries) != 0 {
			t.Fatalf("恢复失败后不应新增暂存: entries=%v, error=%v", entries, err)
		}
	}
	for _, tc := range []struct {
		name  string
		start func(*Installer) error
	}{
		{name: "refresh", start: func(p *Installer) error { return p.Refresh() }},
		{name: "prepare", start: func(p *Installer) error { return p.Prepare(incomingPackage) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installer, _ := newTestInstaller(t, t.Context(), dataDir, testOptions())
			if err := tc.start(installer); err != nil {
				t.Fatalf("首次请求应进入后台恢复检查: %v", err)
			}
			failed := waitForState(t, installer, "恢复失败", func(state State) bool {
				// 打开与失败各发布一次，等待失败快照真正发布后再接收后续动作。
				return state.Revision >= 2 && state.Error && !state.Busy()
			})
			if failed.Phase != Unavailable || failed.Message != MessageInstallRecovery {
				t.Fatalf("恢复失败应报告不可用而非预览冲突: %+v", failed)
			}
			if failed.Preview != nil || failed.RecoveryRequired || len(failed.Records) != 0 {
				t.Fatalf("恢复失败不应发布安装结果或伪造提交不确定: %+v", failed)
			}
			if err := installer.Prepare(incomingPackage); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("后续 Prepare() error = %v, want ErrUnavailable", err)
			}
			if err := installer.Confirm(); !errors.Is(err, ErrNoPreview) {
				t.Fatalf("后续 Confirm() error = %v, want ErrNoPreview", err)
			}
			if err := installer.SetEnabled(record, true); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("后续 SetEnabled() error = %v, want ErrUnavailable", err)
			}
			if state := installer.Snapshot(); state.Revision != failed.Revision {
				t.Fatalf("被拒绝的动作不应发布新状态: %+v", state)
			}
			assertEvidence(t)

			// 显式刷新仍允许重试打开根；证据未修复时继续保持不可用。
			if err := installer.Refresh(); err != nil {
				t.Fatalf("重试 Refresh() error = %v", err)
			}
			retried := waitForState(t, installer, "重试恢复失败", func(state State) bool {
				return state.Revision > failed.Revision && state.Error && !state.Busy()
			})
			if retried.Phase != Unavailable || retried.Message != MessageInstallRecovery {
				t.Fatalf("重试恢复仍应保持不可用: %+v", retried)
			}
			if err := installer.Close(); err != nil {
				t.Fatalf("Installer.Close() error = %v", err)
			}
			assertEvidence(t)
		})
	}
}

// TestPluginWorkerPrepareConfirmAndCancel 覆盖真实小包预览、确认与取消。
func TestPluginWorkerPrepareConfirmAndCancel(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	t.Run("confirm", func(t *testing.T) {
		t.Parallel()

		dataDir := t.TempDir()
		sourceDir := t.TempDir()
		packagePath := testPackage(t, sourceDir, "demo.nspp", "1.0.0", true)
		installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())

		if err := installer.Prepare(packagePath); err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		preview := waitForState(t, installer, "预览", func(state State) bool {
			return state.Phase == Previewing
		})
		if preview.Preview == nil {
			t.Fatal("preview snapshot = nil")
		}
		if preview.Preview.Current != nil {
			t.Fatalf("首次预览 Current = %+v, want nil", preview.Preview.Current)
		}
		if preview.Preview.Manifest.Version != "1.0.0" {
			t.Fatalf("preview version = %q", preview.Preview.Manifest.Version)
		}
		if preview.Preview.Source.Name != "demo.nspp" {
			t.Fatalf("preview source = %+v", preview.Preview.Source)
		}
		if len(preview.Records) != 0 {
			t.Fatalf("确认前 Records = %+v, want empty", preview.Records)
		}
		currentPath := filepath.Join(dataDir, storeDirname, testID, "current.json")
		if _, err := os.Lstat(currentPath); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("确认前 current Lstat() error = %v, want fs.ErrNotExist", err)
		}

		if err := installer.Confirm(); err != nil {
			t.Fatalf("Confirm() error = %v", err)
		}
		completed := waitForState(t, installer, "确认完成", func(state State) bool {
			return state.Phase == Complete
		})
		if completed.Error || completed.RecoveryRequired {
			t.Fatalf("completed state = %+v, want clean success", completed)
		}
		if len(completed.Records) != 1 {
			t.Fatalf("Records = %+v, want one record", completed.Records)
		}
		record := completed.Records[0]
		if record.Manifest.ID != testID || record.Manifest.Version != "1.0.0" {
			t.Fatalf("record = %+v", record)
		}
		if !record.Enabled {
			t.Fatal("first install Enabled = false, want true")
		}
		if _, err := os.Lstat(currentPath); err != nil {
			t.Fatalf("确认后 current Lstat() error = %v", err)
		}
		if completed.Preview != nil {
			t.Fatalf("完成后 Preview = %+v, want nil", completed.Preview)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()

		dataDir := t.TempDir()
		sourceDir := t.TempDir()
		packagePath := testPackage(t, sourceDir, "cancel.nspp", "1.0.0", false)
		installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())

		if err := installer.Prepare(packagePath); err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		waitForState(t, installer, "预览", func(state State) bool {
			return state.Phase == Previewing
		})

		if err := installer.Cancel(); err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		waitForState(t, installer, "取消预览", func(state State) bool {
			return state.Phase == Idle && state.Message == MessageCanceled
		})
		if len(installer.Snapshot().Records) != 0 {
			t.Fatal("取消后出现安装记录")
		}
		currentPath := filepath.Join(dataDir, storeDirname, testID, "current.json")
		if _, err := os.Lstat(currentPath); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("取消后 current Lstat() error = %v, want fs.ErrNotExist", err)
		}
		stagingDir := filepath.Join(dataDir, storeDirname, "staging")
		entries, err := os.ReadDir(stagingDir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("取消后 staging 未清理: entries=%v, err=%v", entries, err)
		}
	})
}

func installTestPackage(t *testing.T, installer *Installer, filename string) State {
	t.Helper()
	if err := installer.Prepare(filename); err != nil {
		t.Fatalf("Prepare(%q) error = %v", filename, err)
	}
	waitForState(t, installer, "预览", func(state State) bool { return state.Phase == Previewing })
	if err := installer.Confirm(); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}

	return waitForState(t, installer, "提交完成", func(state State) bool {
		return state.Phase == Complete
	})
}

func TestPluginWorkerDataMigrationCommit(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	packageDir := t.TempDir()
	first := migrationTestPackage(t, packageDir, "first.nspp", "1.0.0", 1)
	second := migrationTestPackage(t, packageDir, "second.nspp", "2.0.0", 2)
	var calls atomic.Int32
	options := migrationTestOptions(func(ctx context.Context, session *install.Session) (*pluginstorage.DataMigration, func(), error) {
		calls.Add(1)
		migration, err := session.PrepareDataMigration(ctx)
		if err != nil {
			return nil, nil, err
		}
		plugin, err := migration.Plugin()
		if err != nil {
			return migration, nil, err
		}
		if err := plugin.SetItem(ctx, "schema", "2"); err != nil {
			return migration, nil, err
		}

		return migration, nil, nil
	})
	installer, _ := newTestInstaller(t, t.Context(), dataDir, options)
	firstState := installTestPackage(t, installer, first)
	if len(firstState.Records) != 1 || firstState.Records[0].Manifest.DataSchemaVersion != 1 {
		t.Fatalf("first install state = %+v", firstState)
	}
	storage, err := installer.PluginStorage(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.SetItem(t.Context(), "schema", "1"); err != nil {
		t.Fatal(err)
	}
	previousTransaction := firstState.Records[0].TransactionID

	if err := installer.Prepare(second); err != nil {
		t.Fatalf("Prepare(update) error = %v", err)
	}
	waitForState(t, installer, "更新预览", func(state State) bool {
		return state.Phase == Previewing && state.Preview != nil && state.Preview.Current != nil
	})
	if err := installer.Confirm(); err != nil {
		t.Fatalf("Confirm(update) error = %v", err)
	}
	completed := waitForState(t, installer, "迁移提交完成", func(state State) bool {
		return state.Phase == Complete
	})
	if completed.Error || len(completed.Records) != 1 || completed.Records[0].Manifest.Version != "2.0.0" ||
		completed.Records[0].TransactionID == previousTransaction || calls.Load() != 1 {
		t.Fatalf("migration commit state = %+v, calls = %d", completed, calls.Load())
	}
	if value, found, err := storage.GetItem(t.Context(), "schema"); err != nil || !found || value != "2" {
		t.Fatalf("migrated storage = (%q, %v, %v)", value, found, err)
	}
}

func TestPluginWorkerDataMigrationUnavailablePreservesCurrent(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	packageDir := t.TempDir()
	first := migrationTestPackage(t, packageDir, "first.nspp", "1.0.0", 1)
	second := migrationTestPackage(t, packageDir, "second.nspp", "2.0.0", 2)
	installer, _ := newTestInstaller(t, t.Context(), dataDir, migrationTestOptions(nil))
	firstState := installTestPackage(t, installer, first)
	storage, err := installer.PluginStorage(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.SetItem(t.Context(), "schema", "1"); err != nil {
		t.Fatal(err)
	}
	previous := firstState.Records[0]

	if err := installer.Prepare(second); err != nil {
		t.Fatal(err)
	}
	preview := waitForState(t, installer, "更新预览", func(state State) bool { return state.Phase == Previewing })
	if err := installer.Confirm(); err != nil {
		t.Fatal(err)
	}
	failed := waitForState(t, installer, "迁移不可用", func(state State) bool {
		return state.Revision > preview.Revision && !state.Busy() && state.Preview == nil
	})
	if failed.Phase != Idle || !failed.Error || failed.Message != MessageMigrationUnavailable ||
		len(failed.Records) != 1 || failed.Records[0].TransactionID != previous.TransactionID {
		t.Fatalf("migration unavailable state = %+v", failed)
	}
	if value, found, err := storage.GetItem(t.Context(), "schema"); err != nil || !found || value != "1" {
		t.Fatalf("original storage after unavailable migration = (%q, %v, %v)", value, found, err)
	}
}

func TestPluginWorkerDataMigrationFailureRollsBackTemporaryData(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	packageDir := t.TempDir()
	first := migrationTestPackage(t, packageDir, "first.nspp", "1.0.0", 1)
	second := migrationTestPackage(t, packageDir, "second.nspp", "2.0.0", 2)
	injected := errors.New("injected migration failure")
	options := migrationTestOptions(func(ctx context.Context, session *install.Session) (*pluginstorage.DataMigration, func(), error) {
		migration, err := session.PrepareDataMigration(ctx)
		if err != nil {
			return nil, nil, err
		}
		plugin, err := migration.Plugin()
		if err != nil {
			return migration, nil, err
		}
		if err := plugin.SetItem(ctx, "schema", "temporary"); err != nil {
			return migration, nil, err
		}

		return migration, nil, injected
	})
	installer, _ := newTestInstaller(t, t.Context(), dataDir, options)
	firstState := installTestPackage(t, installer, first)
	storage, err := installer.PluginStorage(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.SetItem(t.Context(), "schema", "1"); err != nil {
		t.Fatal(err)
	}

	if err := installer.Prepare(second); err != nil {
		t.Fatal(err)
	}
	preview := waitForState(t, installer, "更新预览", func(state State) bool { return state.Phase == Previewing })
	if err := installer.Confirm(); err != nil {
		t.Fatal(err)
	}
	failed := waitForState(t, installer, "迁移执行失败", func(state State) bool {
		return state.Revision > preview.Revision && !state.Busy() && state.Preview == nil
	})
	if failed.Phase != Idle || !failed.Error || len(failed.Records) != 1 ||
		failed.Records[0].TransactionID != firstState.Records[0].TransactionID {
		t.Fatalf("migration failure state = %+v", failed)
	}
	if value, found, err := storage.GetItem(t.Context(), "schema"); err != nil || !found || value != "1" {
		t.Fatalf("original storage after failed migration = (%q, %v, %v)", value, found, err)
	}
}

// TestPluginWorkerRejectsIncompatiblePackage 验证兼容性失败不发布预览。
func TestPluginWorkerRejectsIncompatiblePackage(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	packagePath := testPackage(t, sourceDir, "incompatible.nspp", "1.0.0", true)
	// DefaultPolicy 不声明任何能力，声明的 capability 必须被拒绝。
	options := Options{Policy: DefaultPolicy(), OpenStore: OpenLocalStore}
	installer, _ := newTestInstaller(t, context.Background(), dataDir, options)

	if err := installer.Prepare(packagePath); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	failed := waitForState(t, installer, "兼容性拒绝", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCompatibility
	})
	if !failed.Error {
		t.Fatalf("兼容性失败 Error = false, state = %+v", failed)
	}
	if failed.Preview != nil || len(failed.Records) != 0 {
		t.Fatalf("兼容性失败发布了结果: %+v", failed)
	}
}

// TestPluginWorkerBusyRejectsAdditionalInput 验证单槽忙碌与重复输入。
func TestPluginWorkerBusyRejectsAdditionalInput(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	entered := make(chan struct{})
	var once sync.Once
	options := Options{
		Policy: testPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			once.Do(func() { close(entered) })
			<-ctx.Done()

			return nil, ctx.Err()
		},
	}
	installer, _ := newTestInstaller(t, context.Background(), dataDir, options)

	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh 没有进入后台打开步骤")
	}

	if err := installer.Refresh(); !errors.Is(err, ErrBusy) {
		t.Fatalf("重复 Refresh() error = %v, want ErrBusy", err)
	}
	if err := installer.Prepare(filepath.Join(dataDir, "demo.nspp")); !errors.Is(err, ErrBusy) {
		t.Fatalf("忙碌时 Prepare() error = %v, want ErrBusy", err)
	}
	if err := installer.Confirm(); !errors.Is(err, ErrBusy) {
		t.Fatalf("忙碌时 Confirm() error = %v, want ErrBusy", err)
	}

	// 取消越过忙碌状态，打开步骤按 context 结束。
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	waitForState(t, installer, "取消忙碌刷新", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCanceled
	})
}

// TestPluginWorkerRejectsSecondPackageDuringPreview 验证已有预览时拒绝另一包。
// TestPluginWorkerRejectsIdentityMismatch 验证市场目录身份与包内清单不一致时拒绝预览。
func TestPluginWorkerRejectsIdentityMismatch(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir, sourceDir := t.TempDir(), t.TempDir()
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())
	packagePath := testPackage(t, sourceDir, "identity.nspp", "1.0.0", false)

	if err := installer.PrepareExpected(packagePath, "", ""); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("PrepareExpected(empty identity) error = %v, want ErrIdentityMismatch", err)
	}
	if err := installer.PrepareExpected(packagePath, testID, "2.0.0"); err != nil {
		t.Fatalf("PrepareExpected(mismatch) error = %v", err)
	}
	state := waitForState(t, installer, "拒绝身份不一致的包", func(state State) bool {
		return state.Phase == Idle && state.Error
	})
	if state.Message != MessageIdentityMismatch || state.Preview != nil {
		t.Fatalf("state = %+v, want identity mismatch without preview", state)
	}

	// 拒绝后不占用会话，可按正确身份重新预览。
	if err := installer.PrepareExpected(packagePath, testID, "1.0.0"); err != nil {
		t.Fatalf("PrepareExpected(match) error = %v", err)
	}
	state = waitForState(t, installer, "正确身份进入预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if state.Preview == nil || state.Preview.Manifest.ID != testID || state.Preview.Manifest.Version != "1.0.0" {
		t.Fatalf("preview = %+v", state.Preview)
	}
}

func TestPluginWorkerRejectsSecondPackageDuringPreview(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	first := testPackage(t, sourceDir, "first.nspp", "1.0.0", false)
	second := testPackage(t, sourceDir, "second.nspp", "2.0.0", false)
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())

	if err := installer.Prepare(first); err != nil {
		t.Fatalf("Prepare(first) error = %v", err)
	}
	waitForState(t, installer, "首个预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if err := installer.Prepare(second); !errors.Is(err, ErrBusy) {
		t.Fatalf("Prepare(second) error = %v, want ErrBusy", err)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	waitForState(t, installer, "取消首个预览", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCanceled
	})
}

// TestPluginWorkerCancelDuringOperationAdmission 稳定复现取消与 active 登记的时序。
//
// 钩子在持锁状态暂停命令，确保 Cancel 只能发生在登记前后二选一；新实现
// 要么让命令作废，要么让 Cancel 拿到刚登记的取消句柄，不会漏掉取消。
func TestPluginWorkerCancelDuringOperationAdmission(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	options := Options{
		Policy: testPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			<-ctx.Done()

			return nil, ctx.Err()
		},
	}
	installer, _ := newTestInstaller(t, context.Background(), dataDir, options)

	admitted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	installer.setOperationHookForTest(func() {
		once.Do(func() {
			close(admitted)
			<-release
		})
	})

	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("命令没有通过取消版本检查")
	}

	cancelStarted := make(chan struct{})
	cancelDone := make(chan error, 1)
	go func() {
		close(cancelStarted)
		cancelDone <- installer.Cancel()
	}()
	<-cancelStarted
	close(release)

	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Cancel 被操作登记阻塞")
	}
	waitForState(t, installer, "取消操作登记窗口", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCanceled
	})
}

// TestPluginWorkerCancelAfterPrepareResultDoesNotPublishOrCommit 覆盖 Session 返回后的取消缝隙。
// 清理首次失败时 owner 必须仍保留，后续取消可重试并释放暂存。
func TestPluginWorkerCancelAfterPrepareResultDoesNotPublishOrCommit(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir, sourceDir := t.TempDir(), t.TempDir()
	packagePath := testPackage(t, sourceDir, "cancel-after-prepare.nspp", "1.0.0", false)
	installer, recorder := newTestInstaller(t, context.Background(), dataDir, testOptions())

	resultReady := make(chan struct{})
	releaseResult := make(chan struct{})
	resumeResult := sync.OnceFunc(func() { close(releaseResult) })
	// 后注册的清理先释放钩子，再由 newTestInstaller 等待 worker；断言失败也不挂住。
	t.Cleanup(resumeResult)
	installer.setPrepareResultHookForTest(func(*install.Session) {
		close(resultReady)
		<-releaseResult
	})

	closeRetryStarted := make(chan struct{})
	releaseCloseRetry := make(chan struct{})
	resumeCloseRetry := sync.OnceFunc(func() { close(releaseCloseRetry) })
	t.Cleanup(resumeCloseRetry)
	var closeCalls atomic.Int32
	installer.setSessionCloserForTest(func(session *install.Session) error {
		switch closeCalls.Add(1) {
		case 1:
			return errors.New("injected cleanup failure")
		case 2:
			close(closeRetryStarted)
			<-releaseCloseRetry
		}

		return session.Close()
	})

	if err := installer.Prepare(packagePath); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	select {
	case <-resultReady:
	case <-time.After(10 * time.Second):
		t.Fatal("PrepareSession 未到达成功返回后的钩子")
	}
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	resumeResult()

	select {
	case <-closeRetryStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("取消后未重试清理返回的 Session")
	}
	state := installer.Snapshot()
	installer.mu.Lock()
	owner := installer.session
	store := installer.store
	installer.mu.Unlock()
	if state.Phase != CleanupFailed || state.Preview != nil || owner == nil {
		t.Fatalf("清理失败后必须保留不可展示的 Session owner：state=%+v owner=%v", state, owner != nil)
	}
	if store == nil || len(store.Snapshot()) != 0 {
		t.Fatal("取消后的准备结果意外提交了安装记录")
	}
	for _, published := range recorder.snapshot() {
		if published.Phase == Previewing {
			t.Fatalf("已取消的准备结果曾发布为可确认预览：%+v", published)
		}
	}

	resumeCloseRetry()
	waitForState(t, installer, "释放过期准备会话", func(state State) bool {
		return state.Phase == Idle && state.Preview == nil && state.Message == MessageCanceled
	})
	installer.mu.Lock()
	owner = installer.session
	installer.mu.Unlock()
	if owner != nil || len(store.Snapshot()) != 0 {
		t.Fatal("重试取消后仍保留 Session 或产生提交记录")
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, storeDirname, "staging"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("取消后暂存未清空：entries=%v，error=%v", entries, err)
	}
}

// TestPluginWorkerDeadlineAfterPrepareResultReportsTimeout 固定准备成功后才到期的边界。
// synctest 只推进标准库时钟，文件准备与清理仍走真实 Store，不靠短期限碰运气。
func TestPluginWorkerDeadlineAfterPrepareResultReportsTimeout(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	synctest.Test(t, func(t *testing.T) {
		dataDir, sourceDir := t.TempDir(), t.TempDir()
		filename := testPackage(t, sourceDir, "expired-result.nspp", "1.0.0", false)
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		recorder := &pluginInstallRecorder{}
		installer := &Installer{
			baseCtx: ctx, cancel: cancel, dataDir: dataDir, options: testOptions(),
			commands: make(chan pluginWorkerCommand, 1), cancels: make(chan pluginWorkerCancel, 1),
			publish: recorder.record,
		}
		installer.state.Phase = Idle
		timer := newPluginWorkerTimer()
		t.Cleanup(func() {
			timer.stop()
			installer.shutdown()
			if err := installer.closeErr; err != nil {
				t.Errorf("shutdown() error = %v", err)
			}
		})

		operation, expire := context.WithTimeout(ctx, time.Minute)
		t.Cleanup(expire)
		installer.setPrepareResultHookForTest(func(*install.Session) {
			// 成功结果已经返回，再将时间推进到 deadline，保证覆盖登记缝隙。
			time.Sleep(time.Minute)
			synctest.Wait()
		})
		installer.handlePrepare(operation, pluginWorkerCommand{filename: filename}, timer)
		if !errors.Is(operation.Err(), context.DeadlineExceeded) {
			t.Fatalf("操作未在登记前到期：%v", operation.Err())
		}

		state := installer.Snapshot()
		if state.Phase != Idle || state.Preview != nil || state.Message != MessageTimeout || !state.Error {
			t.Fatalf("准备结果到期应报告超时而非取消：%+v", state)
		}
		for _, published := range recorder.snapshot() {
			if published.Phase == Previewing {
				t.Fatalf("到期结果被发布为预览：%+v", published)
			}
		}
		if installer.session != nil || timer.active || len(installer.store.Snapshot()) != 0 {
			t.Fatal("到期结果仍保留 owner、闲置计时或安装记录")
		}
		entries, err := os.ReadDir(filepath.Join(dataDir, storeDirname, "staging"))
		if err != nil || len(entries) != 0 {
			t.Fatalf("到期后暂存未清空：entries=%v，error=%v", entries, err)
		}
	})
}

// TestPluginWorkerCancelBeforeConfirmAdmissionRejectsPreview 固定取消先于确认接收的交错。
// 清理请求刻意不消费，旧预览即使仍展示也不能被新取消代次确认。
func TestPluginWorkerCancelBeforeConfirmAdmissionRejectsPreview(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir, sourceDir := t.TempDir(), t.TempDir()
	filename := testPackage(t, sourceDir, "cancel-before-confirm.nspp", "1.0.0", false)
	ctx, cancel := context.WithCancel(t.Context())
	installer := &Installer{
		baseCtx: ctx, cancel: cancel, dataDir: dataDir, options: testOptions(),
		commands: make(chan pluginWorkerCommand, 1), cancels: make(chan pluginWorkerCancel, 1),
		operationTimeout: operationTimeoutDefault, previewIdle: previewIdleDefault,
	}
	installer.state.Phase = Idle
	timer := newPluginWorkerTimer()
	t.Cleanup(func() {
		cancel()
		timer.stop()
		installer.shutdown()
		if err := installer.closeErr; err != nil {
			t.Errorf("shutdown() error = %v", err)
		}
	})

	if err := installer.Prepare(filename); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if state := installer.Snapshot(); state.Phase != Previewing || state.Preview == nil {
		t.Fatalf("真实预览未建立：%+v", state)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	confirmErr := installer.Confirm()
	if confirmErr == nil {
		// 固定 worker 先消费 Confirm，真实 Store 会暴露错误安装而非仅观察队列。
		installer.handleCommand(<-installer.commands, timer)
	}
	if len(installer.store.Snapshot()) != 0 {
		t.Fatal("取消请求尚未消费时确认了旧预览，产生了安装记录")
	}
	if !errors.Is(confirmErr, ErrNoPreview) || installer.pending || len(installer.commands) != 0 {
		t.Fatalf("取消后的确认应拒绝且不入队：err=%v，pending=%v，commands=%d",
			confirmErr, installer.pending, len(installer.commands))
	}
	installer.handleCancel(<-installer.cancels, timer)
	if installer.session != nil || timer.active || installer.Snapshot().Phase != Idle {
		t.Fatal("消费取消请求后未释放旧预览")
	}
}

// TestPluginWorkerCancelAfterConfirmAdmissionAbortsQueuedCommand 固定确认入队后才取消的交错。
func TestPluginWorkerCancelAfterConfirmAdmissionAbortsQueuedCommand(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir, sourceDir := t.TempDir(), t.TempDir()
	filename := testPackage(t, sourceDir, "cancel-queued-confirm.nspp", "1.0.0", false)
	ctx, cancel := context.WithCancel(t.Context())
	installer := &Installer{
		baseCtx: ctx, cancel: cancel, dataDir: dataDir, options: testOptions(),
		commands: make(chan pluginWorkerCommand, 1), cancels: make(chan pluginWorkerCancel, 1),
		operationTimeout: operationTimeoutDefault, previewIdle: previewIdleDefault,
	}
	installer.state.Phase = Idle
	timer := newPluginWorkerTimer()
	t.Cleanup(func() {
		cancel()
		timer.stop()
		installer.shutdown()
		if err := installer.closeErr; err != nil {
			t.Errorf("shutdown() error = %v", err)
		}
	})

	if err := installer.Prepare(filename); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	installer.handleCommand(<-installer.commands, timer)
	if err := installer.Confirm(); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	// 不依赖随机 select：先处理旧命令，再处理原 Session 的取消请求。
	installer.handleCommand(<-installer.commands, timer)
	installer.handleCancel(<-installer.cancels, timer)
	if state := installer.Snapshot(); state.Phase != Idle || state.Preview != nil ||
		installer.pending || installer.session != nil || len(installer.store.Snapshot()) != 0 {
		t.Fatalf("取消未阻止已排队的确认：%+v", state)
	}
}

// TestPluginWorkerCancelRequestTargetsOriginalOperation 固定旧取消与新导入的交错顺序。
// 直接驱动真实 worker handler，让 B 命令先于 A 的取消请求执行，不依赖随机 select。
func TestPluginWorkerCancelRequestTargetsOriginalOperation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cancelCurrent int
	}{
		{name: "旧取消不影响新预览"},
		{name: "新取消替换单槽旧请求", cancelCurrent: 1},
		{name: "重复取消合并但仍清理当前会话", cancelCurrent: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireWindows(t)

			dataDir, sourceDir := t.TempDir(), t.TempDir()
			first := testPackage(t, sourceDir, "first.nspp", "1.0.0", false)
			second := testPackage(t, sourceDir, "second.nspp", "2.0.0", false)
			ctx, cancel := context.WithCancel(t.Context())
			options := testOptions()
			open := options.OpenStore
			var installer *Installer
			firstOpen := true
			options.OpenStore = func(ctx context.Context, dir string) (*install.Store, error) {
				if firstOpen {
					firstOpen = false
					// A 已登记 active context；取消后留下请求，暂不消费该槽位。
					if err := installer.Cancel(); err != nil {
						return nil, err
					}
					return nil, ctx.Err()
				}
				return open(ctx, dir)
			}
			// 不启动 run goroutine：测试串行选择 command/cancel，所有磁盘操作仍走真实实现。
			installer = &Installer{
				baseCtx: ctx, cancel: cancel, dataDir: dataDir, options: options,
				commands: make(chan pluginWorkerCommand, 1), cancels: make(chan pluginWorkerCancel, 1),
				operationTimeout: operationTimeoutDefault, previewIdle: previewIdleDefault,
			}
			installer.state.Phase = Idle
			timer := newPluginWorkerTimer()
			t.Cleanup(func() {
				cancel()
				timer.stop()
				installer.shutdown()
				if err := installer.closeErr; err != nil {
					t.Errorf("shutdown() error = %v", err)
				}
			})

			if err := installer.Prepare(first); err != nil {
				t.Fatalf("Prepare(first) error = %v", err)
			}
			installer.handleCommand(<-installer.commands, timer)
			if state := installer.Snapshot(); state.Phase != Idle ||
				state.Message != MessageCanceled || installer.pending || len(installer.cancels) != 1 {
				t.Fatalf("A 取消后未保留待处理请求: %+v", state)
			}

			if err := installer.Prepare(second); err != nil {
				t.Fatalf("Prepare(second) error = %v", err)
			}
			installer.handleCommand(<-installer.commands, timer)
			before := installer.Snapshot()
			if before.Phase != Previewing || before.Preview == nil ||
				before.Preview.Manifest.Version != "2.0.0" {
				t.Fatalf("B 没有建立真实预览: %+v", before)
			}
			current := installer.session

			if tc.cancelCurrent == 0 {
				stale := <-installer.cancels
				installer.handleCancel(stale, timer)
				if after := installer.Snapshot(); after.Revision != before.Revision ||
					after.Phase != Previewing || installer.session != current || !timer.active {
					t.Fatalf("A 的旧取消请求影响了 B: %+v", after)
				}
			}
			cancelCount := max(tc.cancelCurrent, 1)
			for range cancelCount {
				if err := installer.Cancel(); err != nil {
					t.Fatalf("Cancel(B) error = %v", err)
				}
			}
			currentCancel := <-installer.cancels
			installer.handleCancel(currentCancel, timer)

			if state := installer.Snapshot(); state.Phase != Idle || state.Preview != nil ||
				installer.session != nil || timer.active || len(installer.store.Snapshot()) != 0 {
				t.Fatalf("B 的取消未清理会话或意外提交: %+v", state)
			}
			entries, err := os.ReadDir(filepath.Join(dataDir, storeDirname, "staging"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("取消后暂存未清空: entries=%v, error=%v", entries, err)
			}
		})
	}
}

// TestPluginWorkerPreCanceled 验证预取消不打开安装根且返回取消错误。
func TestPluginWorkerPreCanceled(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	installer, _ := newTestInstaller(t, ctx, dataDir, testOptions())

	if err := installer.Prepare(filepath.Join(dataDir, "demo.nspp")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare() error = %v, want context.Canceled", err)
	}
	if err := installer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if got := installer.Snapshot().Phase; got != Closed {
		t.Fatalf("Close 后 phase = %q, want closed", got)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("预取消创建了安装根: %v", err)
	}
}

// TestPluginWorkerCloseDuringActiveOperation 验证 Close 取消 active context 并等待 worker。
func TestPluginWorkerCloseDuringActiveOperation(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	entered := make(chan struct{})
	var once sync.Once
	options := Options{
		Policy: testPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			once.Do(func() { close(entered) })
			<-ctx.Done()

			return nil, ctx.Err()
		},
	}
	installer := New(context.Background(), dataDir, options, nil)
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Refresh 没有进入后台打开步骤")
	}

	closed := make(chan error, 1)
	go func() { closed <- installer.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close 未能在取消后等待 worker")
	}
	if got := installer.Snapshot().Phase; got != Closed {
		t.Fatalf("phase = %q, want closed", got)
	}
}

// TestPluginWorkerSnapshotDeepCopyAndRevision 验证深复制与发布版本单调递增。
func TestPluginWorkerSnapshotDeepCopyAndRevision(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	installer, recorder := newTestInstaller(t, context.Background(), dataDir, testOptions())

	first := testPackage(t, sourceDir, "v1.nspp", "1.0.0", true)
	if err := installer.Prepare(first); err != nil {
		t.Fatalf("Prepare(v1) error = %v", err)
	}
	waitForState(t, installer, "v1 预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if err := installer.Confirm(); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	waitForState(t, installer, "v1 完成", func(state State) bool {
		return state.Phase == Complete
	})

	recordSnapshot := installer.Snapshot()
	if len(recordSnapshot.Records) != 1 {
		t.Fatalf("Records = %+v, want one", recordSnapshot.Records)
	}
	recordSnapshot.Records[0].Manifest.Capabilities[0] = "mutated"
	recordSnapshot.Records[0].Source.Name = "mutated.nspp"
	again := installer.Snapshot()
	if again.Records[0].Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("Records 与 Snapshot 共享切片: %+v", again.Records[0].Manifest.Capabilities)
	}
	if again.Records[0].Source.Name != "v1.nspp" {
		t.Fatalf("Records Source = %+v", again.Records[0].Source)
	}

	second := testPackage(t, sourceDir, "v2.nspp", "2.0.0", true)
	if err := installer.Prepare(second); err != nil {
		t.Fatalf("Prepare(v2) error = %v", err)
	}
	previewSnapshot := waitForState(t, installer, "v2 预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if previewSnapshot.Preview == nil {
		t.Fatal("v2 Preview = nil")
	}
	if err := installer.ConfirmPreview(recordSnapshot.Revision); !errors.Is(err, ErrNoPreview) {
		t.Fatalf("过期确认不能提交新预览：%v", err)
	}
	previewSnapshot.Preview.Manifest.Capabilities[0] = "mutated"
	previewSnapshot.Preview.Source.Name = "mutated.nspp"
	previewAgain := installer.Snapshot()
	if previewAgain.Preview == nil || previewAgain.Preview.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("Preview 与 Snapshot 共享切片: %+v", previewAgain.Preview)
	}
	if previewAgain.Preview.Source.Name != "v2.nspp" {
		t.Fatalf("Preview Source = %+v", previewAgain.Preview.Source)
	}
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	waitForState(t, installer, "v2 取消", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCanceled
	})

	published := recorder.snapshot()
	if len(published) == 0 {
		t.Fatal("没有收到任何发布快照")
	}
	for i := 1; i < len(published); i++ {
		if published[i].Revision <= published[i-1].Revision {
			t.Fatalf("Revision 非单调: %d -> %d", published[i-1].Revision, published[i].Revision)
		}
	}
}

// TestPluginWorkerCleanupFailureRetainsOwner 验证清理失败保留 Session owner 并可重试。
func TestPluginWorkerCleanupFailureRetainsOwner(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	packagePath := testPackage(t, sourceDir, "cleanup.nspp", "1.0.0", false)
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())

	var calls atomic.Int32
	installer.setSessionCloserForTest(func(session *install.Session) error {
		if calls.Add(1) == 1 {
			return errors.New("injected cleanup fault")
		}

		return session.Close()
	})

	if err := installer.Prepare(packagePath); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	waitForState(t, installer, "预览", func(state State) bool {
		return state.Phase == Previewing
	})
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	failed := waitForState(t, installer, "清理失败", func(state State) bool {
		return state.Phase == CleanupFailed
	})
	if !failed.Error || failed.Message != MessageCleanup {
		t.Fatalf("cleanup_failed state = %+v", failed)
	}

	installer.mu.Lock()
	retained := installer.session != nil
	installer.mu.Unlock()
	if !retained {
		t.Fatal("清理失败后丢失 Session owner")
	}
	// 清理失败时 Confirm/Prepare 都必须被拒绝。
	if err := installer.Confirm(); !errors.Is(err, ErrNoPreview) && !errors.Is(err, ErrBusy) {
		t.Fatalf("cleanup_failed Confirm() error = %v, want rejection", err)
	}
	if err := installer.Prepare(packagePath); !errors.Is(err, ErrBusy) {
		t.Fatalf("cleanup_failed Prepare() error = %v, want ErrBusy", err)
	}

	if err := installer.Cancel(); err != nil {
		t.Fatalf("retry Cancel() error = %v", err)
	}
	waitForState(t, installer, "重试清理", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageCanceled
	})
	installer.mu.Lock()
	retained = installer.session != nil
	installer.mu.Unlock()
	if retained {
		t.Fatal("重试清理后仍保留 Session owner")
	}
	if len(installer.Snapshot().Records) != 0 {
		t.Fatal("清理失败路径安装了插件")
	}
}

// TestPluginWorkerOperationTimeout 验证可配置的短操作期限。
func TestPluginWorkerOperationTimeout(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	options := Options{
		Policy: testPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			<-ctx.Done()

			return nil, ctx.Err()
		},
	}
	installer, _ := newTestInstaller(t, context.Background(), dataDir, options)
	installer.setDurationsForTest(40*time.Millisecond, time.Minute)

	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	failed := waitForState(t, installer, "操作超时", func(state State) bool {
		return state.Phase == Idle && state.Message == MessageTimeout
	})
	if !failed.Error {
		t.Fatalf("超时 Error = false, state = %+v", failed)
	}
}

// TestPluginWorkerTouchExtendsPreview 验证 Touch 重置预览闲置期限。
func TestPluginWorkerTouchExtendsPreview(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	packagePath := testPackage(t, sourceDir, "touch.nspp", "1.0.0", false)
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())
	installer.setDurationsForTest(5*time.Second, 600*time.Millisecond)

	if err := installer.Prepare(packagePath); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	waitForState(t, installer, "预览", func(state State) bool {
		return state.Phase == Previewing
	})

	// 循环总时长超过初始闲置期限；若 Touch 未续期，中间检查就会看到超时。
	for range 4 {
		time.Sleep(200 * time.Millisecond)
		installer.Touch()
		if got := installer.Snapshot().Phase; got != Previewing {
			t.Fatalf("Touch 后 phase = %q, want preview", got)
		}
	}

	waitForState(t, installer, "预览超时", func(state State) bool {
		return state.Phase == Idle && state.Message == MessagePreviewTimeout
	})
}

// TestPluginWorkerCloseReleasesStore 验证 Close 关闭 Store 并释放写入锁。
func TestPluginWorkerCloseReleasesStore(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	waitForState(t, installer, "刷新完成", func(state State) bool {
		return state.Phase == Idle && state.Revision > 0
	})

	if err := installer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := installer.Close(); err != nil {
		t.Fatalf("repeated Close() error = %v", err)
	}
	if got := installer.Snapshot().Phase; got != Closed {
		t.Fatalf("phase = %q, want closed", got)
	}

	reopened, err := OpenLocalStore(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("Close 后重新打开 Store error = %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("reopened Close() error = %v", err)
	}
}

// TestPluginWorkerCloseRetriesRetainedSession 验证退出清理失败不丢失 owner，
// 再次 Close 只重试原 Session；应用主动关闭与根 context 退出遵守同一合同。
func TestPluginWorkerCloseRetriesRetainedSession(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	for _, stage := range []struct {
		name       string
		cancelRoot bool
		storeFault bool
	}{
		{name: "主动关闭"},
		{name: "根 context 退出", cancelRoot: true},
		{name: "保留 Store 关闭错误", storeFault: true},
	} {
		t.Run(stage.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			dataDir := t.TempDir()
			filename := testPackage(t, t.TempDir(), "close-retry.nspp", "1.0.0", false)
			storeFault := errors.New("injected store handle close failure")
			installer := New(ctx, dataDir, testOptions(), nil)
			t.Cleanup(func() {
				if err := installer.Close(); err != nil && !errors.Is(err, storeFault) {
					t.Errorf("释放测试 Installer: %v", err)
				}
			})
			// 使用非零代次，验证失败清理不能提前把原 Session 的 epoch 清零。
			if err := installer.Cancel(); err != nil {
				t.Fatal(err)
			}
			if err := installer.Prepare(filename); err != nil {
				t.Fatal(err)
			}
			waitForState(t, installer, "退出前预览", func(state State) bool {
				return state.Phase == Previewing
			})
			installer.mu.Lock()
			owner, epoch := installer.session, installer.sessionEpoch
			installer.mu.Unlock()
			if owner == nil || epoch == 0 {
				t.Fatal("测试没有建立带非零代次的真实 Session")
			}
			// 即使回归断言失败，也由保存的精确 owner 释放真实暂存。
			t.Cleanup(func() {
				installer.setSessionCloserForTest(nil)
				if err := owner.Close(); err != nil {
					t.Errorf("释放测试 Session: %v", err)
				}
			})
			injected := errors.New("injected session close failure")
			var calls atomic.Int32
			installer.setSessionCloserForTest(func(session *install.Session) error {
				if session != owner {
					return errors.New("清理了错误的 Session")
				}
				if calls.Add(1) == 1 {
					return injected
				}

				return session.Close()
			})
			if stage.storeFault {
				installer.setStoreCloserForTest(func(store *install.Store) error {
					return errors.Join(store.Close(), storeFault)
				})
			}
			if stage.cancelRoot {
				cancel()
			}
			firstErr := installer.Close()
			if !errors.Is(firstErr, injected) || (stage.storeFault && !errors.Is(firstErr, storeFault)) {
				t.Fatalf("首次 Close = %v，期望真实清理失败", firstErr)
			}
			installer.mu.Lock()
			retained := installer.session == owner && installer.sessionEpoch == epoch
			installer.mu.Unlock()
			if !retained {
				t.Fatal("shutdown 清理失败后丢失原 Session 或代次")
			}
			staging := filepath.Join(dataDir, "plugins", "staging")
			if entries, err := os.ReadDir(staging); err != nil || len(entries) != 1 {
				t.Fatalf("失败清理应保留暂存: entries=%v, error=%v", entries, err)
			}
			if err := installer.Prepare(filename); err == nil {
				t.Fatal("已关闭安装器不应接收新包")
			}
			// 并发关闭也只能串行重试同一 owner；成功后其它调用不再重复清理。
			retries := make(chan error, 8)
			var retryGroup sync.WaitGroup
			for range cap(retries) {
				retryGroup.Go(func() { retries <- installer.Close() })
			}
			retryGroup.Wait()
			close(retries)
			for err := range retries {
				if stage.storeFault {
					if !errors.Is(err, storeFault) || errors.Is(err, injected) {
						t.Errorf("并发重试 Close 的错误归类不正确: %v", err)
					}
				} else if err != nil {
					t.Errorf("并发重试 Close = %v", err)
				}
			}
			retryErr := installer.Close()
			if stage.storeFault {
				if !errors.Is(retryErr, storeFault) || errors.Is(retryErr, injected) {
					t.Fatalf("重试 Close 未正确保留句柄错误或清除会话错误: %v", retryErr)
				}
			} else if retryErr != nil {
				t.Fatalf("重试 Close = %v", retryErr)
			}
			installer.mu.Lock()
			retained = installer.session != nil || installer.sessionEpoch != 0
			installer.mu.Unlock()
			if retained || calls.Load() != 2 {
				t.Fatalf("重试后 owner 未释放或调用次数错误: retained=%v, calls=%d", retained, calls.Load())
			}
			if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
				t.Fatalf("重试后暂存未释放: entries=%v, error=%v", entries, err)
			}
			if state := installer.Snapshot(); state.Phase != Closed ||
				state.Error != stage.storeFault || len(state.Records) != 0 {
				t.Fatalf("重试关闭后的状态错误: %+v", state)
			}
			lastErr := installer.Close()
			if stage.storeFault {
				if !errors.Is(lastErr, storeFault) {
					t.Fatalf("重复 Close 丢失句柄关闭错误: %v", lastErr)
				}
			} else if lastErr != nil {
				t.Fatalf("重复 Close = %v", lastErr)
			}
			if calls.Load() != 2 {
				t.Fatalf("成功释放会话后不应再次清理: calls=%d", calls.Load())
			}
		})
	}
}

// TestPluginWorkerCloseReportsCleanupError 验证 Close 如实返回并复述清理错误。
func TestPluginWorkerCloseReportsCleanupError(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	installer := New(context.Background(), dataDir, testOptions(), nil)
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	waitForState(t, installer, "刷新完成", func(state State) bool {
		return state.Phase == Idle && state.Revision > 0
	})

	injected := errors.New("injected store close fault")
	installer.setStoreCloserForTest(func(store *install.Store) error {
		return errors.Join(store.Close(), injected)
	})

	firstErr := installer.Close()
	if !errors.Is(firstErr, injected) {
		t.Fatalf("first Close() error = %v, want injected fault", firstErr)
	}
	secondErr := installer.Close()
	if !errors.Is(secondErr, injected) {
		t.Fatalf("repeated Close() error = %v, want same fault", secondErr)
	}
}

// TestPluginWorkerKeepsIndependentPolicyCapabilities 验证注入策略的能力副本独立。
func TestPluginWorkerKeepsIndependentPolicyCapabilities(t *testing.T) {
	t.Parallel()
	requireWindows(t)

	dataDir := t.TempDir()
	sourceDir := t.TempDir()
	packagePath := testPackage(t, sourceDir, "policy.nspp", "1.0.0", true)
	options := testOptions()
	installer, _ := newTestInstaller(t, context.Background(), dataDir, options)

	// 构造后修改调用方副本，不应影响已注入的兼容基线。
	options.Policy.Host.Capabilities[0] = "mutated.capability"

	if err := installer.Prepare(packagePath); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	waitForState(t, installer, "能力副本独立", func(state State) bool {
		return state.Phase == Previewing
	})
	if err := installer.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	waitForState(t, installer, "取消预览", func(state State) bool {
		return state.Phase == Idle
	})
}

// TestPluginWorkerFailedUpdateKeepsExistingVersion 验证更新包在预览前被拒绝时，
// 已安装版本、记录与文件保持不变，符合“替换失败保留旧版”的验收要求。
func TestPluginWorkerFailedUpdateKeepsExistingVersion(t *testing.T) {
	t.Parallel()
	installer, dataDir, record := newEnabledInstaller(t)
	oldVersion := record.Manifest.Version

	// 同 ID、更高版本但 Host API 不兼容：Prepare 必须在预览前失败。
	manifestJSON := fmt.Sprintf(`{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": %q,
  "name": "Worker Demo",
  "version": "2.0.0",
  "entry": "bundle.js",
  "hostApiVersion": 2,
  "runtime": {"nsgo": "0.5.0"}
}`, testID)
	incompatible := testPackageWithManifest(t, t.TempDir(), "update.nspp", manifestJSON)

	revision := installer.Snapshot().Revision
	if err := installer.Prepare(incompatible); err != nil {
		t.Fatalf("Prepare(incompatible) error = %v", err)
	}
	state := waitForState(t, installer, "不兼容更新被拒绝", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle
	})
	if !state.Error || state.Preview != nil || len(state.Records) != 1 ||
		state.Records[0].Manifest.Version != oldVersion {
		t.Fatalf("失败更新改变了安装记录：%+v", state)
	}
	if _, err := os.Stat(filepath.Join(dataDir, storeDirname, record.Directory)); err != nil {
		t.Fatalf("失败更新移除了旧版本文件：%v", err)
	}
}

// testPackageWithManifest 使用指定清单生成 .nspp，供兼容性失败用例复用。
func testPackageWithManifest(t *testing.T, dir, name, manifestJSON string) string {
	t.Helper()
	entries := []struct {
		name string
		data []byte
	}{
		{name: "manifest.json", data: []byte(manifestJSON)},
		{name: "bundle.js", data: []byte("console.log('update');")},
	}
	var buffer bytes.Buffer
	writer := stdzip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &stdzip.FileHeader{Name: entry.name, Method: stdzip.Deflate}
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("CreateHeader(%q) error = %v", entry.name, err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write %q error = %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", name, err)
	}
	return path
}
