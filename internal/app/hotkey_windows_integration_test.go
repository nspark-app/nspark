//go:build windows && integration

package app

import (
	"bufio"
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestNativeLauncherHotkeyExternalConflictAndReplacement 用独立进程制造真实 RegisterHotKey 占用。
// 它验证系统注册、冲突/回退和旧组合释放，不模拟物理按键、前台切换或跨显示器唤起。
func TestNativeLauncherHotkeyExternalConflictAndReplacement(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 NSGo Windows 原生注册；通过带 integration 标签的官方 CLI 运行")
	}
	exe := buildHotkeyHolder(t)
	const (
		oldKey      = "ctrl+alt+shift+f21"
		candidate   = "ctrl+alt+shift+f22"
		modifiers   = "7"
		oldVK       = "132"
		candidateVK = "133"
	)
	// 自制极少使用的组合若已由真实应用占用则跳过，不改变或关闭其他应用的快捷键。
	if probeHotkey(t, exe, modifiers, oldVK) != "free" {
		t.Skip("测试原组合已被其他应用占用")
	}
	release := holdExternalHotkey(t, exe, modifiers, candidateVK)

	var controller *launcherHotkey
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		panel := desktop.OpenPanel(cx, desktop.PanelOptions{Width: 300, Height: 80},
			func(*core.Scope) core.Node { return core.Text{Content: "隔离全局快捷键冲突与替换验证"} })
		panel.Show()
		controller = startLauncherHotkey(cx, oldKey, panel.Toggle, registerLauncherKey,
			func(key string) error { return cx.Storage().SetItem("launcher.hotkey", key) })
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"launcher.hotkey": oldKey}))
	waitLauncherController(t, app, controller, oldKey, desktop.HotKeyRegistered, "")

	// 独立进程持有候选时，真正的系统拒绝不能覆盖保存值或吞掉原快捷键。
	postHotkey(t, app, func() { controller.change(candidate) })
	waitLauncherController(t, app, controller, oldKey, desktop.HotKeyRegistered, launcherKeyTakenMessage)
	if probeHotkey(t, exe, modifiers, oldVK) != "taken" {
		t.Fatal("候选冲突后原组合未恢复系统注册")
	}
	if value, ok := app.Storage().GetItem("launcher.hotkey"); !ok || value != oldKey {
		t.Fatal("真实系统冲突改写了保存配置")
	}

	// 外部 holder 释放后显式重试，候选应独占注册；旧组合必须可由别的进程注册。
	release()
	postHotkey(t, app, func() { controller.change(candidate) })
	waitLauncherController(t, app, controller, candidate, desktop.HotKeyRegistered, "")
	if probeHotkey(t, exe, modifiers, candidateVK) != "taken" {
		t.Fatal("新组合未在系统持有")
	}
	if probeHotkey(t, exe, modifiers, oldVK) != "free" {
		t.Fatal("成功替换后旧组合仍被宿主占用")
	}
	if value, ok := app.Storage().GetItem("launcher.hotkey"); !ok || value != candidate {
		t.Fatal("实际注册成功后未保存新组合")
	}

	// 应用 owner 释放后当前键也应可由外部进程登记，不依赖进程退出替代清理。
	postHotkey(t, app, controller.active.dispose)
	if probeHotkey(t, exe, modifiers, candidateVK) != "free" {
		t.Fatal("释放应用绑定后系统仍持有新组合")
	}
}

// waitLauncherController 在图线程核对保存值、最终平台状态和事务完成。
func waitLauncherController(
	t *testing.T,
	app *nsgotest.App,
	controller *launcherHotkey,
	key string,
	state core.HotKeyState,
	notice string,
) {
	t.Helper()
	app.WaitUntil(5*time.Second, func() bool {
		matched := make(chan bool, 1)
		app.Post(func() {
			matched <- controller.value.Get() == key && controller.status.Get() == state &&
				!controller.busy.Get() && controller.notice.Get() == notice
		})
		app.Settle()
		return <-matched
	})
}

// buildHotkeyHolder 仅构建仓库自制测试工具，输出放在新 TempDir，不执行下载包或插件代码。
func buildHotkeyHolder(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "hotkey-holder.exe")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	// 官方 CLI 从临时 run 目录启动测试；使用编译时源码路径，不依赖进程 cwd。
	_, source, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(source) {
		t.Fatal("无法定位测试源码目录；请使用未裁剪源码路径的官方 CLI 运行")
	}
	command := exec.CommandContext(ctx, "go", "build", "-o", exe, "./testdata/hotkey-holder")
	command.Dir = filepath.Dir(source)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("构建隔离快捷键 holder：%v\n%s", err, output)
	}
	return exe
}

// holdExternalHotkey 保持进程标准输入打开以持有注册，明确等待启动/失败并在 Cleanup 等待退出。
func holdExternalHotkey(t *testing.T, exe, mods, key string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, exe, "hold", mods, key)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		input.Close()
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	if err := command.Start(); err != nil {
		input.Close()
		t.Fatal(err)
	}
	waited := false
	release := func() {
		if waited {
			return
		}
		waited = true
		_ = input.Close()
		if err := command.Wait(); err != nil {
			t.Errorf("隔离快捷键 holder 未正常释放：%v\n%s", err, diagnostics.String())
		}
	}
	t.Cleanup(release)

	// 只接收一个启动状态；EOF/进程失败也返回，而不是只等待成功标志。
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(output).ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()
	select {
	case state := <-ready:
		if state == "taken" {
			release()
			t.Skip("候选测试组合已被其他应用占用")
		}
		if state != "held" {
			release()
			t.Fatalf("holder 未确认注册：%q\n%s", state, diagnostics.String())
		}
	case <-ctx.Done():
		cancel()
		release()
		t.Fatal("holder 未及时启动")
	}
	return release
}

// probeHotkey 从另一个短命进程探测注册；成功立即注销，不在重注册尚未结束时抢占候选。
func probeHotkey(t *testing.T, exe, mods, key string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, exe, "probe", mods, key)
	output, err := command.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("系统快捷键探测失败：%v\n%s", err, exit.Stderr)
		}
		t.Fatalf("系统快捷键探测失败：%v", err)
	}
	state := strings.TrimSpace(string(output))
	if state != "free" && state != "taken" {
		t.Fatalf("未知探测状态：%q", state)
	}
	return state
}
