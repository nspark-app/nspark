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

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/platform/windows"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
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
		waitMemorySample(test, directory)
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
	waitMemorySample(test, directory)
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

func waitMemorySample(test *testing.T, directory string) {
	test.Helper()
	before := memoryScenarioStats()
	if err := os.Mkdir(filepath.Join(directory, "ready-"+strconv.Itoa(os.Getpid())), 0o700); err != nil {
		test.Fatal(err)
	}
	// 采样期间不轮询视图树、不主动触发 GC，也不推进测试时钟。
	deadline := time.NewTimer(3 * time.Minute)
	defer deadline.Stop()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-test.Context().Done():
			test.Fatal(test.Context().Err())
		case <-deadline.C:
			test.Fatal("等待采样结束超时")
		case <-poll.C:
			_, err := os.Stat(filepath.Join(directory, "done"))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				test.Fatal(err)
			}
			after := memoryScenarioStats()
			data, err := json.Marshal(map[string]any{"before": before, "after": after, "pid": os.Getpid()})
			if err != nil {
				test.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "runtime.json"), data, 0o600); err != nil {
				test.Fatal(err)
			}
			return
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
