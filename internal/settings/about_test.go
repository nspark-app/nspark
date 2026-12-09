package settings

import (
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/updater"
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
