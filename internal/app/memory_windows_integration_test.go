//go:build windows && integration

package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/platform/windows"
	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
	"github.com/nspark-dev/nspark/internal/search"
)

// 各工况启动独立的原生测试进程，由外部 PowerShell 采样，避免将采样器计入宿主。
func TestNativeMemoryScenario(test *testing.T) {
	directory := os.Getenv("NSPARK_MEMORY_RUN_DIR")
	if nsgotest.Target() != "windows" || directory == "" {
		test.Skip("需要通过 Windows 内存采样脚本启动")
	}
	scenario := os.Getenv("NSPARK_MEMORY_SCENARIO")
	if !filepath.IsAbs(directory) || (scenario != "cold-idle" && scenario != "plugin" && scenario != "control-window") {
		test.Fatal("无效的采样目录或工况")
	}
	if scenario == "control-window" {
		app := nsgotest.StartApp(test, func(scope *core.Scope) {
			desktop.OpenWindow(scope, desktop.WindowOptions{Title: "NSpark 采样对照", Width: 800, Height: 520}, func(*core.Scope) core.Node {
				return core.Text{TestID: "memory-control", Content: "NSpark"}
			})
		}, testDesktopEnvironment())
		window := app.Surface("id:memory-control")
		window.WaitFor("id:memory-control", 5*time.Second)
		if err := waitMemorySample(test.Context(), directory); err != nil {
			test.Fatal(err)
		}
		if !window.WindowState().Visible || !window.Exists("id:memory-control") {
			test.Fatal("采样结束时对照窗口不可用")
		}
		return
	}
	root := test.TempDir()
	if scenario == "plugin" {
		source, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(counterPluginSource)}}, "main.tsx")
		if err != nil {
			test.Fatal(err)
		}
		record := pluginSearchRecord(test, uiPluginID, true)
		record.Manifest.Name = "计数器夹具"
		writeUIPluginInstallation(test, root, record, source)
	}
	opened := make(chan struct{})
	application := New(windows.SettingsEntries(), noApplications, nil, nil, nil, installflow.Options{
		Policy: installflow.DefaultPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			store, err := install.OpenStore(ctx, root)
			if err == nil {
				close(opened)
			}
			return store, err
		},
	})
	app := nsgotest.StartApp(test, func(scope *core.Scope) { application.start(test.Context(), scope) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.WaitFor("id:launcher-query", 5*time.Second)
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		test.Fatal("等待安装存储初始化超时")
	}
	if scenario == "plugin" {
		panel.Type("id:launcher-query", "timestamp")
		panel.WaitFor("role:option 计数器夹具", 5*time.Second)
		panel.Press("id:launcher-results >> role:option 计数器夹具")
		panel.WaitFor("id:plugin-ui-add", 5*time.Second)
		panel.Press("id:plugin-ui-add")
		panel.WaitUntil(5*time.Second, func() bool { return panel.Find("id:plugin-ui-value").Text == "1" })
	}
	app.Settle()
	if err := waitMemorySample(test.Context(), directory); err != nil {
		test.Fatal(err)
	}
	if !panel.WindowState().Visible || len(windowSurfaces(app)) != 1 {
		test.Fatal("采样结束时窗口状态与预期不符")
	}
	if scenario == "plugin" && panel.Find("id:plugin-ui-value").Text != "1" {
		test.Fatal("采样结束时计数器状态发生变化")
	}
	if scenario == "cold-idle" && !panel.Exists("id:launcher-query") {
		test.Fatal("采样结束时启动器已离开搜索页")
	}
}

const memoryAppID = "dev.nspark.test.memory"

// 独立消息循环使用真实系统时钟和托盘。只接受脚本为本轮创建的独占应用目录。
func TestStandaloneMemoryScenario(test *testing.T) {
	directory := os.Getenv("NSPARK_MEMORY_RUN_DIR")
	if directory == "" || core.App().ID != memoryAppID {
		test.Skip("仅供独立采样进程使用")
	}
	if !filepath.IsAbs(directory) || os.Getenv("APPDATA") != directory || os.Getenv("LOCALAPPDATA") != directory {
		test.Fatal("未隔离采样进程的数据目录")
	}
	scenario := os.Getenv("NSPARK_MEMORY_SCENARIO")
	switch scenario {
	case "control-process":
		if err := waitMemorySample(test.Context(), directory); err != nil {
			test.Fatal(err)
		}
		return
	case "cold-idle", "plugin", "control-window", "control-loop":
	default:
		test.Fatal("无效的采样工况")
	}
	root := test.TempDir()
	if scenario == "plugin" {
		const ready = `import { host } from "nsgo";
const write = value => host.call("plugin.storage.setItem", {version: 1, key: "ready", value});
host.on("plugin.entry.update", () => write("finished"));
write("mounted");`
		source, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(counterPluginSource + ready)}}, "main.tsx")
		if err != nil {
			test.Fatal(err)
		}
		record := pluginSearchRecord(test, uiPluginID, true)
		record.Manifest.Capabilities = []string{capability.Storage}
		record.Manifest.Singleton = true
		writeUIPluginInstallation(test, root, record, source)
	}
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	opened := make(chan *install.Store, 1)
	application := New(windows.SettingsEntries(), noApplications, nil, nil, nil, installflow.Options{
		Policy: policy,
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			store, err := install.OpenStore(ctx, root)
			if err == nil {
				opened <- store
			}
			return store, err
		},
	})
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	finished := make(chan error, 1)
	nsgo.Run(func(scope *core.Scope) {
		if scope.DataDir() != filepath.Join(directory, memoryAppID) {
			finished <- errors.New("采样目录与应用数据目录不匹配")
			scope.Quit()
			return
		}
		switch scenario {
		case "control-loop":
			desktop.SetShutdownMode(scope, desktop.ShutdownOnExplicit)
		case "control-window":
			desktop.OpenWindow(scope, desktop.WindowOptions{Title: "NSpark 采样对照", Width: 800, Height: 520}, func(*core.Scope) core.Node {
				return core.Text{Content: "NSpark"}
			})
		default:
			application.start(ctx, scope)
		}
		scope.Cleanup(cancel)
		go func() {
			err := runStandaloneSample(ctx, directory, scenario, scope, application, opened)
			finished <- err
			scope.Post(scope.Quit)
		}()
	}, nsgo.InstanceKey(directory), nsgo.LaunchFiles(nil))
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			test.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		test.Fatal("采样进程提前退出")
	}
}

func runStandaloneSample(ctx context.Context, directory, scenario string, scope *core.Scope, application *Application, opened <-chan *install.Store) error {
	startup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var data *pluginstorage.Plugin
	if scenario == "cold-idle" || scenario == "plugin" {
		select {
		case store := <-opened:
			if scenario == "plugin" {
				var err error
				data, err = store.PluginStorage(uiPluginID)
				if err != nil {
					return err
				}
				if err := openMemoryPlugin(startup, scope, application); err != nil {
					return err
				}
				if err := waitMemoryPluginReceipt(startup, data, "mounted"); err != nil {
					return err
				}
			}
		case <-startup.Done():
			return startup.Err()
		}
	}
	select {
	case <-startup.Done():
		return startup.Err()
	case <-time.After(time.Second):
	}
	cancel()
	if err := waitMemorySample(ctx, directory); err != nil || data == nil {
		return err
	}
	verify, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := openMemoryPlugin(verify, scope, application); err != nil {
		return err
	}
	return waitMemoryPluginReceipt(verify, data, "finished")
}

func openMemoryPlugin(ctx context.Context, scope *core.Scope, application *Application) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		result := make(chan error, 1)
		scope.Post(func() {
			result <- application.openPluginEntry(search.Entry{ID: "plugin:" + uiPluginID, Kind: search.Plugin})
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-result:
			if !errors.Is(err, errPluginNotRunnable) {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func waitMemoryPluginReceipt(ctx context.Context, data *pluginstorage.Plugin, want string) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		value, found, err := data.GetItem(ctx, "ready")
		if err != nil || (found && value == want) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func waitMemorySample(ctx context.Context, directory string) error {
	before := memoryScenarioStats()
	if err := os.Mkdir(filepath.Join(directory, "ready-"+strconv.Itoa(os.Getpid())), 0o700); err != nil {
		return err
	}
	// 采样期间不轮询视图树、不主动触发 GC，也不推进测试时钟。
	deadline := time.NewTimer(3 * time.Minute)
	defer deadline.Stop()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("等待采样结束超时")
		case <-poll.C:
			_, err := os.Stat(filepath.Join(directory, "done"))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			after := memoryScenarioStats()
			data, err := json.Marshal(map[string]any{"before": before, "after": after, "pid": os.Getpid()})
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(directory, "runtime.json"), data, 0o600)
		}
	}
}

// Sys 减去已归还操作系统的空闲堆页是 Go 运行时占用的近似值。
func memoryScenarioStats() map[string]uint64 {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return map[string]uint64{
		"heapAlloc": stats.HeapAlloc, "heapInuse": stats.HeapInuse,
		"runtimeBytes": stats.Sys - stats.HeapReleased, "gcCount": uint64(stats.NumGC),
	}
}
