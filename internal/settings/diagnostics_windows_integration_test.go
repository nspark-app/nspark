//go:build windows && integration

package settings

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// TestNativeDiagnosticsFileDialog 核对真实磁盘导出与完整预览逐字相同，取消不报告成功。
func TestNativeDiagnosticsFileDialog(test *testing.T) {
	harness := startNativeSettingsFiles(test, Options{About: AboutOptions{
		Version:         func() string { return "9.9.9" },
		LastPluginError: func() string { return "插件运行出错。(NSP-PLUGIN-003)" },
	}}, SectionAbout, nil)
	open := func() {
		harness.surface.Press("id:app-settings-about-diagnostics")
		harness.surface.WaitFor("id:app-settings-diagnostics-dialog", time.Second)
	}
	confirm := func() { harness.surface.Press("id:app-settings-diagnostics-confirm") }
	open()
	harness.fileDialog(test, "", confirm)
	if harness.surface.Exists("id:app-settings-about-diagnostics-status") {
		test.Fatal("取消系统保存框仍显示成功或失败提示")
	}
	if entries, err := os.ReadDir(harness.root); err != nil || len(entries) != 0 {
		test.Fatal("取消系统保存框创建了文件或无法核对临时目录")
	}
	for _, selection := range []struct {
		name    string
		include bool
	}{{name: "默认 诊断.txt"}, {name: "包含错误 诊断.txt", include: true}} {
		open()
		if selection.include {
			harness.surface.Press("id:app-settings-diagnostics-errors")
		}
		preview := harness.surface.Find("id:app-settings-diagnostics-preview").Text
		if strings.Contains(preview, "NSP-PLUGIN-003") != selection.include {
			test.Fatal("预览未遵循错误字段选择")
		}
		path := harness.fileDialog(test, selection.name, confirm)
		harness.surface.WaitFor("id:app-settings-about-diagnostics-status", 5*time.Second)
		if harness.surface.Find("id:app-settings-about-diagnostics-status").Text != "诊断信息已保存" {
			test.Fatal("系统保存后未提示成功")
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != preview {
			test.Fatalf("真实保存内容与预览不一致：%v", err)
		}
	}
}

// TestNativeDiagnosticsPreviewInteraction 只操作测试 panel 与合成插件记录，不打开系统保存框。
// 单个宿主顺序覆盖原生焦点、字段选择、主题重绘和取消，并保存测试窗口截图供视觉复核。
func TestNativeDiagnosticsPreviewInteraction(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需通过 nsgo test -target windows 运行原生交互")
	}
	record := detailTestRecord(test, true)
	version := "9.9.9"
	harness := startDiagnosticsTest(test, Options{
		About: AboutOptions{Version: func() string { return version },
			LastPluginError: func() string { return "插件运行出错。(NSP-PLUGIN-003)" }},
		Plugins: InstallViewOptions{State: func() installflow.State {
			return installflow.State{Records: []catalog.Record{record}}
		}},
	})
	harness.app.Post(func() { harness.scope.SetAppearance(core.AppearanceLight) })
	harness.app.Settle()
	harness.open()
	if !harness.surface.Find("id:app-settings-diagnostics-cancel").Focused {
		test.Fatal("原生预览未默认聚焦取消按钮")
	}
	minimal := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	if !strings.Contains(minimal, "v9.9.9") || strings.Contains(minimal, record.Manifest.ID) || strings.Contains(minimal, "NSP-PLUGIN-003") {
		test.Fatal("默认预览缺少版本或提前包含可选字段")
	}
	for _, field := range []string{"plugins", "errors"} {
		if harness.surface.Exists("id:app-settings-diagnostics-" + field + "-mark") {
			test.Fatal("未选中的字段错误地显示勾选标记")
		}
	}
	harness.surface.Screenshot("diagnostics-preview-light")
	harness.surface.Focus("id:app-settings-diagnostics-plugins")
	harness.surface.Key("Space")
	harness.surface.Press("id:app-settings-diagnostics-errors")
	selected := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	if !strings.Contains(selected, record.Manifest.ID) || !strings.Contains(selected, "NSP-PLUGIN-003") {
		test.Fatal("原生键盘或指针未切换可选字段")
	}
	for _, field := range []string{"plugins", "errors"} {
		if harness.surface.Find("id:app-settings-diagnostics-"+field+"-mark").Text != "✓" {
			test.Fatal("已选择的字段缺少勾选标记")
		}
	}
	harness.app.Post(func() {
		version = "10.0.0"
		harness.scope.SetAppearance(core.AppearanceDark)
	})
	harness.app.Settle()
	if current := harness.surface.Find("id:app-settings-diagnostics-preview").Text; current != selected {
		test.Fatal("主题或后台版本变化替换了正在预览的快照")
	}
	harness.surface.Screenshot("diagnostics-preview-dark-selected")
	harness.surface.Scroll("id:app-settings-diagnostics-scroll", 240)
	harness.surface.Screenshot("diagnostics-preview-dark-scrolled")
	harness.surface.Focus("id:app-settings-diagnostics-cancel")
	harness.surface.Key("Tab")
	if !harness.surface.Find("id:app-settings-diagnostics-confirm").Focused {
		test.Fatal("Tab 未从取消移动到保存按钮")
	}
	harness.surface.Key("Escape")
	harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
	harness.open()
	if !harness.surface.Find("id:app-settings-diagnostics-cancel").Focused ||
		harness.surface.Find("id:app-settings-diagnostics-plugins").Props.Checked ||
		harness.surface.Find("id:app-settings-diagnostics-errors").Props.Checked {
		test.Fatal("重新打开未恢复安全的焦点与字段默认值")
	}
	if latest := harness.surface.Find("id:app-settings-diagnostics-preview").Text; !strings.Contains(latest, "v10.0.0") {
		test.Fatal("重新预览未捕获新版本")
	}
	harness.surface.Key("Enter")
	harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
	harness.open()
	harness.surface.PressAt("id:app-settings-diagnostics-backdrop", core.Point{X: 10, Y: 10})
	harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-cancel")
	harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
	if len(harness.app.Saves) != 0 || harness.surface.Exists("id:app-settings-about-diagnostics-status") {
		test.Fatal("取消预览触发了保存或成功提示")
	}
}
