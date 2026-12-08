package settings

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestPluginRecoveryPersistence 验证固定选项、默认键删除及损坏值回退。
func TestPluginRecoveryPersistence(t *testing.T) {
	var (
		initial, readZero, readDefault, readCorrupt time.Duration
		saveZeroErr, saveDefaultErr, invalidErr     error
		storedAfterDefault                          string
		storedAfterDefaultOK                        bool
	)
	nsgotest.StartApp(t, func(scope *core.Scope) {
		initial = ReadSavedPluginRecovery(scope)

		saveZeroErr = SavePluginRecovery(scope, 0)
		readZero = ReadSavedPluginRecovery(scope)

		saveDefaultErr = SavePluginRecovery(scope, DefaultPluginRecovery)
		readDefault = ReadSavedPluginRecovery(scope)
		storedAfterDefault, storedAfterDefaultOK = scope.Storage().GetItem(pluginRecoveryStorageKey)

		invalidErr = SavePluginRecovery(scope, 2*time.Second)
		_ = scope.Storage().SetItem(pluginRecoveryStorageKey, "bogus")
		readCorrupt = ReadSavedPluginRecovery(scope)
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{pluginRecoveryStorageKey: "900"}))

	if initial != 15*time.Minute {
		t.Fatalf("已保存恢复期 = %v，期望 15 分钟", initial)
	}
	if saveZeroErr != nil || readZero != 0 {
		t.Fatalf("保存立即关闭 = %v, %v，期望 0", saveZeroErr, readZero)
	}
	if saveDefaultErr != nil || readDefault != DefaultPluginRecovery {
		t.Fatalf("恢复默认 = %v, %v，期望 %v", saveDefaultErr, readDefault, DefaultPluginRecovery)
	}
	if storedAfterDefaultOK {
		t.Fatalf("默认恢复期仍保存了 %q", storedAfterDefault)
	}
	if !errors.Is(invalidErr, errInvalidPluginRecovery) {
		t.Fatalf("非固定选项错误 = %v", invalidErr)
	}
	if readCorrupt != DefaultPluginRecovery {
		t.Fatalf("损坏值恢复期 = %v，期望默认值", readCorrupt)
	}
}

// TestPluginRecoverySetting 验证下拉展示当前值，保存成功后才通知宿主并更新显示。
func TestPluginRecoverySetting(t *testing.T) {
	var (
		value   *core.Signal[time.Duration]
		changes []time.Duration
	)
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		value = core.NewSignal(scope, ReadSavedPluginRecovery(scope))
		return generalSettingsPage(scope, Options{PluginRecovery: PluginRecoveryOptions{
			Value: value.Get,
			Change: func(next time.Duration) {
				changes = append(changes, next)
				value.Set(next)
			},
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if got := app.Find("id:app-settings-plugin-recovery-value").Text; got != "5 分钟" {
		t.Fatalf("默认触发器 = %q", got)
	}

	// 当前为默认 5 分钟：打开后下移到 15 分钟并确认。
	app.Focus("id:app-settings-plugin-recovery")
	app.Key("down")
	app.Key("down")
	app.Key("enter")

	if len(changes) != 1 || changes[0] != 15*time.Minute {
		t.Fatalf("恢复期变更 = %v，期望 [15m]", changes)
	}
	if stored, ok := app.Storage().GetItem(pluginRecoveryStorageKey); !ok || stored != "900" {
		t.Fatalf("保存恢复期 = %q（存在 %v），期望 900", stored, ok)
	}
	if value.Get() != 15*time.Minute {
		t.Fatalf("宿主恢复期 = %v，期望 15 分钟", value.Get())
	}
	if got := app.Find("id:app-settings-plugin-recovery-value").Text; got != "15 分钟" {
		t.Fatalf("更新后触发器 = %q", got)
	}
}

// TestPluginRecoverySettingUnavailable 未注入宿主动作时保留入口并明确不可用。
func TestPluginRecoverySettingUnavailable(t *testing.T) {
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		return generalSettingsPage(scope, Options{}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))

	if got := app.Find("id:app-settings-plugin-recovery-status").Text; got != "插件恢复期设置不可用" {
		t.Fatalf("未注入宿主动作时的说明 = %q", got)
	}
	if got := app.Find("id:app-settings-plugin-recovery-value").Text; got != "不可用" {
		t.Fatalf("未注入宿主动作时的触发器 = %q", got)
	}
}

// TestPluginRecoverySaveFailureHonest 写入失败时保留宿主当前值并显示固定原因。
func TestPluginRecoverySaveFailureHonest(t *testing.T) {
	// 预置超过存储配额的数据，让后续写入必然失败。
	bloat := strings.Repeat("x", core.StorageQuota+1)
	var (
		value   *core.Signal[time.Duration]
		changes int
	)
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		value = core.NewSignal(scope, DefaultPluginRecovery)
		return generalSettingsPage(scope, Options{PluginRecovery: PluginRecoveryOptions{
			Value:  value.Get,
			Change: func(time.Duration) { changes++ },
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"bloat": bloat}), nsgotest.Size(800, 556))

	app.Focus("id:app-settings-plugin-recovery")
	app.Key("down")
	app.Key("down")
	app.Key("enter")

	app.WaitFor("id:app-settings-plugin-recovery-error", time.Second)
	if changes != 0 || value.Get() != DefaultPluginRecovery {
		t.Fatalf("保存失败后仍通知了宿主：changes=%d, value=%v", changes, value.Get())
	}
	if got := app.Find("id:app-settings-plugin-recovery-error").Text; got != pluginRecoverySaveFailedMessage {
		t.Fatalf("保存失败说明 = %q", got)
	}
}
