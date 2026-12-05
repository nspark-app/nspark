package app

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// testDesktopEnvironment 让无头测试按 Windows 桌面应用启动，窗口才会真实打开。
func testDesktopEnvironment() nsgotest.Option {
	return nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop})
}

// appAppearance 在应用作用域读取当前外观；Post 保证读取发生在图线程。
func appAppearance(t *testing.T, app *nsgotest.App, cx *core.Scope) core.Appearance {
	t.Helper()
	got := make(chan core.Appearance, 1)
	app.Post(func() { got <- cx.Env().Appearance() })
	app.Settle()
	select {
	case appearance := <-got:
		return appearance
	default:
		t.Fatal("未能读取应用外观")
		return core.AppearanceSystem
	}
}

func TestApplySavedAppearance(t *testing.T) {
	cases := []struct {
		name   string
		stored *string
		want   core.Appearance
	}{
		{name: "无保存值跟随系统", want: core.AppearanceSystem},
		{name: "保存浅色", stored: new(appearanceLightValue), want: core.AppearanceLight},
		{name: "保存深色", stored: new(appearanceDarkValue), want: core.AppearanceDark},
		{name: "异常值回到系统默认", stored: new("sepia"), want: core.AppearanceSystem},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cx *core.Scope
			options := []nsgotest.Option{testDesktopEnvironment()}
			if tc.stored != nil {
				options = append(options, nsgotest.Storage(map[string]string{
					appearanceStorageKey: *tc.stored,
				}))
			}
			app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, options...)

			app.Post(func() { applySavedAppearance(cx) })
			app.Settle()
			if got := appAppearance(t, app, cx); got != tc.want {
				t.Fatalf("应用外观 = %v，期望 %v", got, tc.want)
			}
		})
	}
}

func TestAppSettingsWindowControlsAndReuse(t *testing.T) {
	var cx *core.Scope
	var first *desktop.Window
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		first = openAppSettings(scope)
	}, testDesktopEnvironment())
	if first == nil {
		t.Fatal("设置窗口未打开")
	}

	surface := app.Surface("title:" + settingsWindowTitle)
	assertBackgroundFillsWindow := func() {
		t.Helper()
		bounds := surface.Find("id:app-settings").Bounds().Size
		if bounds.Width != settingsWindowWidth || bounds.Height != settingsWindowHeight {
			t.Fatalf("设置背景仅覆盖 %v，窗口大小为 %v×%v", bounds, settingsWindowWidth, settingsWindowHeight)
		}
	}
	assertBackgroundFillsWindow()
	surface.Find("id:app-settings-theme")

	// 当前为跟随系统：打开下拉后连续下移到“深色”，回车保存。
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter")

	if value, ok := app.Storage().GetItem(appearanceStorageKey); !ok || value != appearanceDarkValue {
		t.Fatalf("保存外观 = %q（存在 %v），期望 %q", value, ok, appearanceDarkValue)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceDark {
		t.Fatalf("应用外观 = %v，期望深色", got)
	}
	assertBackgroundFillsWindow()

	// 再次打开应复用同一窗口，而不是新开一个。
	var second *desktop.Window
	app.Post(func() { second = openAppSettings(cx) })
	app.Settle()
	if second != first {
		t.Fatal("重复打开应复用同一设置窗口")
	}
	app.Surface("title:" + settingsWindowTitle)

	// 恢复默认：当前为深色，打开下拉后两次上移到“跟随系统”。
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("up")
	surface.Key("up")
	surface.Key("enter")

	if value, ok := app.Storage().GetItem(appearanceStorageKey); ok {
		t.Fatalf("恢复默认后仍保存了 %q", value)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceSystem {
		t.Fatalf("恢复默认后外观 = %v，期望跟随系统", got)
	}
}

func TestAppSettingsSaveFailureHonest(t *testing.T) {
	// 预置超过存储配额的数据，让后续写入必然失败。
	bloat := strings.Repeat("x", core.StorageQuota+1)
	var cx *core.Scope
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		openAppSettings(scope)
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"bloat": bloat}))

	surface := app.Surface("title:" + settingsWindowTitle)
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter") // 浅色

	surface.WaitFor("id:app-settings-save-error", time.Second)
	if value, ok := app.Storage().GetItem(appearanceStorageKey); ok {
		t.Fatalf("保存失败时不应写入外观设置，实际保存了 %q", value)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceSystem {
		t.Fatalf("保存失败后外观 = %v，期望保持跟随系统", got)
	}
}
