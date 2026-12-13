package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

type diagnosticsHarness struct {
	app     *nsgotest.App
	surface *nsgotest.Surface
	scope   *core.Scope
	section *core.Signal[string]
}

func startDiagnosticsTest(test *testing.T, options Options, fixtures ...nsgotest.Option) *diagnosticsHarness {
	test.Helper()
	harness := &diagnosticsHarness{}
	defaults := []nsgotest.Option{testDesktopEnvironment(), nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterUnavailable})}
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		harness.scope = scope
		harness.section = core.NewSignal(scope, SectionAbout)
		options.Section = harness.section
		openSettingsTestContent(test, scope, Content(scope, options))
	}, append(defaults, fixtures...)...)
	harness.surface = settingsTestSurface(test, harness.app)
	return harness
}

func (harness *diagnosticsHarness) open() {
	harness.surface.Press("id:app-settings-about-diagnostics")
	harness.surface.WaitFor("id:app-settings-diagnostics-dialog", time.Second)
}

func TestDiagnosticsPreviewDefaultsToMinimalFields(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("保存框 hook 仅在无头模式运行")
	}
	record := detailTestRecord(test, true)
	harness := startDiagnosticsTest(test, Options{
		About: AboutOptions{Version: func() string { return "9.9.9" },
			LastPluginError: func() string { return "插件运行出错。(NSP-PLUGIN-003)" }},
		Plugins: InstallViewOptions{State: func() installflow.State { return installflow.State{Records: []catalog.Record{record}} }},
	})
	harness.open()
	preview := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	if !strings.Contains(preview, "应用版本: v9.9.9") || !strings.Contains(preview, "NSGo: 0.5.0") {
		test.Fatalf("缺少基本诊断字段：%q", preview)
	}
	for _, excluded := range []string{record.Manifest.ID, "已安装插件:", "最近插件错误:", "NSP-PLUGIN-003", "本次启动", "最近崩溃报告"} {
		if strings.Contains(preview, excluded) {
			test.Fatalf("默认预览包含可选字段 %q", excluded)
		}
	}
	if harness.surface.Find("id:app-settings-diagnostics-plugins").Props.Checked ||
		harness.surface.Find("id:app-settings-diagnostics-errors").Props.Checked || len(harness.app.Saves) != 0 {
		test.Fatal("可选字段默认选中或预览触发了保存")
	}
	harness.surface.Press("id:app-settings-diagnostics-confirm")
	if len(harness.app.Saves) != 1 || string(harness.app.Saves[0].Data) != preview {
		test.Fatal("最小导出与预览不一致")
	}
}

func TestDiagnosticsStartupAndCrashMetadata(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("使用隔离的无头日志目录和登录启动标记")
	}
	started := time.Date(2026, time.March, 4, 12, 30, 0, 0, time.Local)
	harness := startDiagnosticsTest(test, Options{About: AboutOptions{StartedAt: started}},
		nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, LaunchedAtLogin: true}))
	harness.surface.WaitFor("text:/暂无报告/", time.Second)
	harness.app.Post(func() { harness.section.Set(SectionAppearance) })
	harness.app.Settle()
	dir := filepath.Join(harness.scope.LogsDir(), "crashes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		test.Fatal(err)
	}
	path := filepath.Join(dir, "report-test.log")
	fixture := `{"platform":"windows","version":"private-version","kind":"seh"}` + "\nprivate-stack\n"
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		test.Fatal(err)
	}
	harness.app.Post(func() { harness.section.Set(SectionAbout) })
	harness.surface.WaitFor("text:/Windows 结构化异常/", time.Second)
	label := harness.surface.Find("id:app-settings-about-startup").Text
	if !strings.Contains(label, "2026-03-04 12:30:00 · 登录时自动启动") || strings.Contains(label, "private-") {
		test.Fatalf("启动与崩溃摘要不正确：%q", label)
	}
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-startup")
	preview := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	if !strings.Contains(preview, label) || strings.Contains(preview, "private-") || strings.Contains(preview, path) {
		test.Fatalf("诊断预览包含非白名单信息或未包含摘要：%q", preview)
	}
	harness.surface.Press("id:app-settings-diagnostics-cancel")
	harness.open()
	if harness.surface.Find("id:app-settings-diagnostics-startup").Props.Checked {
		test.Fatal("再次打开预览时仍选中了启动信息")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != fixture {
		test.Fatal("预览修改了原始崩溃报告")
	}
}

func TestCrashReportLabelUsesKnownCategories(test *testing.T) {
	if got := crashReportLabel(core.CrashReport{Kind: "go"}); got != "Go 运行时异常" {
		test.Fatalf("Go 异常类别 = %q", got)
	}
	if got := crashReportLabel(core.CrashReport{Kind: "private-kind"}); got != "未知异常" {
		test.Fatalf("未知异常类别 = %q", got)
	}
}

func TestDiagnosticsPreviewCancellationNeverSaves(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("多实例夹具仅在无头模式运行；原生取消路径由 TestNativeDiagnosticsPreviewInteraction 覆盖")
	}
	for _, action := range []string{"button", "escape", "backdrop", "default enter"} {
		test.Run(action, func(test *testing.T) {
			harness := startDiagnosticsTest(test, Options{})
			harness.open()
			harness.surface.Press("id:app-settings-diagnostics-plugins")
			harness.surface.Press("id:app-settings-diagnostics-errors")
			switch action {
			case "button":
				harness.surface.Press("id:app-settings-diagnostics-cancel")
			case "escape":
				harness.surface.Key("Escape")
			case "backdrop":
				harness.surface.Press("id:app-settings-diagnostics-backdrop")
			case "default enter":
				harness.surface.Focus("id:app-settings-diagnostics-cancel")
				harness.surface.Key("Enter")
			}
			harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
			if len(harness.app.Saves) != 0 || harness.surface.Exists("id:app-settings-about-diagnostics-status") {
				test.Fatal("取消预览触发保存或成功提示")
			}
			harness.open()
			if harness.surface.Find("id:app-settings-diagnostics-plugins").Props.Checked ||
				harness.surface.Find("id:app-settings-diagnostics-errors").Props.Checked {
				test.Fatal("重新预览继承了上一次可选字段")
			}
		})
	}
}

func TestDiagnosticsSnapshotSurvivesStateAndThemeChanges(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("保存框 hook 仅在无头模式运行")
	}
	record := detailTestRecord(test, true)
	version, failure := "9.9.9", "首次失败。(NSP-PLUGIN-001)"
	harness := startDiagnosticsTest(test, Options{
		About:   AboutOptions{Version: func() string { return version }, LastPluginError: func() string { return failure }},
		Plugins: InstallViewOptions{State: func() installflow.State { return installflow.State{Records: []catalog.Record{record}} }},
	})
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-plugins")
	harness.surface.Press("id:app-settings-diagnostics-errors")
	preview := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	harness.app.Post(func() {
		version, failure = "10.0.0", "后续失败。(NSP-PLUGIN-003)"
		record.Manifest.Version = "8.0.0"
		harness.scope.SetAppearance(core.AppearanceDark)
	})
	harness.app.Settle()
	harness.surface.WaitFor("id:app-settings-diagnostics-dialog", time.Second)
	if current := harness.surface.Find("id:app-settings-diagnostics-preview").Text; current != preview {
		test.Fatalf("后台状态或主题变化替换了预览：%q", current)
	}
	if !harness.surface.Find("id:app-settings-diagnostics-plugins").Props.Checked ||
		!harness.surface.Find("id:app-settings-diagnostics-errors").Props.Checked {
		test.Fatal("主题切换丢失字段选择")
	}
	savePath := filepath.Join(test.TempDir(), "diagnostics.txt")
	harness.app.SaveFile = func(nsgotest.FileSave) string { return savePath }
	harness.surface.Press("id:app-settings-diagnostics-confirm")
	harness.surface.WaitFor("id:app-settings-about-diagnostics-status", time.Second)
	saved, err := os.ReadFile(savePath)
	if err != nil || string(saved) != preview {
		test.Fatalf("文件不是确认时的完整预览：%q, %v", saved, err)
	}
	harness.open()
	if latest := harness.surface.Find("id:app-settings-diagnostics-preview").Text; !strings.Contains(latest, "v10.0.0") {
		test.Fatalf("重新打开没有读取新状态：%q", latest)
	}
}

func TestDiagnosticsLeavingAboutClearsPreview(test *testing.T) {
	harness := startDiagnosticsTest(test, Options{})
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-plugins")
	harness.app.Post(func() { harness.section.Set(SectionAppearance) })
	harness.app.Settle()
	harness.surface.WaitForGone("id:app-settings-diagnostics-dialog", time.Second)
	harness.app.Post(func() { harness.section.Set(SectionAbout) })
	harness.app.Settle()
	if harness.surface.Exists("id:app-settings-diagnostics-dialog") || len(harness.app.Saves) != 0 {
		test.Fatal("离页后仍然保留或提交了诊断预览")
	}
	harness.open()
	if harness.surface.Find("id:app-settings-diagnostics-plugins").Props.Checked {
		test.Fatal("离页后再次预览未重置选择")
	}
}

func TestDiagnosticsFieldIndicatorsMatchSelection(test *testing.T) {
	harness := startDiagnosticsTest(test, Options{})
	harness.open()
	for _, field := range []string{"plugins", "errors", "startup"} {
		selector := "id:app-settings-diagnostics-" + field
		if harness.surface.Exists(selector + "-mark") {
			test.Fatalf("未勾选的 %s 显示标记", field)
		}
		harness.surface.Press(selector)
		if mark := harness.surface.Find(selector + "-mark").Text; mark != "✓" {
			test.Fatalf("勾选的 %s 没有显示标记", field)
		}
		harness.surface.Press(selector)
		if harness.surface.Exists(selector + "-mark") {
			test.Fatalf("取消勾选后 %s 仍显示标记", field)
		}
	}
	harness.surface.Press("id:app-settings-diagnostics-cancel")
}

func TestDiagnosticsExportExcludesPrivateFields(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("保存框 hook 仅在无头模式运行")
	}
	record := detailTestRecord(test, true)
	record.Directory = "private-install-directory"
	record.Source.Name = `C:\private-user\plugin.nspp`
	record.Manifest.Description = "private-plugin-input"
	harness := startDiagnosticsTest(test, Options{
		Plugins: InstallViewOptions{State: func() installflow.State { return installflow.State{Records: []catalog.Record{record}} }},
	}, nsgotest.Storage(map[string]string{"secret-token": "private-credential", "query": "private-search"}))
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-plugins")
	harness.surface.Press("id:app-settings-diagnostics-errors")
	preview := harness.surface.Find("id:app-settings-diagnostics-preview").Text
	if !strings.Contains(preview, record.Manifest.ID) || !strings.Contains(preview, "最近插件错误: 无记录") {
		test.Fatal("明确选择的公开字段没有出现在预览")
	}
	harness.surface.Press("id:app-settings-diagnostics-confirm")
	if len(harness.app.Saves) != 1 {
		test.Fatal("没有交付一次保存请求")
	}
	exported := string(harness.app.Saves[0].Data)
	if preview != exported || strings.Contains(exported, "private-") {
		test.Fatalf("预览与导出不一致或包含非白名单字段：%q", exported)
	}
}

func TestDiagnosticsSaveFailureCanRetryWithoutExposingPath(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("保存框 hook 仅在无头模式运行")
	}
	harness := startDiagnosticsTest(test, Options{})
	directory := test.TempDir()
	harness.app.SaveFile = func(nsgotest.FileSave) string {
		return filepath.Join(directory, "absent-private-folder", "diagnostics.txt")
	}
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-confirm")
	harness.surface.WaitFor("id:app-settings-about-diagnostics-status", time.Second)
	if actual := harness.surface.Find("id:app-settings-about-diagnostics-status").Text; actual != "诊断信息保存失败" {
		test.Fatalf("保存失败文案泄露底层信息或错误地报成功：%q", actual)
	}
	harness.app.SaveFile = func(nsgotest.FileSave) string { return filepath.Join(directory, "diagnostics.txt") }
	harness.open()
	harness.surface.Press("id:app-settings-diagnostics-confirm")
	harness.surface.WaitUntil(time.Second, func() bool {
		return harness.surface.Find("id:app-settings-about-diagnostics-status").Text == "诊断信息已保存"
	})
	if len(harness.app.Saves) != 2 {
		test.Fatalf("保存请求数 = %d, want 2", len(harness.app.Saves))
	}
}
