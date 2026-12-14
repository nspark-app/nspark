package settings

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/updater"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// 关于页检查的是 NSpark 应用，不请求插件目录，也不把“没有更新源”说成最新。
func TestAboutPageShowsVersionAndCheckUpdates(t *testing.T) {
	checks, marketRefreshes := 0, 0
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout),
			About: AboutOptions{
				Version:      func() string { return "9.9.9" },
				CheckUpdates: func() { checks++; updater.Check(cx) },
			},
			Market: MarketViewOptions{State: func() MarketState { return MarketState{} },
				Refresh: func() { marketRefreshes++ }},
		}))
	}, testDesktopEnvironment(), nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterPage}))
	surface := settingsTestSurface(t, app)
	if got := surface.Find("id:app-settings-about-version").Text; got != "v9.9.9" {
		t.Fatalf("关于页版本 = %q", got)
	}
	app.Update = func(bool) core.UpdateCheck {
		return core.UpdateCheck{Managed: core.UpdaterPage, Current: "9.9.9", Shown: true}
	}
	surface.Press("id:app-settings-about-check-updates")
	if checks != 1 || len(app.UpdateChecks) != 1 || marketRefreshes != 0 {
		t.Fatalf("应用检查=%d，平台请求=%d，插件目录刷新=%d", checks, len(app.UpdateChecks), marketRefreshes)
	}
}

func TestAboutTracksLatestPluginError(t *testing.T) {
	const (
		selector = "id:app-settings-about-last-plugin-error"
		first    = "插件启动失败，请返回搜索重试。(NSP-PLUGIN-001)"
		latest   = "插件运行出错，已结束。(NSP-PLUGIN-003)"
	)
	var failure *core.Signal[string]
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		failure = core.NewSignal(cx, "")
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout), About: AboutOptions{LastPluginError: failure.Get},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	if surface.Exists(selector) {
		t.Fatal("尚无插件错误时显示了诊断行")
	}
	for _, message := range []string{first, latest} {
		app.Post(func() { failure.Set(message) })
		app.Settle()
		if got := surface.Find(selector).Text; got != "最近插件错误："+message {
			t.Fatalf("最近插件错误 = %q，期望显示 %q", got, message)
		}
	}
	app.Post(func() { failure.Set("") })
	app.Settle()
	if surface.Exists(selector) {
		t.Fatal("清空插件错误后仍显示诊断行")
	}
}

func TestAboutUpdateLabelContrast(t *testing.T) {
	harness := startDiagnosticsTest(t, Options{About: AboutOptions{CheckUpdates: func() {}}},
		nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterPage}))
	const button = "id:app-settings-about-check-updates"
	for _, appearance := range []core.Appearance{core.AppearanceLight, core.AppearanceDark} {
		harness.app.Post(func() { harness.scope.SetAppearance(appearance) })
		harness.app.Settle()
		background := harness.surface.Find(button).Style.Background
		label := harness.surface.Find(button + " >> text:检查更新").TextStyle.Color
		want := core.RGB(0xFFFFFF)
		if !background.Dark() {
			want = core.RGB(0x000000)
		}
		if label != want {
			t.Fatalf("外观 %v：按钮底色 %#x、文字 %#x，期望文字 %#x", appearance, background, label, want)
		}
	}
}

func TestAboutWithoutUpdateSourceIsHonest(t *testing.T) {
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout),
			About:   AboutOptions{CheckUpdates: func() { t.Error("无更新源不应检查") }},
		}))
	}, testDesktopEnvironment(), nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterUnavailable, NativePreferences: true}))
	surface := settingsTestSurface(t, app)
	if surface.Enabled("id:app-settings-about-check-updates") {
		t.Fatal("未配置更新源的按钮应禁用")
	}
	if text := strings.Join(surface.Texts(), "\n"); !strings.Contains(text, "未配置 NSpark 更新源") || strings.Contains(text, "都是最新") {
		t.Fatalf("关于页无更新源提示不正确：%q", text)
	}
}

// TestAboutDiagnosticsExport 验证诊断导出包含版本与插件公开元数据，
// 且不包含搜索词、插件输入或用户路径。
func TestAboutDiagnosticsExport(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("保存框 hook 仅在无头模式运行")
	}
	record := detailTestRecord(t, true)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout),
			About: AboutOptions{Version: func() string { return "9.9.9" },
				LastPluginError: func() string { return "插件运行出错，已结束。(NSP-PLUGIN-003)" }},
			Plugins: InstallViewOptions{State: func() installflow.State {
				return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}
			}},
		}))
	}, testDesktopEnvironment(), nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterUnavailable}))
	app.SaveFile = func(nsgotest.FileSave) string {
		return filepath.Join(t.TempDir(), "nspark-diagnostics.txt")
	}
	surface := settingsTestSurface(t, app)
	surface.Press("id:app-settings-about-diagnostics")
	surface.WaitFor("id:app-settings-diagnostics-dialog", time.Second)
	if len(app.Saves) != 0 {
		t.Fatal("未确认诊断预览就打开了保存框")
	}
	surface.Press("id:app-settings-diagnostics-plugins")
	surface.Press("id:app-settings-diagnostics-errors")
	preview := surface.Find("id:app-settings-diagnostics-preview").Text
	surface.Press("id:app-settings-diagnostics-confirm")
	surface.WaitFor("id:app-settings-about-diagnostics-status", time.Second)
	if got := surface.Find("id:app-settings-about-diagnostics-status").Text; got != "诊断信息已保存" {
		t.Fatalf("诊断导出状态 = %q", got)
	}
	if len(app.Saves) != 1 {
		t.Fatalf("诊断导出请求数 = %d", len(app.Saves))
	}
	save := app.Saves[0]
	if save.Name != "nspark-diagnostics.txt" || save.MIME != "text/plain" {
		t.Fatalf("诊断导出文件信息 = %+v", save)
	}
	text := string(save.Data)
	if text != preview {
		t.Fatalf("保存内容与用户确认的预览不同：%q vs %q", text, preview)
	}
	if got := surface.Find("id:app-settings-about-last-plugin-error").Text; !strings.Contains(got, "NSP-PLUGIN-003") {
		t.Fatalf("关于页最近插件错误 = %q", got)
	}
	for _, want := range []string{"v9.9.9", "NSGo: 0.5.0", record.Manifest.ID, "能力: clipboard.read", "最近插件错误: 插件运行出错", "NSP-PLUGIN-003"} {
		if !strings.Contains(text, want) {
			t.Fatalf("诊断内容缺少 %q：%q", want, text)
		}
	}
	if strings.Contains(text, "clipboard 正文") || strings.Contains(text, "/Users/") {
		t.Fatalf("诊断内容包含不应导出的信息：%q", text)
	}
}

// TestAboutDiagnosticsDefaultsToNoSave 验证用户取消保存时不显示成功状态。
func TestAboutDiagnosticsDefaultsToNoSave(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("保存框 hook 仅在无头模式运行")
	}
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout),
			About:   AboutOptions{Version: func() string { return "9.9.9" }},
		}))
	}, testDesktopEnvironment(), nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterUnavailable}))
	app.SaveFile = func(nsgotest.FileSave) string { return "" }
	surface := settingsTestSurface(t, app)
	surface.Press("id:app-settings-about-diagnostics")
	surface.WaitFor("id:app-settings-diagnostics-dialog", time.Second)
	surface.Press("id:app-settings-diagnostics-confirm")
	if surface.Exists("id:app-settings-about-diagnostics-status") {
		t.Fatal("取消保存不应显示诊断状态")
	}
	if len(app.Saves) != 1 || !surface.Enabled("id:app-settings-about-diagnostics") {
		t.Fatal("取消保存没有结束当前导出请求")
	}
}
