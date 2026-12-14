//go:build windows && integration

package app

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const launchTestID = "dev.nspark.test.launch"

// 普通 go test 没有应用 ID，NSGo 不会启用 Windows 单实例转交。单独链接测试程序并隔离数据目录。
func TestWindowsPluginLaunchHandoff(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("通过 go test 构建独立的 NSGo 消息循环")
	}
	root := test.TempDir()
	executable := filepath.Join(root, "launch.test.exe")
	ctx, cancel := context.WithTimeout(test.Context(), 90*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "test", "-c", "-mod=readonly", "-tags=integration",
		"-ldflags", "-X github.com/nsgo-dev/nsgo/core.appID="+launchTestID, "-o", executable, ".")
	if output, err := build.CombinedOutput(); err != nil {
		test.Fatalf("构建文件交付测试程序失败，%v\n%s", err, output)
	}
	if err := os.Mkdir(filepath.Join(root, launchTestID), 0o700); err != nil {
		test.Fatal(err)
	}
	launch := func(name, version string) *exec.Cmd {
		filename := hostPluginPackage(test, name, version, nil)
		command := exec.CommandContext(ctx, executable, "-test.timeout=20s", "-test.run=^TestPluginLaunchProcess$", filepath.Base(filename))
		command.Dir = filepath.Dir(filename)
		command.Env = append(os.Environ(), "APPDATA="+root, "LOCALAPPDATA="+root, "NSPARK_LAUNCH_TEST_ROOT="+root)
		command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		return command
	}
	first := launch("首次 打开.nspp", "1.0.0")
	second := launch("再次 打开.NSPP", "2.0.0")
	output, err := first.StdoutPipe()
	if err != nil {
		test.Fatal(err)
	}
	var diagnostics bytes.Buffer
	first.Stderr = &diagnostics
	if err := first.Start(); err != nil {
		test.Fatal(err)
	}
	defer func() {
		cancel()
		if first.ProcessState == nil {
			_ = first.Wait()
		}
	}()
	scanner := bufio.NewScanner(output)
	var ready, received bool
	var transcript strings.Builder
	for scanner.Scan() {
		fmt.Fprintln(&transcript, scanner.Text())
		switch scanner.Text() {
		case "ready":
			if ready {
				test.Fatal("首个安装包重复交付")
			}
			ready = true
			if result, err := second.CombinedOutput(); err != nil || bytes.Contains(result, []byte("ready")) {
				test.Fatalf("第二个启动进程未完成单实例转交，%v\n%s", err, result)
			}
			fmt.Fprintln(&transcript, "第二个启动进程已退出")
		case "received":
			received = true
		}
	}
	if err := first.Wait(); err != nil || scanner.Err() != nil || !ready || !received {
		test.Fatalf("未完成两次预览，%v，%v\n%s%s", err, scanner.Err(), transcript.String(), diagnostics.String())
	}
	store, err := installflow.OpenLocalStore(test.Context(), filepath.Join(root, launchTestID))
	if err != nil {
		test.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	}()
	if len(store.Snapshot()) != 0 {
		test.Fatal("重开安装目录后发现未确认的安装记录")
	}
}

// 子进程只使用正式文件筛选、事件交付和安装预览，不注册托盘、快捷键或系统文件关联。
func TestPluginLaunchProcess(test *testing.T) {
	root := os.Getenv("NSPARK_LAUNCH_TEST_ROOT")
	if root == "" || core.App().ID != launchTestID {
		test.Skip("仅供单实例交付测试子进程使用")
	}
	if !filepath.IsAbs(root) || os.Getenv("APPDATA") != root || os.Getenv("LOCALAPPDATA") != root {
		test.Fatal("子进程数据目录没有隔离")
	}
	// NSGo 在 main 所在线程创建 HWND。testing 单独启动用例 goroutine，需固定消息循环所在线程。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var previews, reopens int
	nsgo.Run(func(scope *core.Scope) {
		desktop.SetShutdownMode(scope, desktop.ShutdownOnExplicit)
		desktop.OnReopen(scope, func() {
			reopens++
		})
		settings, receive, refresh, _, _ := pluginSettingsOptions(scope.Context(), scope, installflow.Options{
			Policy: installflow.DefaultPolicy(), OpenStore: installflow.OpenLocalStore,
		}, nil, nil, nil, nil, nil)
		waiting := false
		scope.AfterFunc(12*time.Second, scope.Quit)
		scope.Effect(func() {
			state := settings.Plugins.State()
			if state.Error || len(state.Records) != 0 || settings.Plugins.Notice() != "" {
				test.Errorf("安装预览异常，阶段 %s，提示 %s %s", state.Phase, state.Message, settings.Plugins.Notice())
				scope.Quit()
				return
			}
			if state.Phase == installflow.Previewing && !waiting {
				if state.Preview == nil || state.Preview.Manifest.ID != hostTestPluginID ||
					state.Preview.Manifest.Version != fmt.Sprintf("%d.0.0", previews+1) || settings.Section.Get() != settingsview.SectionPlugins {
					test.Error("交付的插件版本、身份或设置分组不正确")
					scope.Quit()
					return
				}
				previews++
				waiting = true
				scope.Post(settings.Plugins.Cancel)
			} else if state.Phase == installflow.Idle && waiting {
				waiting = false
				if previews == 1 {
					fmt.Println("ready")
				} else {
					scope.Quit()
				}
			}
		})
		bindPluginLaunch(scope, receive, refresh)
	}, nsgo.InstanceKey(root), nsgo.LaunchFiles(pluginLaunchFiles))
	if previews == 2 && reopens == 1 {
		fmt.Println("received")
	} else if previews != 0 || reopens != 0 {
		test.Errorf("收到 %d 个预览和 %d 个重新打开事件", previews, reopens)
	}
}
