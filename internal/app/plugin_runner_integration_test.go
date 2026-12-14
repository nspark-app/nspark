//go:build integration

package app

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const uiPluginID = "dev.fixture.ui"

const counterPluginSource = `import { mount, signal, Text, View } from "nsgo";
import { Button } from "nsgo/ui";
const count = signal(0);
mount(() => (
	<View>
		<Text testID="plugin-ui-value">{String(count())}</Text>
		<Button testID="plugin-ui-add" text="增加" onPress={() => count.set(count() + 1)} />
	</View>
));`

// startUIPluginHost 安装并打开计数夹具，返回已进入插件正文的宿主。
// 夹具入口由测试自行编译，不读取或执行真实用户插件。
func startUIPluginHost(t *testing.T) *hostInstallHarness {
	t.Helper()
	return startUIPluginSource(t, counterPluginSource)
}

// startUIPluginSource 只编译测试自制入口，与正式安装器和运行器组合运行。
func startUIPluginSource(t *testing.T, source string) *hostInstallHarness {
	t.Helper()
	h := startHostInstallHarness(t)
	record := pluginSearchRecord(t, uiPluginID, true)
	record.Manifest.Name = "界面夹具插件"
	record.Manifest.Description = "内嵌运行面板夹具"
	record.Manifest.Keywords = []string{"界面互动"}
	code, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(source)}}, "main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	writeUIPluginInstallation(t, h.root, record, code)
	h.app.Post(h.startup)
	h.app.Settle()

	// 原生窗口的可见状态先于输入框恢复；等宿主确认可见并挂载 Input 后再输入。
	h.surface.WaitFor("id:launcher-query", time.Second)
	h.surface.Type("id:launcher-query", "界面互动")
	h.surface.WaitFor("role:option 界面夹具插件", 3*time.Second)
	h.surface.Press("id:launcher-results >> role:option 界面夹具插件")
	h.surface.WaitFor("id:plugin-ui-value", 5*time.Second)

	return h
}

// TestPluginRunnerRunsInstalledUIBundle 走正式安装器与真实 TSX 会话：
// 从搜索结果打开插件、在主面板内渲染 nsgo/ui 组件并交互，最后返回搜索。
func TestPluginRunnerRunsInstalledUIBundle(t *testing.T) {
	h := startUIPluginHost(t)
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "0" {
		t.Fatalf("plugin initial value = %q", got)
	}
	if h.surface.Exists("id:plugin-runtime-error") {
		t.Fatal("installed UI bundle failed to run")
	}
	h.surface.Press("id:plugin-ui-add")
	h.app.WaitUntil(3*time.Second, func() bool {
		return h.surface.Find("id:plugin-ui-value").Text == "1"
	})
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

// TestPluginRunnerUIStateSurvivesNativeHideRestore 在真实 Windows 面板上验证：
// 关闭请求隐藏和快捷键 Toggle 恢复在恢复期内保留同一插件会话与页面状态，
// 期满后重新打开为新会话。不要求抢占系统前台，也不验证墙钟时长或 DPI/多屏。
func TestPluginRunnerUIStateSurvivesNativeHideRestore(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口的隐藏与恢复")
	}
	h := startUIPluginHost(t)
	h.surface.Press("id:plugin-ui-add")
	h.app.WaitUntil(3*time.Second, func() bool {
		return h.surface.Find("id:plugin-ui-value").Text == "1"
	})

	// 正式宿主把关闭请求转换为隐藏；恢复期内不得重建正文。
	if h.surface.Close() {
		t.Fatal("关闭请求不应销毁主面板")
	}
	h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })

	// 托盘与快捷键恢复共用 Focus 路径；页面状态应来自同一会话。
	h.app.Post(h.panel.Focus)
	h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "1" {
		t.Fatalf("恢复后插件页面状态 = %q，期望保留 1", got)
	}
	if h.surface.Exists("id:plugin-runtime-loading") || h.surface.Exists("id:plugin-runtime-error") {
		t.Fatal("隐藏或恢复重建了插件会话")
	}

	// 全局快捷键入口走 Toggle：再次隐藏后由同一按键恢复同一会话。
	if h.surface.Close() {
		t.Fatal("快捷键隐藏前的关闭请求不应销毁主面板")
	}
	h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })
	h.app.Post(h.panel.Toggle)
	h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "1" {
		t.Fatalf("快捷键恢复后插件页面状态 = %q，期望保留 1", got)
	}

	// 恢复期届满后关闭真实会话；重新打开必须得到新会话，而不是旧页面状态。
	if h.surface.Close() {
		t.Fatal("恢复期届满前的关闭请求不应销毁主面板")
	}
	h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })
	h.app.Advance(settingsview.DefaultPluginRecovery + time.Second)
	h.app.Post(h.panel.Focus)
	h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
	h.surface.WaitFor("id:launcher-query", time.Second)
	if h.surface.Exists("id:plugin-ui-value") {
		t.Fatal("恢复期届满后仍保留了插件正文")
	}
	h.surface.Type("id:launcher-query", "界面互动")
	h.surface.WaitFor("role:option 界面夹具插件", 3*time.Second)
	h.surface.Press("id:launcher-results >> role:option 界面夹具插件")
	h.surface.WaitFor("id:plugin-ui-value", 5*time.Second)
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "0" {
		t.Fatalf("恢复期满后重新打开的初始值 = %q，期望新会话为 0", got)
	}
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

// TestPluginRunnerUIStateSurvivesNativeBlurRestore 仅在显式允许前台切换的桌面运行。
// Windows 可拒绝后台进程取得前台；脚本输入和 Visible 都不能代替真实 Focused 断言。
func TestPluginRunnerUIStateSurvivesNativeBlurRestore(t *testing.T) {
	if nsgotest.Target() != "windows" || os.Getenv("NSPARK_TEST_FOREGROUND") != "1" {
		t.Skip("需在允许测试窗口切换前台的 Windows 桌面设置 NSPARK_TEST_FOREGROUND=1")
	}
	h := startUIPluginHost(t)
	h.surface.Press("id:plugin-ui-add")
	h.app.WaitUntil(3*time.Second, func() bool {
		return h.surface.Find("id:plugin-ui-value").Text == "1"
	})

	// 只切换测试自建窗口，不强制激活其他应用；恢复后仍须使用同一插件会话。
	if !blurNativeLauncher(t, h.app, h.surface, h.scope) {
		t.Skip("Windows 未向测试窗口授予前台焦点，跳过真实失焦验收")
	}
	h.app.Post(h.panel.Focus)
	h.surface.WaitUntil(time.Second, func() bool {
		state := h.surface.WindowState()
		return state.Visible && state.Focused
	})
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "1" {
		t.Fatalf("真实失焦恢复后插件页面状态 = %q，期望保留 1", got)
	}
	if h.surface.Exists("id:plugin-runtime-loading") || h.surface.Exists("id:plugin-runtime-error") {
		t.Fatal("失焦隐藏或恢复重建了插件会话")
	}
}

// writeUIPluginInstallation 只在隔离测试根写入已启用记录与编译后的自制入口。
func writeUIPluginInstallation(t *testing.T, root string, record catalog.Record, entry string) {
	t.Helper()
	metadata, err := catalog.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	manifestData, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(record.Directory))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		path string
		data []byte
	}{
		{path: filepath.Join(root, record.Manifest.ID, "current.json"), data: metadata},
		{path: filepath.Join(dir, "manifest.json"), data: manifestData},
		{path: filepath.Join(dir, record.Manifest.Entry), data: []byte(entry)},
	} {
		if err := os.WriteFile(file.path, file.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
