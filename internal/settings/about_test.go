package settings

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// TestAboutPageShowsVersionAndCheckUpdates 验证关于页版本、可更新状态与检查动作。
func TestAboutPageShowsVersionAndCheckUpdates(t *testing.T) {
	checked := make(chan struct{}, 1)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		pluginState := core.NewSignal(cx, &installflow.State{
			Phase: installflow.Idle,
			Records: []catalog.Record{{
				Manifest: manifest.Manifest{ID: "dev.example.plugin", Version: "1.0.0"},
			}},
		})
		marketState := core.NewSignal(cx, &MarketState{
			Entries:   []market.Entry{{ID: "dev.example.plugin", Version: "1.1.0"}},
			FetchedAt: "2026-12-09T12:00:00Z",
		})
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionAbout),
			About:   AboutOptions{Version: func() string { return "9.9.9" }},
			Plugins: InstallViewOptions{
				State: func() installflow.State { return pluginState.Get().Clone() },
			},
			Market: MarketViewOptions{
				State:   func() MarketState { return marketState.Get().Clone() },
				Refresh: func() { checked <- struct{}{} },
			},
			PluginUpdates: PluginUpdateOptions{
				Value:  func() bool { return true },
				Change: func(bool) {},
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	surface.Find("id:app-settings-about")
	if got := surface.Find("id:app-settings-about-version").Text; got != "v9.9.9" {
		t.Fatalf("关于页版本 = %q，期望 v9.9.9", got)
	}
	if visible := strings.Join(surface.Texts(), "\n"); !strings.Contains(visible, "发现 1 个插件可更新") {
		t.Fatalf("关于页更新状态 = %q", visible)
	}
	surface.Press("id:app-settings-about-check-updates")
	select {
	case <-checked:
	case <-time.After(time.Second):
		t.Fatal("检查更新按钮未请求刷新目录")
	}
}
