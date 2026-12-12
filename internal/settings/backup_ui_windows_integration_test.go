//go:build windows && integration

package settings

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

// TestNativeSettingsBackupFileDialogs 经真实系统文件框导出，再导入同一份磁盘密文。
// 同时验证两种文件框取消、错误口令保旧和中文/空格路径；不读取用户设置或文件。
func TestNativeSettingsBackupFileDialogs(test *testing.T) {
	harness := startNativeSettingsFiles(test, Options{}, SectionGeneral, map[string]string{
		appearanceStorageKey: "light", windowMaterialStorageKey: "none",
	})
	confirm := func(mode, passphrase string) {
		test.Helper()
		harness.surface.Press("id:app-settings-backup-" + mode)
		harness.surface.WaitFor("id:app-settings-backup-dialog", time.Second)
		harness.surface.Type("id:app-settings-backup-passphrase", passphrase)
	}
	continueBackup := func() { harness.surface.Press("id:app-settings-backup-confirm") }
	waitIdle := func() {
		test.Helper()
		harness.surface.WaitUntil(5*time.Second, func() bool {
			return !harness.surface.Find("id:app-settings-backup-import").Props.Disabled
		})
	}
	for _, mode := range []string{"export", "import"} {
		confirm(mode, testBackupPassphrase)
		harness.fileDialog(test, "", continueBackup)
		waitIdle()
		if harness.surface.Exists("id:app-settings-backup-status") {
			test.Fatal("取消系统文件框后仍显示备份状态")
		}
		if entries, err := os.ReadDir(harness.root); err != nil || len(entries) != 0 {
			test.Fatal("取消文件框创建了文件或无法核对临时目录")
		}
	}
	confirm("export", testBackupPassphrase)
	path := harness.fileDialog(test, "设置 备份.json", continueBackup)
	waitIdle()
	if harness.surface.Find("id:app-settings-backup-status").Text != "加密备份已保存" {
		test.Fatal("系统保存完成后未提示成功")
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		test.Fatal(err)
	}
	if !bytes.Contains(ciphertext, []byte(`"ciphertext"`)) || bytes.Contains(ciphertext, []byte(testBackupPassphrase)) {
		test.Fatal("备份缺少密文或泄露口令")
	}
	values, err := decryptBackupValues(test.Context(), testBackupPassphrase, ciphertext)
	if err != nil || values[appearanceStorageKey] != "light" || values[windowMaterialStorageKey] != "none" {
		test.Fatalf("磁盘备份未包含原设置：%v", err)
	}
	harness.app.Post(func() {
		if err := harness.app.Storage().SetItem(appearanceStorageKey, "dark"); err != nil {
			test.Error(err)
		}
		if err := harness.app.Storage().SetItem(windowMaterialStorageKey, "mica"); err != nil {
			test.Error(err)
		}
	})
	harness.app.Settle()
	confirm("import", "incorrect test passphrase")
	harness.fileDialog(test, "设置 备份.json", continueBackup)
	waitIdle()
	if !strings.Contains(harness.surface.Find("id:app-settings-backup-status").Text, "口令错误") ||
		readStoredValue(test, harness.app, appearanceStorageKey) != "dark" ||
		readStoredValue(test, harness.app, windowMaterialStorageKey) != "mica" {
		test.Fatal("错误口令未拒绝或修改了原有设置")
	}
	confirm("import", testBackupPassphrase)
	harness.fileDialog(test, "设置 备份.json", continueBackup)
	waitIdle()
	if !strings.Contains(harness.surface.Find("id:app-settings-backup-status").Text, "设置已恢复") ||
		readStoredValue(test, harness.app, appearanceStorageKey) != "light" ||
		readStoredValue(test, harness.app, windowMaterialStorageKey) != "none" {
		test.Fatal("系统文件框导入后未恢复备份中的设置")
	}
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, ciphertext) {
		test.Fatal("导入修改了原备份文件")
	}
}
