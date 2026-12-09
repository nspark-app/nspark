package settings

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestReadSavedPluginUpdateCheck 覆盖缺失、显式值与损坏值的默认行为。
func TestReadSavedPluginUpdateCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored string
		has    bool
		want   bool
	}{
		{name: "默认开启", want: true},
		{name: "显式开启", stored: "1", has: true, want: true},
		{name: "关闭", stored: "0", has: true, want: false},
		{name: "损坏值回到默认", stored: "off", has: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cx *core.Scope
			options := []nsgotest.Option{testDesktopEnvironment()}
			if tc.has {
				options = append(options, nsgotest.Storage(map[string]string{
					pluginUpdateCheckStorageKey: tc.stored,
				}))
			}
			app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, options...)
			var got bool
			app.Post(func() { got = ReadSavedPluginUpdateCheck(cx) })
			app.Settle()
			if got != tc.want {
				t.Fatalf("ReadSavedPluginUpdateCheck() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestSavePluginUpdateCheck 验证关闭与恢复默认都会立即反映到读取结果。
func TestSavePluginUpdateCheck(t *testing.T) {
	var cx *core.Scope
	app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, testDesktopEnvironment())
	var saveErr error
	var got bool
	app.Post(func() { saveErr = SavePluginUpdateCheck(cx, false) })
	app.Settle()
	if saveErr != nil {
		t.Fatalf("SavePluginUpdateCheck(false) error = %v", saveErr)
	}
	app.Post(func() { got = ReadSavedPluginUpdateCheck(cx) })
	app.Settle()
	if got {
		t.Fatal("关闭后仍报告自动检查开启")
	}
	app.Post(func() { saveErr = SavePluginUpdateCheck(cx, true) })
	app.Settle()
	if saveErr != nil {
		t.Fatalf("SavePluginUpdateCheck(true) error = %v", saveErr)
	}
	app.Post(func() { got = ReadSavedPluginUpdateCheck(cx) })
	app.Settle()
	if !got {
		t.Fatal("恢复默认后仍报告自动检查关闭")
	}
}

// TestPluginUpdateCheckRow 验证通用页开关保存后通知宿主。
func TestPluginUpdateCheckRow(t *testing.T) {
	changed := make(chan bool, 4)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionGeneral),
			PluginUpdates: PluginUpdateOptions{
				Value:  func() bool { return ReadSavedPluginUpdateCheck(cx) },
				Change: func(enabled bool) { changed <- enabled },
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	surface.Find("id:app-settings-plugin-update-check")

	surface.Press("id:app-settings-plugin-update-check")
	select {
	case enabled := <-changed:
		if enabled {
			t.Fatal("默认开启时切换应请求关闭")
		}
	case <-time.After(time.Second):
		t.Fatal("关闭自动检查后未通知宿主")
	}
	surface.Press("id:app-settings-plugin-update-check")
	select {
	case enabled := <-changed:
		if !enabled {
			t.Fatal("再次切换应请求恢复开启")
		}
	case <-time.After(time.Second):
		t.Fatal("恢复自动检查后未通知宿主")
	}
}
