package app

import (
	stdzip "archive/zip"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"image"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const hostTestPluginID = "dev.fixture.local"

// hostPluginPackage 只生成小型本地夹具，bundle 永远不能被安装流程执行。
func hostPluginPackage(t *testing.T, name, version string, modify func(*manifest.Manifest)) string {
	t.Helper()

	value := manifest.Manifest{
		Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
		ID: hostTestPluginID, Name: "本地测试插件", Version: version, Entry: "bundle.js",
		Description: "原生安装预览测试", Icon: "assets/icon.png", Keywords: []string{"本地测试"},
		HostAPIVersion: 1, Runtime: manifest.Runtime{NSGo: "0.5.0"},
	}
	if modify != nil {
		modify(&value)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode fixture manifest: %v", err)
	}
	var icon bytes.Buffer
	if err := png.Encode(&icon, image.NewGray(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatalf("encode fixture icon: %v", err)
	}
	var archive bytes.Buffer
	writer := stdzip.NewWriter(&archive)
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"manifest.json", data},
		{"bundle.js", []byte(`throw new Error("installation must not execute this bundle");`)},
		{"assets/icon.png", icon.Bytes()},
	} {
		file, err := writer.CreateHeader(&stdzip.FileHeader{Name: entry.name, Method: stdzip.Store})
		if err != nil {
			t.Fatalf("create fixture ZIP entry: %v", err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatalf("write fixture ZIP entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close fixture ZIP: %v", err)
	}
	filename := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(filename, archive.Bytes(), 0o600); err != nil {
		t.Fatalf("write fixture package: %v", err)
	}

	return filename
}

// hostInstallHarness 驱动正式设置/接收函数和真实 Store，不模拟事务结果。
// receive 是生产 OnOpenFiles 与选择器共用回调；它不等同于平台交付已经实测。
type hostInstallHarness struct {
	app      *nsgotest.App
	surface  *nsgotest.Surface
	panel    *mainPanel
	scope    *core.Scope
	receive  func([]string)
	settings settingsview.Options
	root     string
	opened   chan *install.Store
	// search 只在图线程持有最后一次接受的静态索引；startup 不自动调用，保留安装用例的惰性前提。
	search  *core.Signal[*search.Index]
	startup func()
}

func startHostInstallHarness(t *testing.T, startupPackages ...string) *hostInstallHarness {
	t.Helper()
	return startHostInstallWithPolicy(t, installflow.DefaultPolicy(), startupPackages...)
}

func startHostInstallWithPolicy(t *testing.T, policy install.Policy, startupPackages ...string) *hostInstallHarness {
	t.Helper()
	requireWindowsStore(t)

	startupPackages = slices.Clone(startupPackages)
	var startupDelivered chan struct{}
	if len(startupPackages) > 0 {
		startupDelivered = make(chan struct{})
	}
	h := &hostInstallHarness{root: t.TempDir(), opened: make(chan *install.Store, 1)}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
		h.scope = cx
		mode := core.NewSignal(cx, panelModeLauncher)
		showSettings := func() { showPanelMode(h.panel, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(h.panel, mode, panelModeLauncher) }
		h.search = core.NewSignal(cx, search.NewIndex(nil))
		options := installflow.Options{
			Policy: policy,
			OpenStore: func(ctx context.Context, dataDir string) (*install.Store, error) {
				// 即使被替换的测试根，也检查 NSGo 注入了真实且隔离的 DataDir。
				if dataDir == "" || !filepath.IsAbs(dataDir) {
					return nil, installflow.ErrUnavailable
				}
				if startupDelivered != nil {
					// 固定启动交错：刷新若先占用安装器，必须等文件回调执行后才能完成。
					select {
					case <-startupDelivered:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				store, err := install.OpenStore(ctx, h.root)
				if err == nil {
					h.opened <- store
				}
				return store, err
			},
		}
		var installer *installflow.Installer
		var runner *pluginRunner
		h.settings, h.receive, h.startup, installer, _ = pluginSettingsOptions(
			t.Context(), cx, options, nil, showSettings, func(idx *search.Index) { h.search.Set(idx) },
			func(id string) error {
				if runner == nil {
					return errPluginNotRunnable
				}
				return runner.Open(search.Entry{ID: "plugin:" + id, Kind: search.Plugin})
			},
			func(string) {})
		brand := core.MustParseSVG(brandSVG)
		// 与正式组合根相同地接入真实运行会话；夹具 bundle 故意抛错。
		runner = newPluginRunner(cx, pluginRunnerOptions{
			Open: func(ctx context.Context, id, transactionID string) (pluginSession, error) {
				return pluginruntime.New(ctx, installer, id, transactionID, pluginruntime.Options{
					ManifestBytes: options.Policy.ManifestBytes,
					BundleBytes:   options.Policy.Limits.FileBytes,
					Storage:       installer,
				})
			},
			Lookup: func(id string) (catalog.Record, bool) {
				for _, record := range installer.Snapshot().Records {
					if record.Manifest.ID == id {
						return record.Clone(), true
					}
				}
				return catalog.Record{}, false
			},
			Mode: mode, Brand: brand,
			Recovery: func() time.Duration { return settingsview.DefaultPluginRecovery },
		})
		h.panel = openLauncherPanel(cx, New(nil, noApplications, nil, nil, nil).panelContent(
			h.search.Get, brand, mode, h.settings, runner, showSettings, showLauncher,
			func() *mainPanel { return h.panel }, nil,
		))
		runner.Bind(h.panel.view)
		// 与正式宿主一致：窗口关闭只隐藏，只有正文结束或应用退出才销毁。
		h.panel.OnClosing(cx, func(e *desktop.WindowClosing) {
			e.Cancel()
			h.panel.Hide()
		})
		h.panel.Focus()
		if startupDelivered != nil {
			// NSGo 0.5.0 把注册前缓存的文件通过 Scope.Post 交付，模拟同一个图线程队列。
			cx.Post(func() {
				h.receive(startupPackages)
				close(startupDelivered)
			})
			h.startup()
		}
	}, testDesktopEnvironment())
	h.surface = launcherPanel(t, h.app)

	return h
}

func (h *hostInstallHarness) deliver(paths ...string) {
	h.app.Post(func() { h.receive(paths) })
	h.app.Settle()
}

func TestPluginUninstallCleanupRetainsFailuresForRetry(t *testing.T) {
	cleanup := newPluginUninstallCleanup()
	cleanup.schedule("dev.example.cleanup", true)

	dataAttempts, grantAttempts := 0, 0
	attempted, failed := cleanup.retry(installflow.State{}, func(string) error {
		dataAttempts++
		return errors.New("temporary storage failure")
	}, func(string) error {
		grantAttempts++
		return nil
	})
	if !attempted || !failed || dataAttempts != 1 || grantAttempts != 1 {
		t.Fatalf("first cleanup attempt = attempted %v, failed %v, data %d, grants %d",
			attempted, failed, dataAttempts, grantAttempts)
	}

	attempted, failed = cleanup.retry(installflow.State{}, func(string) error {
		dataAttempts++
		return nil
	}, func(string) error {
		grantAttempts++
		return nil
	})
	if !attempted || failed || dataAttempts != 2 || grantAttempts != 1 {
		t.Fatalf("retry cleanup = attempted %v, failed %v, data %d, grants %d",
			attempted, failed, dataAttempts, grantAttempts)
	}
	if attempted, failed = cleanup.retry(installflow.State{}, nil, nil); attempted || failed {
		t.Fatalf("successful cleanup left pending work: attempted %v, failed %v", attempted, failed)
	}
}

func TestPluginUninstallCleanupWaitsForRecordRemoval(t *testing.T) {
	cleanup := newPluginUninstallCleanup()
	cleanup.schedule("dev.example.cleanup", true)
	state := installflow.State{Records: []catalog.Record{{Manifest: manifest.Manifest{ID: "dev.example.cleanup"}}}}

	attempted, failed := cleanup.retry(state, func(string) error {
		t.Fatal("data cleanup ran while record remained installed")
		return nil
	}, func(string) error {
		t.Fatal("grant cleanup ran while record remained installed")
		return nil
	})
	if attempted || failed {
		t.Fatalf("cleanup with installed record = attempted %v, failed %v", attempted, failed)
	}
}

func (h *hostInstallHarness) store(t *testing.T) *install.Store {
	t.Helper()
	select {
	case store := <-h.opened:
		return store
	case <-time.After(3 * time.Second):
		t.Fatal("local Store did not open")
		return nil
	}
}

func (h *hostInstallHarness) state(t *testing.T) installflow.State {
	t.Helper()
	value := make(chan installflow.State, 1)
	h.app.Post(func() { value <- h.settings.Plugins.State() })
	h.app.Settle()
	select {
	case snapshot := <-value:
		return snapshot
	default:
		t.Fatal("could not read graph-owned install state")
		return installflow.State{}
	}
}

func TestPluginPackagePath(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "local.NSPP")
	for _, tc := range []struct {
		name  string
		paths []string
		want  error
	}{
		{"one absolute package", []string{filename}, nil},
		{"none", nil, installflow.ErrManyFiles},
		{"multiple", []string{filename, filename}, installflow.ErrManyFiles},
		{"relative", []string{"local.nspp"}, installflow.ErrFile},
		{"other extension", []string{filepath.Join(t.TempDir(), "local.zip")}, installflow.ErrFile},
		{"empty path", []string{""}, installflow.ErrFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pluginPackagePath(tc.paths)
			if !errors.Is(err, tc.want) || tc.want == nil && got != filename {
				t.Fatalf("pluginPackagePath = %q, %v", got, err)
			}
		})
	}
}

func TestPluginInstallPreviewRiskAndConfirm(t *testing.T) {
	h := startHostInstallHarness(t)
	filename := hostPluginPackage(t, "demo.nspp", "1.0.0", nil)
	select {
	case <-h.opened:
		t.Fatal("Store opened before viewing/importing plugins")
	default:
	}
	h.deliver(filename)
	store := h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	if len(store.Snapshot()) != 0 {
		t.Fatal("preview committed before risk confirmation")
	}
	if h.surface.Find("id:plugin-preview-name").Text != "本地测试插件" ||
		h.surface.Find("id:plugin-preview-version").Text != "1.0.0" {
		t.Fatal("preview does not show manifest identity")
	}
	if got := h.surface.Find("id:plugin-preview-source").Text; !strings.Contains(got, "demo.nspp") || strings.Contains(got, filepath.Dir(filename)) {
		t.Fatalf("preview exposed incorrect source: %q", got)
	}
	h.surface.Press("id:plugin-risk-open")
	h.surface.Find("id:plugin-risk-dialog")
	if len(store.Snapshot()) != 0 {
		t.Fatal("opening risk dialog committed the package")
	}
	if nsgotest.Target() == "windows" {
		h.surface.Screenshot("plugin-install/preview-risk")
		bounds := h.surface.Find("id:plugin-risk-dialog").Bounds()
		if bounds.Size.Width > 420+1 || bounds.Origin.X < 200 {
			t.Fatalf("risk dialog escaped right content viewport: %v", bounds)
		}
	}
	h.surface.Key("Escape")
	h.surface.WaitForGone("id:plugin-risk-dialog", time.Second)
	h.surface.Find("id:plugin-preview")
	if len(store.Snapshot()) != 0 {
		t.Fatal("Escape installed a package")
	}
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-cancel")
	h.surface.Find("id:plugin-preview")
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-confirm")
	h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
	records := store.Snapshot()
	if len(records) != 1 || records[0].Manifest.Version != "1.0.0" || !records[0].Enabled {
		t.Fatalf("新安装未默认启用：%+v", records)
	}
	if nsgotest.Target() == "windows" {
		h.surface.Screenshot("plugin-install/completed")
	}
	h.surface.Press("id:plugin-install-done")
	h.surface.WaitFor("id:plugin-list", time.Second)
}

func TestPluginInstallUpdateReconcilesConfirmedPermissions(test *testing.T) {
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = []string{"network", "plugin.storage", "filesystem.read", "filesystem.write"}
	harness := startHostInstallWithPolicy(test, policy)
	prepare := func(version string, declared ...string) {
		test.Helper()
		harness.deliver(hostPluginPackage(test, "update.nspp", version, func(value *manifest.Manifest) {
			value.Capabilities = declared
		}))
		harness.surface.WaitFor("id:plugin-preview", 3*time.Second)
	}
	confirm := func() catalog.Record {
		test.Helper()
		harness.surface.Press("id:plugin-risk-open")
		harness.surface.Press("id:plugin-risk-confirm")
		harness.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
		state := harness.state(test)
		if state.Error || len(state.Records) != 1 {
			test.Fatalf("安装失败：%+v", state)
		}
		return state.Records[0]
	}
	plugins := harness.settings.Plugins
	prepare("1.0.0", "network", "filesystem.read")
	first := confirm()
	harness.app.Post(func() {
		plugins.SetCapabilityGrant(first, "network", false)
		plugins.SetCapabilityGrant(first, "filesystem.read", true)
	})
	harness.app.Settle()
	prepare("2.0.0", "network", "plugin.storage", "filesystem.write")
	stale := harness.state(test).Revision
	harness.surface.Press("id:plugin-preview-cancel")
	harness.surface.WaitForGone("id:plugin-preview", 3*time.Second)
	var grants settingsview.PluginPermissions
	harness.app.Post(func() { grants = plugins.CapabilityGrants(first) })
	harness.app.Settle()
	if !slices.Equal(grants.Granted, []string{"filesystem.read"}) || grants.PolicyVersion != 2 {
		test.Fatalf("取消预览改变了原有决定：%+v", grants)
	}
	prepare("2.0.0", "network", "plugin.storage", "filesystem.write")
	harness.app.Post(func() { plugins.Confirm(stale) })
	harness.app.Settle()
	if state := harness.state(test); state.Phase != installflow.Previewing || state.Records[0].TransactionID != first.TransactionID {
		test.Fatalf("旧预览确认替换了当前安装：%+v", state)
	}
	second := confirm()
	harness.app.Post(func() {
		plugins.SetCapabilityGrant(first, "network", true)
		grants = plugins.CapabilityGrants(second)
	})
	harness.app.Settle()
	if !slices.Equal(grants.Granted, []string{"plugin.storage"}) || !slices.Equal(grants.Pending, []string{"filesystem.write"}) {
		test.Fatalf("更新未保留撤销或未正确处理新增权限：%+v", grants)
	}
	prepare("3.0.0", "network", "plugin.storage", "filesystem.read")
	third := confirm()
	harness.app.Post(func() { grants = plugins.CapabilityGrants(third) })
	harness.app.Settle()
	if !slices.Equal(grants.Granted, []string{"plugin.storage"}) || !slices.Equal(grants.Pending, []string{"filesystem.read"}) {
		test.Fatalf("重新加入的文件权限应等待首次确认：%+v", grants)
	}
}

func TestPluginGrantUpdateRequiresMatchingCommit(test *testing.T) {
	current := pluginSearchRecord(test, hostTestPluginID, true)
	current.Manifest.Capabilities = []string{"network"}
	candidate := current.Clone()
	candidate.Manifest.Version = "2.0.0"
	candidate.Manifest.Capabilities = []string{"network", "plugin.storage"}
	candidate.TransactionID = "new"
	preview := install.Preview{Current: &current, Manifest: candidate.Manifest, Source: candidate.Source}
	var scope *core.Scope
	app := nsgotest.Start(test, func(cx *core.Scope) core.Node {
		scope = cx
		return core.View{}
	})
	var grants settingsview.PluginPermissions
	var err error
	app.Post(func() {
		err = settingsview.SavePluginGrants(scope, hostTestPluginID, current.Manifest.Capabilities, nil)
	})
	app.Settle()
	if err != nil {
		test.Fatal(err)
	}
	for _, result := range []installflow.State{
		{Revision: 8, Phase: installflow.Idle, Error: true},
		{Revision: 8, Phase: installflow.Unavailable, Error: true, RecoveryRequired: true},
		{Revision: 8, Phase: installflow.Complete, Records: []catalog.Record{current}},
	} {
		app.Post(func() {
			pending := pluginGrantUpdate{revision: 6, preview: &preview}
			err = pending.finish(scope, result)
			if retryErr := pending.finish(scope, installflow.State{Revision: 9, Phase: installflow.Complete, Records: []catalog.Record{candidate}}); retryErr != nil {
				err = retryErr
			}
			grants = settingsview.ReadPluginPermissions(scope, hostTestPluginID, candidate.Manifest.Capabilities)
		})
		app.Settle()
		if (err != nil) != (result.Phase == installflow.Complete) || len(grants.Granted) != 0 || grants.PolicyVersion != 1 {
			test.Fatalf("%s 后不应写入授权：%+v %v", result.Phase, grants, err)
		}
	}
}

func TestPluginInstallCancelPreviewAndClose(t *testing.T) {
	h := startHostInstallHarness(t)
	filename := hostPluginPackage(t, "demo.nspp", "1.0.0", nil)
	panelID := h.surface.Config().ID
	var store *install.Store

	// 两个场景顺序驱动同一宿主，验证正式应用的单主面板生命周期。
	// 原生 StartApp 的清理不关闭实际宿主，不能为每个子场景再开一个共享绘制设备的应用。
	// Surface 的断言绑定父 testing.T，因此用阶段日志而非共享它的 t.Run。
	for _, stage := range []struct {
		name        string
		closeWindow bool
	}{
		{name: "取消预览"},
		{name: "关闭隐藏后结束设置", closeWindow: true},
	} {
		t.Logf("阶段：%s", stage.name)
		h.deliver(filename)
		if store == nil {
			store = h.store(t)
		}
		h.surface.WaitFor("id:plugin-preview", 3*time.Second)
		if stage.closeWindow {
			// 正式宿主把关闭请求转换为隐藏；隐藏不应取消预览或清理会话。
			if h.surface.Close() {
				t.Fatal("settings close request should be canceled and converted to hide")
			}
			h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })
			h.surface.Find("id:plugin-preview")
			if len(store.Snapshot()) != 0 {
				t.Fatal("hiding settings committed the package")
			}

			// 真正结束正文才销毁 Holder，并触发 installflow 的 Cancel 清理。
			h.app.Post(func() { h.panel.Focus() })
			h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
			h.surface.Key("ctrl+q")
		} else {
			h.surface.Press("id:plugin-preview-cancel")
		}
		h.app.WaitUntil(3*time.Second, func() bool {
			entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
			state := h.state(t)
			return err == nil && len(entries) == 0 && state.Preview == nil &&
				state.Phase == installflow.Idle
		})
		if len(store.Snapshot()) != 0 {
			t.Fatal("cancel, hide or end committed the package")
		}
		if current := launcherPanel(t, h.app); current.Config().ID != panelID {
			t.Fatal("取消、隐藏或结束设置不应替换主面板")
		}
	}
}

// TestPluginInstallCancelThenReimport 使用生产接收函数与设置按钮验证取消后可重新导入。
// 旧请求晚到的确定性交错由 worker 回归覆盖；这里验证真实宿主的正常交互路径。
func TestPluginInstallCancelThenReimport(t *testing.T) {
	h := startHostInstallHarness(t)
	var store *install.Store
	for _, fixture := range []struct {
		name    string
		version string
	}{
		{name: "first.nspp", version: "1.0.0"},
		{name: "second.nspp", version: "2.0.0"},
	} {
		h.deliver(hostPluginPackage(t, fixture.name, fixture.version, nil))
		if store == nil {
			store = h.store(t)
		}
		h.surface.WaitFor("id:plugin-preview", 3*time.Second)
		state := h.state(t)
		if state.Phase != installflow.Previewing || state.Preview == nil ||
			state.Preview.Manifest.Version != fixture.version ||
			h.surface.Find("id:plugin-preview-version").Text != fixture.version {
			t.Fatalf("重新导入没有保留正确预览: %+v", state)
		}
		if len(store.Snapshot()) != 0 {
			t.Fatal("预览或取消意外提交了插件")
		}
		h.surface.Press("id:plugin-preview-cancel")
		h.surface.WaitUntil(3*time.Second, func() bool {
			state := h.state(t)
			return state.Phase == installflow.Idle && state.Preview == nil
		})
		entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
		if err != nil || len(entries) != 0 || len(store.Snapshot()) != 0 {
			t.Fatalf("取消后未清理暂存或意外提交: entries=%v, error=%v", entries, err)
		}
	}
}

func TestPluginInstallFileDrop(test *testing.T) {
	harness := startHostInstallHarness(test)
	filename := hostPluginPackage(test, "示例 #1.nspp", "1.0.0", nil)
	uri := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(filename)}).String()
	harness.surface.Press("id:launcher-brand")
	harness.surface.Press("id:app-settings-nav-plugins")
	store := harness.store(test)
	harness.surface.WaitFor("id:plugin-list", 3*time.Second)
	const target = "id:plugin-settings-page"
	for _, scenario := range []struct {
		uris []string
		want string
	}{
		{[]string{uri, uri}, installflow.MessageManyFiles},
		{[]string{"file:///C:/not-a-plugin.zip"}, installflow.MessageFile},
		{[]string{"https://example.com/file.nspp"}, installflow.MessageFile},
		{[]string{"file://remote/share/file.nspp"}, installflow.MessageFile},
		{[]string{uri + "?query"}, installflow.MessageFile},
		{[]string{uri + "#fragment"}, installflow.MessageFile},
	} {
		harness.surface.DropFiles(target, scenario.uris...)
		harness.surface.Find("id:plugin-notice >> text:" + scenario.want)
		if state := harness.state(test); state.Phase != installflow.Idle || state.Preview != nil {
			test.Fatalf("非法拖放改变了安装状态：%+v", state)
		}
	}
	harness.surface.DropFiles("id:plugin-list-empty", uri)
	harness.surface.WaitFor("id:plugin-preview", 3*time.Second)
	if source := harness.surface.Find("id:plugin-preview-source").Text; source != "本地文件 · 示例 #1.nspp" {
		test.Fatalf("拖放来源 = %q", source)
	}
	if len(store.Snapshot()) != 0 || harness.surface.Find(target).Events.Has(nsgotest.EventFileDrop) {
		test.Fatal("拖放后不应直接安装或继续接受覆盖预览的拖放")
	}
	harness.surface.Press("id:plugin-preview-cancel")
	harness.surface.WaitFor("id:plugin-list", 3*time.Second)
	if len(store.Snapshot()) != 0 || !harness.surface.Find(target).Events.Has(nsgotest.EventFileDrop) {
		test.Fatal("取消预览后未恢复拖放入口或错误提交了安装")
	}
}

func TestPluginInstallFilePickerAndDuplicateInputs(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("文件选择器 hook 只验证回调；原生视图使用生产接收函数，系统选择器需独立实测")
	}
	h := startHostInstallHarness(t)
	first := hostPluginPackage(t, "first.nspp", "1.0.0", nil)
	second := hostPluginPackage(t, "second.nspp", "2.0.0", nil)
	h.surface.Press("id:launcher-brand")
	h.surface.Press("id:app-settings-nav-plugins")
	store := h.store(t)
	h.surface.WaitFor("id:plugin-list", 3*time.Second)

	// 用户取消选择无安装副作用，选择器选项也确实是单个专用包。
	h.surface.Press("id:plugin-import-more")
	h.surface.Press("id:plugin-import-local")
	if len(h.app.FilePicks) != 1 || h.app.FilePicks[0].Limit != 1 ||
		!slices.Equal(h.app.FilePicks[0].Types, []string{install.Extension}) {
		t.Fatalf("file picker options = %+v", h.app.FilePicks)
	}
	if len(store.Snapshot()) != 0 || h.surface.Exists("id:plugin-preview") {
		t.Fatal("picker cancellation changed installation")
	}
	// 选择器请求已声明 Limit=1，NSGo 会在回调前截断多余文件；
	// 多路径拒绝由生产接收函数直接验证，避免把第一个包误当成单选结果。
	h.deliver(first, second)
	if state := h.state(t); state.Phase != installflow.Idle || len(store.Snapshot()) != 0 ||
		h.surface.Exists("id:plugin-preview") {
		t.Fatalf("multiple selected files changed install state: %+v", state)
	}
	h.app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: first}} }
	h.surface.Press("id:plugin-import-more")
	h.surface.Press("id:plugin-import-local")
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	h.deliver(second)
	if got := h.surface.Find("id:plugin-preview-version").Text; got != "1.0.0" {
		t.Fatalf("duplicate input replaced pending preview: %q", got)
	}
	if len(store.Snapshot()) != 0 {
		t.Fatal("duplicate inputs committed a package")
	}
	h.surface.Press("id:plugin-preview-cancel")
}

func TestPluginInstallCompatibilityRejected(t *testing.T) {
	h := startHostInstallHarness(t)
	var store *install.Store

	// 拒绝后的安装器可继续接收下一包；各阶段复用同一原生宿主与 Store。
	for _, stage := range []struct {
		name   string
		modify func(*manifest.Manifest)
	}{
		{"host API", func(m *manifest.Manifest) { m.HostAPIVersion = 2 }},
		{"runtime", func(m *manifest.Manifest) { m.Runtime.NSGo = "0.4.0" }},
		{"capability", func(m *manifest.Manifest) { m.Capabilities = []string{"filesystem.read"} }},
	} {
		t.Logf("阶段：%s", stage.name)
		before := h.state(t).Revision
		h.deliver(hostPluginPackage(t, "incompatible.nspp", "1.0.0", stage.modify))
		if store == nil {
			store = h.store(t)
		}
		// 必须观察本次请求的新快照，不能把上次的错误误当作本次校验完成。
		h.surface.WaitUntil(3*time.Second, func() bool {
			state := h.state(t)
			return state.Revision > before && state.Phase == installflow.Idle && state.Error
		})
		if h.surface.Exists("id:plugin-preview") || len(store.Snapshot()) != 0 {
			t.Fatal("incompatible package reached preview or installation")
		}
		entries, err := os.ReadDir(filepath.Join(h.root, "staging"))
		if err != nil || len(entries) != 0 {
			t.Fatalf("拒绝包后未释放暂存: entries=%v, error=%v", entries, err)
		}
	}
}

func TestPluginInstallPreviewSurvivesThemeChange(t *testing.T) {
	h := startHostInstallHarness(t)
	h.deliver(hostPluginPackage(t, "demo.nspp", "1.0.0", nil))
	store := h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	h.surface.Press("id:app-settings-nav-appearance")
	h.surface.Focus("id:app-settings-theme")
	h.surface.Key("down")
	h.surface.Key("down")
	h.surface.Key("down")
	h.surface.Key("enter")
	h.surface.Press("id:app-settings-nav-plugins")
	h.surface.Find("id:plugin-preview")
	if h.state(t).Preview.Manifest.Version != "1.0.0" || len(store.Snapshot()) != 0 {
		t.Fatal("theme change reset or committed pending preview")
	}
	h.surface.Press("id:plugin-preview-cancel")
}
