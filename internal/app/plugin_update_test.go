package app

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestPluginTitleBarUpdateButtonOpensPlugins 验证有更新时插件标题栏显示入口并可转到插件管理。
func TestPluginTitleBarUpdateButtonOpensPlugins(t *testing.T) {
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		state := core.NewSignal(cx, &settingsview.MarketState{
			Entries: []market.Entry{{ID: runnerTestID, Name: "时间工具", Version: "2.0.0"}},
		})
		host.settings.Market = settingsview.MarketViewOptions{
			State: func() settingsview.MarketState { return state.Get().Clone() },
		}
	})
	_, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "更新入口"})
	surface.WaitFor("id:plugin-title-update", time.Second)
	surface.Press("id:plugin-title-update")
	// 进入插件管理会结束内嵌会话，回到设置中的插件分组。
	surface.WaitFor("id:app-settings", 3*time.Second)
}
