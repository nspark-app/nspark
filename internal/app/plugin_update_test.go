package app

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestPluginTitleBarUpdateButtonOpensMarket 只展开按钮组不结束会话，明确查看市场
// 打开独立设置；当前插件原生正文、运行状态与用户输入均保留。
func TestPluginTitleBarUpdateButtonOpensMarket(t *testing.T) {
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		state := core.NewSignal(cx, &settingsview.MarketState{
			Entries: []market.Entry{{ID: runnerTestID, Name: "时间工具", Version: "2.0.0"}},
		})
		host.settings.Section = core.NewSignal(cx, settingsview.SectionAppearance)
		host.settings.Market.State = func() settingsview.MarketState { return state.Get().Clone() }
	})
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", Label: "插件独立输入"})
	surface.Type("id:fake-plugin", "保留正文")
	id := surface.Find("id:fake-plugin").ID
	surface.WaitFor("id:plugin-title-update", time.Second)
	surface.Press("id:plugin-title-update")
	surface.WaitFor("id:plugin-title-update-market", time.Second)
	if nsgotest.Target() != "" {
		surface.Screenshot("title-search/update-actions")
	}
	requireNotClosed(t, session)
	surface.Press("id:plugin-title-update-market")
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitFor("id:plugin-market", time.Second)
	if !window.Exists("id:app-settings-nav-market") || window.Exists("id:plugin-list") {
		t.Fatal("标题栏更新入口没有定位独立市场菜单")
	}
	requireNotClosed(t, session)
	if input := surface.Find("id:fake-plugin"); input.ID != id || input.Text != "保留正文" {
		t.Fatal("打开市场重建或清空了运行中的插件正文")
	}
	if !window.Close() {
		t.Fatal("更新入口的独立设置无法关闭")
	}
	requireNotClosed(t, session)
}

// TestPluginTitleBarUpdateInstallPreviews 点击立即升级只投递当前目录版本，
// 展开、等待下载和取消设置均不能静默提交或丢弃运行中的旧版本。
func TestPluginTitleBarUpdateInstallPreviews(t *testing.T) {
	incoming := market.Entry{ID: runnerTestID, Name: "时间工具", Version: "2.0.0"}
	var installing *core.Signal[bool]
	requested := []market.Entry{}
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		installing = core.NewSignal(cx, false)
		host.settings.Section = core.NewSignal(cx, settingsview.SectionAppearance)
		host.settings.Plugins.State = func() installflow.State { return installflow.State{Phase: installflow.Idle} }
		host.settings.Market.State = func() settingsview.MarketState {
			id := ""
			if installing.Get() {
				id = incoming.ID
			}
			return settingsview.MarketState{Entries: []market.Entry{incoming}, Installing: id}
		}
		host.settings.Market.Install = func(entry market.Entry) {
			requested = append(requested, entry)
			installing.Set(true)
		}
	})
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "升级前正文"})
	surface.Hover("id:plugin-title-update")
	surface.WaitFor("id:plugin-title-update-install", time.Second)
	if !surface.Enabled("id:plugin-title-update-install") {
		t.Fatal("空闲时立即升级应可进入下载预览")
	}
	surface.Press("id:plugin-title-update-install")
	if len(requested) != 1 || requested[0].ID != incoming.ID || requested[0].Version != incoming.Version {
		t.Fatalf("更新动作没有投递所选目录身份：%+v", requested)
	}
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitFor("id:plugin-list", time.Second)
	requireNotClosed(t, session)
	surface.Hover("id:plugin-title-update")
	if surface.Enabled("id:plugin-title-update-install") {
		t.Fatal("下载中仍允许重复投递立即升级")
	}
	if !window.Close() || len(requested) != 1 || h.app.Quits != 0 {
		t.Fatal("取消更新设置触发重复下载或退出宿主")
	}
	requireNotClosed(t, session)
}

func TestPluginTitleBarUpdateRetainedSettingsMarket(t *testing.T) {
	assertTitleUpdateKeepsRetainedSettings(t, false)
}

func TestPluginTitleBarUpdateRetainedSettingsInstall(t *testing.T) {
	assertTitleUpdateKeepsRetainedSettings(t, true)
}

// 先保留内嵌设置再运行插件，更新动作只能转移设置，不能切走插件正文槽。
func assertTitleUpdateKeepsRetainedSettings(t *testing.T, installUpdate bool) {
	t.Helper()
	incoming := market.Entry{ID: runnerTestID, Name: "时间工具", Version: "2.0.0", Platforms: []string{"windows"}}
	requested := []market.Entry{}
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		host.settings.Section = core.NewSignal(cx, settingsview.SectionAppearance)
		host.settings.Plugins.State = func() installflow.State { return installflow.State{Phase: installflow.Idle} }
		host.settings.Market.State = func() settingsview.MarketState {
			return settingsview.MarketState{Entries: []market.Entry{incoming}}
		}
		host.settings.Market.Install = func(entry market.Entry) { requested = append(requested, entry) }
	})
	panel := windowSurfaces(h.app)[0]
	panel.Press("id:launcher-brand")
	panel.WaitFor("id:app-settings", time.Second)
	var retained *settingsSession
	h.app.Post(func() { retained = h.host.settingsSession })
	h.app.Settle()
	panel.Press("id:panel-content-back")
	panel.WaitFor("id:launcher-query", time.Second)

	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", Label: "保留设置后的插件输入"})
	surface.Type("id:fake-plugin", "保留正文")
	inputID := surface.Find("id:fake-plugin").ID
	surface.Press("id:plugin-title-update")
	action, target := "plugin-title-update-market", "plugin-market"
	if installUpdate {
		action, target = "plugin-title-update-install", "plugin-list"
	}
	surface.Press("id:" + action)
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitFor("id:"+target, time.Second)
	var mode string
	var sameSettings bool
	h.app.Post(func() {
		mode = h.host.current.mode.GetUntracked()
		sameSettings = h.host.settingsSession == retained
	})
	h.app.Settle()
	if mode != panelModePlugin || !sameSettings {
		t.Fatalf("更新转移设置切走了当前插件或创建了另一设置实例：mode=%q，sameSettings=%v", mode, sameSettings)
	}
	requireNotClosed(t, session)
	if input := surface.Find("id:fake-plugin"); input.ID != inputID || input.Text != "保留正文" {
		t.Fatal("转移保留的设置丢失插件原生输入")
	}
	if installUpdate && (len(requested) != 1 || requested[0].Version != incoming.Version) {
		t.Fatal("立即升级未投递所选版本")
	}
	if !installUpdate && len(requested) != 0 {
		t.Fatal("查看市场不应下载插件")
	}
	if !window.Close() {
		t.Fatal("更新设置窗口不能关闭")
	}
	h.app.Post(h.host.focus)
	h.app.Settle()
	surface.WaitFor("id:fake-plugin", time.Second)
	requireNotClosed(t, session)
}

// 平台不支持时，按钮与宿主投递边界均拒绝；不能只依赖市场页的禁用样式。
func TestPluginTitleBarUpdatePlatformGate(t *testing.T) {
	incoming := market.Entry{ID: runnerTestID, Name: "时间工具", Version: "2.0.0", Platforms: []string{"macos"}}
	var platform *core.Signal[string]
	requested := []market.Entry{}
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		platform = core.NewSignal(cx, "macos")
		host.settings.Section = core.NewSignal(cx, settingsview.SectionAppearance)
		host.settings.Plugins.State = func() installflow.State { return installflow.State{Phase: installflow.Idle} }
		host.settings.Market.State = func() settingsview.MarketState {
			entry := incoming.Clone()
			entry.Platforms = []string{platform.Get()}
			return settingsview.MarketState{Entries: []market.Entry{entry}}
		}
		host.settings.Market.Install = func(entry market.Entry) { requested = append(requested, entry) }
	})
	session, surface := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "平台限制正文"})
	surface.Hover("id:plugin-title-update")
	surface.WaitFor("id:plugin-title-update-install", time.Second)
	if surface.Enabled("id:plugin-title-update-install") {
		t.Error("Windows 标题栏不应启用仅支持 macOS 的升级")
	}
	h.app.Post(func() { h.host.installPluginUpdate(incoming) })
	h.app.Settle()
	if len(requested) != 0 || len(windowSurfaces(h.app)) != 1 {
		t.Fatal("宿主接受了平台不兼容的更新投递")
	}
	h.app.Post(func() { platform.Set("windows") })
	h.app.Settle()
	if !surface.Enabled("id:plugin-title-update-install") {
		t.Fatal("兼容 Windows 的更新没有恢复可用")
	}
	surface.Press("id:plugin-title-update-install")
	if len(requested) != 1 || len(requested[0].Platforms) != 1 || requested[0].Platforms[0] != "windows" {
		t.Fatal("兼容更新没有按当前目录条目投递")
	}
	requireNotClosed(t, session)
}
