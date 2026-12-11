package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func startGeneralBackupApp(t *testing.T, seed map[string]string) (*nsgotest.App, *nsgotest.Surface) {
	t.Helper()
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionGeneral),
		}))
	}, testDesktopEnvironment(), nsgotest.Storage(seed))

	return app, settingsTestSurface(t, app)
}

// TestSettingsBackupExportUI 验证短口令被拒绝，合法口令导出加密文件并提示成功。
func TestSettingsBackupExportUI(t *testing.T) {
	app, surface := startGeneralBackupApp(t, map[string]string{
		appearanceStorageKey:     "dark",
		windowMaterialStorageKey: "mica",
	})
	savePath := filepath.Join(t.TempDir(), "nspark-settings-backup.json")
	app.SaveFile = func(nsgotest.FileSave) string { return savePath }

	surface.Press("id:app-settings-backup-export")
	surface.WaitFor("id:app-settings-backup-dialog", time.Second)
	surface.Type("id:app-settings-backup-passphrase", "short")
	surface.Press("id:app-settings-backup-confirm")
	surface.WaitFor("id:app-settings-backup-status", time.Second)
	if got := surface.Find("id:app-settings-backup-status").Text; got != "口令至少需要 8 个字符" {
		t.Fatalf("短口令状态 = %q", got)
	}
	if len(app.Saves) != 0 {
		t.Fatal("短口令触发了备份保存")
	}

	surface.Press("id:app-settings-backup-export")
	surface.WaitFor("id:app-settings-backup-dialog", time.Second)
	surface.Type("id:app-settings-backup-passphrase", testBackupPassphrase)
	surface.Press("id:app-settings-backup-confirm")
	surface.WaitUntil(time.Second, func() bool {
		return surface.Find("id:app-settings-backup-status").Text == "加密备份已保存"
	})
	if len(app.Saves) != 1 || app.Saves[0].Name != "nspark-settings-backup.json" ||
		!strings.Contains(string(app.Saves[0].Data), "ciphertext") {
		t.Fatalf("备份保存请求 = %+v", app.Saves)
	}
}

// TestSettingsBackupImportUI 验证导入使用所选文件恢复设置；错误口令不改设置。
func TestSettingsBackupImportUI(t *testing.T) {
	// 先用源实例生成真实加密备份。
	source, sourceSurface := startGeneralBackupApp(t, map[string]string{
		appearanceStorageKey:     "dark",
		windowMaterialStorageKey: "mica",
	})
	var encrypted []byte
	source.SaveFile = func(save nsgotest.FileSave) string {
		encrypted = append([]byte(nil), save.Data...)
		return ""
	}
	sourceSurface.Press("id:app-settings-backup-export")
	sourceSurface.WaitFor("id:app-settings-backup-dialog", time.Second)
	sourceSurface.Type("id:app-settings-backup-passphrase", testBackupPassphrase)
	sourceSurface.Press("id:app-settings-backup-confirm")
	sourceSurface.WaitUntil(time.Second, func() bool { return len(encrypted) > 0 })
	if len(encrypted) == 0 {
		t.Fatal("未能生成用来导入的备份")
	}
	backupPath := filepath.Join(t.TempDir(), "backup.json")
	if err := os.WriteFile(backupPath, encrypted, 0o600); err != nil {
		t.Fatal(err)
	}

	target, surface := startGeneralBackupApp(t, map[string]string{
		appearanceStorageKey:     "light",
		windowMaterialStorageKey: "none",
	})
	target.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: backupPath}} }

	surface.Press("id:app-settings-backup-import")
	surface.WaitFor("id:app-settings-backup-dialog", time.Second)
	surface.Type("id:app-settings-backup-passphrase", "wrong passphrase here")
	surface.Press("id:app-settings-backup-confirm")
	surface.WaitUntil(time.Second, func() bool {
		return strings.Contains(surface.Find("id:app-settings-backup-status").Text, "口令错误")
	})
	if got := readStoredValue(t, target, appearanceStorageKey); got != "light" {
		t.Fatalf("错误口令修改了设置：%q", got)
	}

	surface.Press("id:app-settings-backup-import")
	surface.WaitFor("id:app-settings-backup-dialog", time.Second)
	surface.Type("id:app-settings-backup-passphrase", testBackupPassphrase)
	surface.Press("id:app-settings-backup-confirm")
	surface.WaitUntil(2*time.Second, func() bool {
		return strings.Contains(surface.Find("id:app-settings-backup-status").Text, "设置已恢复")
	})
	if got := readStoredValue(t, target, appearanceStorageKey); got != "dark" {
		t.Fatalf("恢复后的外观 = %q", got)
	}
	if got := readStoredValue(t, target, windowMaterialStorageKey); got != "mica" {
		t.Fatalf("恢复后的材质 = %q", got)
	}
}

// readStoredValue 在图线程读取应用 KV 的键值。
func readStoredValue(t *testing.T, app *nsgotest.App, key string) string {
	t.Helper()
	var value string
	var ok bool
	app.Post(func() { value, ok = app.Storage().GetItem(key) })
	app.Settle()
	if !ok {
		return ""
	}
	return value
}
