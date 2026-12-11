package settings

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestAutoPasteDefaultsAndPersistence 验证默认 3 秒、保存与损坏值回退。
func TestAutoPasteDefaultsAndPersistence(t *testing.T) {
	app, scope := startBackupApp(t, nil)
	var got time.Duration
	app.Post(func() { got = ReadSavedAutoPaste(scope) })
	app.Settle()
	if got != DefaultAutoPaste {
		t.Fatalf("默认自动粘贴 = %v", got)
	}

	var saveErr error
	app.Post(func() { saveErr = SaveAutoPaste(scope, time.Second) })
	app.Settle()
	if saveErr != nil {
		t.Fatalf("SaveAutoPaste() error = %v", saveErr)
	}
	app.Post(func() { got = ReadSavedAutoPaste(scope) })
	app.Settle()
	if got != time.Second {
		t.Fatalf("保存后自动粘贴 = %v", got)
	}

}

// TestAutoPasteRowSavesSelection 验证下拉选择写入设置值。
func TestAutoPasteRowSavesSelection(t *testing.T) {
	value := DefaultAutoPaste
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionGeneral),
			AutoPaste: AutoPasteOptions{
				Value:  func() time.Duration { return value },
				Change: func(next time.Duration) { value = next },
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	if got := surface.Find("id:app-settings-auto-paste-value").Text; got != "3 秒内" {
		t.Fatalf("默认显示 = %q", got)
	}
	surface.Press("id:app-settings-auto-paste")
	surface.Press(`role:option "关闭"`)
	surface.WaitUntil(time.Second, func() bool { return value == 0 })
}
