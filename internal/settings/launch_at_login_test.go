package settings

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestLaunchAtLoginSetting 验证开关只显示宿主确认的系统状态，忙碌期间禁用且不乐观翻转。
func TestLaunchAtLoginSetting(t *testing.T) {
	var value, known, busy *core.Signal[bool]
	var problem *core.Signal[string]
	var refreshes, changes int
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		value = core.NewSignal(cx, false)
		known = core.NewSignal(cx, false)
		busy = core.NewSignal(cx, false)
		problem = core.NewSignal(cx, "")
		return generalSettingsPage(cx, Options{LaunchAtLogin: LaunchAtLoginOptions{
			Value: value.Get, Known: known.Get, Busy: busy.Get, Problem: problem.Get,
			Refresh: func() { refreshes++ },
			Change: func(bool) {
				changes++
				busy.Set(true)
			},
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if refreshes != 1 {
		t.Fatalf("进入通用页的刷新次数 = %d，期望 1", refreshes)
	}
	if got := app.Find("id:app-settings-launch-at-login-status").Text; got != "正在读取开机启动状态…" {
		t.Fatalf("未知状态说明 = %q", got)
	}
	if node := app.Find("id:app-settings-launch-at-login"); node.Props.Checked || node.Props.Disabled {
		t.Fatalf("未知状态开关属性 = %+v", node.Props)
	}
	offThumb := app.Find("id:app-settings-launch-at-login").Children[0].Children[0].Bounds()

	// 宿主确认开启后，开关与说明才反映系统状态。
	app.Post(func() {
		known.Set(true)
		value.Set(true)
	})
	app.Settle()
	if got := app.Find("id:app-settings-launch-at-login-status").Text; got != "登录系统后将自动启动 NSpark" {
		t.Fatalf("启用状态说明 = %q", got)
	}
	if !app.Find("id:app-settings-launch-at-login").Props.Checked {
		t.Fatal("系统开启后开关未选中")
	}
	onThumb := app.Find("id:app-settings-launch-at-login").Children[0].Children[0].Bounds()
	if onThumb.Origin.X <= offThumb.Origin.X {
		t.Fatalf("开关开启后 thumb 未向右移动：off=%v on=%v", offThumb, onThumb)
	}

	// 切换后等待系统查询，不能按请求值提前翻转。
	app.Press("id:app-settings-launch-at-login")
	if changes != 1 {
		t.Fatalf("切换请求次数 = %d，期望 1", changes)
	}
	if got := app.Find("id:app-settings-launch-at-login-status").Text; got != "正在更新开机启动…" {
		t.Fatalf("更新状态说明 = %q", got)
	}
	if node := app.Find("id:app-settings-launch-at-login"); !node.Props.Checked || !node.Props.Disabled {
		t.Fatalf("等待确认期间开关属性 = %+v", node.Props)
	}

	app.Post(func() {
		busy.Set(false)
		value.Set(false)
	})
	app.Settle()
	if got := app.Find("id:app-settings-launch-at-login-status").Text; got != "登录系统时不会自动启动 NSpark" {
		t.Fatalf("关闭状态说明 = %q", got)
	}
	if app.Find("id:app-settings-launch-at-login").Props.Checked {
		t.Fatal("系统关闭后开关仍选中")
	}

	// 系统拒绝时页面显示宿主给出的固定原因。
	app.Post(func() { problem.Set("系统未启用开机启动，请检查“启动应用”或系统策略") })
	app.Settle()
	if got := app.Find("id:app-settings-launch-at-login-error").Text; got != "系统未启用开机启动，请检查“启动应用”或系统策略" {
		t.Fatalf("系统拒绝说明 = %q", got)
	}
}

// TestLaunchAtLoginSettingUnavailable 未注入宿主动作时保留入口并明确不可用。
func TestLaunchAtLoginSettingUnavailable(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return generalSettingsPage(cx, Options{}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if got := app.Find("id:app-settings-launch-at-login-status").Text; got != "开机启动设置不可用" {
		t.Fatalf("未注入宿主动作时的说明 = %q", got)
	}
	if node := app.Find("id:app-settings-launch-at-login"); !node.Props.Disabled || node.Props.Checked {
		t.Fatalf("未注入宿主动作时的开关属性 = %+v", node.Props)
	}
}
