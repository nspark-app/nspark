package settings

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestTelemetryPersistence 验证默认值、固定持久化值、默认键删除和损坏值回退。
func TestTelemetryPersistence(t *testing.T) {
	var (
		initial, enabled, disabled, corrupt bool
		defaultErr, disabledErr             error
		stored                              string
		storedOK                            bool
	)
	nsgotest.StartApp(t, func(scope *core.Scope) {
		initial = ReadSavedTelemetry(scope)
		defaultErr = SaveTelemetry(scope, false)
		disabled = ReadSavedTelemetry(scope)
		disabledErr = SaveTelemetry(scope, true)
		enabled = ReadSavedTelemetry(scope)
		stored, storedOK = scope.Storage().GetItem(telemetryStorageKey)
		_ = scope.Storage().SetItem(telemetryStorageKey, "broken")
		corrupt = ReadSavedTelemetry(scope)
	}, nsgotest.Storage(map[string]string{telemetryStorageKey: "1"}))

	if !initial || defaultErr != nil || disabled || disabledErr != nil || !enabled || storedOK || stored != "" || !corrupt {
		t.Fatalf("统计持久化 = initial:%v defaultErr:%v disabled:%v disabledErr:%v enabled:%v stored:%q/%v corrupt:%v",
			initial, defaultErr, disabled, disabledErr, enabled, stored, storedOK, corrupt)
	}
}

// TestTelemetrySetting 验证保存成功后才通知宿主，且页面显示和开关状态同步。
func TestTelemetrySetting(t *testing.T) {
	var (
		value   *core.Signal[bool]
		changes []bool
	)
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		value = core.NewSignal(scope, ReadSavedTelemetry(scope))
		return generalSettingsPage(scope, Options{Telemetry: TelemetryOptions{
			Value: value.Get,
			Change: func(next bool) {
				changes = append(changes, next)
				value.Set(next)
			},
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if got := app.Find("id:app-settings-telemetry"); !got.Props.Checked {
		t.Fatal("匿名统计默认未启用")
	}
	app.Press("id:app-settings-telemetry")
	if value.Get() || len(changes) != 1 || changes[0] {
		t.Fatalf("关闭匿名统计后 value=%v changes=%v", value.Get(), changes)
	}
	if stored, ok := app.Storage().GetItem(telemetryStorageKey); !ok || stored != "0" {
		t.Fatalf("关闭匿名统计保存为 %q（存在 %v），期望 0", stored, ok)
	}
	if got := app.Find("id:app-settings-telemetry"); got.Props.Checked {
		t.Fatal("匿名统计关闭后开关仍显示启用")
	}
	app.Press("id:app-settings-telemetry")
	if !value.Get() || len(changes) != 2 || !changes[1] {
		t.Fatalf("重新启用匿名统计后 value=%v changes=%v", value.Get(), changes)
	}
	if _, ok := app.Storage().GetItem(telemetryStorageKey); ok {
		t.Fatal("恢复默认开启后仍保存匿名统计键")
	}
}

func TestTelemetryPrivacyOffline(test *testing.T) {
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		return telemetryRow(scope, TelemetryOptions{}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(600, 556))
	const trigger = "id:app-settings-telemetry-privacy"
	if app.Exists("id:app-settings-telemetry-policy") {
		test.Fatal("说明应默认收起")
	}
	app.Focus(trigger)
	app.Key("Enter")
	policy := app.Find("id:app-settings-telemetry-policy").Text
	for _, want := range []string{"未配置统计服务", "安装、更新和使用", "事件类型", "匿名安装 ID", "操作系统", "系统大版本",
		"处理器架构", "插件 ID", "插件版本", "搜索词", "剪贴板正文", "UTC", "90 天", "停止后续上报", "重置匿名标识"} {
		if !strings.Contains(policy, want) {
			test.Errorf("隐私说明缺少 %q", want)
		}
	}
	app.Press(trigger)
	if !app.Exists("text:查看统计隐私说明") {
		test.Fatal("说明未收起")
	}
}

// TestTelemetrySettingUnavailable 未注入宿主动作时明确显示不可用，不伪造开关状态。
func TestTelemetrySettingUnavailable(t *testing.T) {
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		return generalSettingsPage(scope, Options{}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if got := app.Find("id:app-settings-telemetry-status").Text; got != "匿名统计设置不可用" {
		t.Fatalf("不可用说明 = %q", got)
	}
	if !app.Find("id:app-settings-telemetry").Props.Disabled {
		t.Fatal("未接线的匿名统计开关未禁用")
	}
	if !app.Find("id:app-settings-telemetry-reset").Props.Disabled {
		t.Fatal("未接线的匿名标识重置入口未禁用")
	}
}

// TestTelemetryResetID 验证关闭统计时仍可重置；失败可重试且不回显宿主底层错误。
func TestTelemetryResetID(test *testing.T) {
	nextErr := errors.New("private store path and test credential")
	resets := 0
	changes := 0
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		return telemetryRow(scope, TelemetryOptions{
			Value: func() bool { return false }, Change: func(bool) { changes++ },
			ResetID: func() error {
				resets++
				return nextErr
			},
		}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556),
		nsgotest.Storage(map[string]string{telemetryStorageKey: "0"}))
	app.Press("id:app-settings-telemetry-reset")
	if message := app.Find("id:app-settings-telemetry-reset-status").Text; message != "匿名标识重置失败，请稍后重试" {
		test.Fatalf("失败提示 = %q", message)
	}
	if resets != 1 || changes != 0 || app.Find("id:app-settings-telemetry").Props.Checked {
		test.Fatal("重置失败改变了匿名统计开关")
	}
	app.Post(func() { nextErr = nil })
	app.Settle()
	app.Focus("id:app-settings-telemetry-reset")
	app.Key("Enter")
	if message := app.Find("id:app-settings-telemetry-reset-status").Text; message != "匿名标识已重置；统计开关保持不变" {
		test.Fatalf("重试提示 = %q", message)
	}
	if resets != 2 || changes != 0 || app.Find("id:app-settings-telemetry").Props.Checked {
		test.Fatal("重置标识改变了匿名统计开关或未执行重试")
	}
	if value := readStoredValue(test, app, telemetryStorageKey); value != "0" {
		test.Fatal("重置标识修改了已保存的统计开关")
	}
	if nsgotest.Target() == "windows" {
		app.Screenshot("telemetry-reset-id-disabled")
	}
}

// TestTelemetrySaveFailureHonest 验证写入失败时不通知宿主、不乐观改变开关。
func TestTelemetrySaveFailureHonest(t *testing.T) {
	var (
		value   *core.Signal[bool]
		changes int
	)
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		value = core.NewSignal(scope, true)
		return generalSettingsPage(scope, Options{Telemetry: TelemetryOptions{
			Value:  value.Get,
			Change: func(bool) { changes++ },
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{
		"bloat": strings.Repeat("x", core.StorageQuota+1),
	}))

	app.Press("id:app-settings-telemetry")
	if got := app.WaitFor("id:app-settings-telemetry-error", time.Second).Text; got != telemetrySaveFailedMessage {
		t.Fatalf("保存失败提示 = %q", got)
	}
	if !value.Get() || changes != 0 {
		t.Fatalf("保存失败后 value=%v changes=%d", value.Get(), changes)
	}
	if _, ok := app.Storage().GetItem(telemetryStorageKey); ok {
		t.Fatal("保存失败写入了匿名统计键")
	}
}
