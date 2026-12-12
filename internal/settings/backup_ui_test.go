package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	if nsgotest.Target() != "" {
		t.Skip("保存框 hook 仅在无头模式运行")
	}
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
	if nsgotest.Target() != "" {
		t.Skip("文件选择器 hook 仅在无头模式运行")
	}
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

type backupUIHarness struct {
	app     *nsgotest.App
	surface *nsgotest.Surface
	backup  *backupUI
}

func startBackupUITest(test *testing.T, setup func(*backupUI)) *backupUIHarness {
	test.Helper()
	if nsgotest.Target() != "" {
		test.Skip("文件选择器与后台门闩夹具仅在无头模式运行")
	}
	harness := &backupUIHarness{}
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		openSettingsTestContent(test, scope, func(view *core.Scope) core.Node {
			harness.backup = newBackupUI(view)
			if setup != nil {
				setup(harness.backup)
			}
			colors := settingsColorsFor(false)
			return core.View{Children: []core.Node{harness.backup.section(colors), harness.backup.dialog(colors)}}
		})
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{appearanceStorageKey: "light"}))
	harness.surface = settingsTestSurface(test, harness.app)
	return harness
}

func (harness *backupUIHarness) confirm(mode string) {
	harness.surface.Press("id:app-settings-backup-" + mode)
	harness.surface.WaitFor("id:app-settings-backup-dialog", time.Second)
	harness.surface.Type("id:app-settings-backup-passphrase", testBackupPassphrase)
	harness.surface.Press("id:app-settings-backup-confirm")
}

func (harness *backupUIHarness) waitIdle() {
	harness.surface.WaitUntil(2*time.Second, func() bool {
		return !harness.surface.Find("id:app-settings-backup-export").Props.Disabled
	})
}

func TestSettingsBackupExportRunsInBackgroundWithSnapshot(test *testing.T) {
	started := make(chan map[string]string, 1)
	release := make(chan struct{})
	harness := startBackupUITest(test, func(backup *backupUI) {
		backup.encrypt = func(_ context.Context, _ string, values map[string]string) ([]byte, error) {
			started <- values
			<-release
			return []byte("encrypted fixture"), nil
		}
	})
	finish := sync.OnceFunc(func() { close(release) })
	test.Cleanup(finish)
	harness.confirm("export")
	var snapshot map[string]string
	select {
	case snapshot = <-started:
	case <-time.After(time.Second):
		test.Fatal("后台加密未启动")
	}
	harness.app.Post(func() {
		harness.backup.begin("import")
		harness.backup.confirm()
		if err := harness.app.Storage().SetItem(appearanceStorageKey, "dark"); err != nil {
			test.Error(err)
		}
	})
	harness.app.Settle()
	if snapshot[appearanceStorageKey] != "light" || len(harness.app.Saves) != 0 || len(harness.app.FilePicks) != 0 {
		test.Fatal("快照变化或重复动作触发了新请求")
	}
	if !harness.surface.Find("id:app-settings-backup-import").Props.Disabled {
		test.Fatal("加密期间未禁用导入")
	}
	finish()
	harness.waitIdle()
	if len(harness.app.Saves) != 1 || string(harness.app.Saves[0].Data) != "encrypted fixture" {
		test.Fatal("后台结果没有交付保存请求")
	}
}

func TestSettingsBackupCancelledExportDropsLateResult(test *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	harness := startBackupUITest(test, func(backup *backupUI) {
		backup.encrypt = func(context.Context, string, map[string]string) ([]byte, error) {
			close(started)
			<-release
			return []byte("late ciphertext"), nil
		}
	})
	finish := sync.OnceFunc(func() { close(release) })
	test.Cleanup(finish)
	harness.confirm("export")
	select {
	case <-started:
	case <-time.After(time.Second):
		test.Fatal("后台加密未启动")
	}
	harness.surface.Press("id:app-settings-backup-stop")
	if !harness.surface.Find("id:app-settings-backup-export").Props.Disabled {
		test.Fatal("旧 KDF 未退出就允许启动下一次操作")
	}
	finish()
	harness.waitIdle()
	if len(harness.app.Saves) != 0 || harness.surface.Find("id:app-settings-backup-status").Text != "备份操作已取消" {
		test.Fatal("取消后仍交付了备份")
	}
}

func TestSettingsBackupImportBoundsBeforeDecryption(test *testing.T) {
	for _, testCase := range []struct {
		name    string
		prepare func(*testing.T) string
		message string
	}{
		{name: "oversized", prepare: func(test *testing.T) string {
			path := filepath.Join(test.TempDir(), "oversized.json")
			if err := os.WriteFile(path, make([]byte, backupMaxFileBytes+1), 0o600); err != nil {
				test.Fatal(err)
			}
			return path
		}, message: "备份文件无效或版本不兼容"},
		{name: "directory", prepare: func(test *testing.T) string { return test.TempDir() }, message: "备份文件无效或版本不兼容"},
		{name: "missing", prepare: func(test *testing.T) string {
			return filepath.Join(test.TempDir(), "missing.json")
		}, message: "读取备份失败，请稍后重试"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			var called atomic.Bool
			harness := startBackupUITest(test, func(backup *backupUI) {
				backup.decrypt = func(context.Context, string, []byte) (map[string]string, error) {
					called.Store(true)
					return map[string]string{appearanceStorageKey: "dark"}, nil
				}
			})
			path := testCase.prepare(test)
			harness.app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: path}} }
			harness.confirm("import")
			harness.waitIdle()
			if called.Load() || readStoredValue(test, harness.app, appearanceStorageKey) != "light" {
				test.Fatal("不合法的文件进入了解密或恢复阶段")
			}
			if message := harness.surface.Find("id:app-settings-backup-status").Text; message != testCase.message {
				test.Fatalf("导入失败提示 = %q", message)
			}
		})
	}
}

func TestSettingsBackupCancelledImportKeepsStorage(test *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	harness := startBackupUITest(test, func(backup *backupUI) {
		backup.decrypt = func(context.Context, string, []byte) (map[string]string, error) {
			close(started)
			<-release
			return map[string]string{appearanceStorageKey: "dark"}, nil
		}
	})
	finish := sync.OnceFunc(func() { close(release) })
	test.Cleanup(finish)
	path := filepath.Join(test.TempDir(), "fixture.json")
	if err := os.WriteFile(path, []byte("encrypted fixture"), 0o600); err != nil {
		test.Fatal(err)
	}
	harness.app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: path}} }
	harness.confirm("import")
	select {
	case <-started:
	case <-time.After(time.Second):
		test.Fatal("后台解密未启动")
	}
	harness.surface.Press("id:app-settings-backup-stop")
	finish()
	harness.waitIdle()
	if value := readStoredValue(test, harness.app, appearanceStorageKey); value != "light" {
		test.Fatalf("取消后仍恢复了设置：%q", value)
	}
	harness.app.Post(func() {
		harness.backup.decrypt = func(context.Context, string, []byte) (map[string]string, error) {
			return map[string]string{appearanceStorageKey: "dark"}, nil
		}
	})
	harness.app.Settle()
	harness.confirm("import")
	harness.waitIdle()
	if value := readStoredValue(test, harness.app, appearanceStorageKey); value != "dark" {
		test.Fatalf("取消后无法正常重试：%q", value)
	}
}

func TestSettingsBackupLatePickerAndSaveResults(test *testing.T) {
	for _, mode := range []string{"import", "export"} {
		test.Run(mode, func(test *testing.T) {
			harness := startBackupUITest(test, func(backup *backupUI) {
				backup.encrypt = func(context.Context, string, map[string]string) ([]byte, error) {
					return []byte("new ciphertext"), nil
				}
			})
			path := filepath.Join(test.TempDir(), "existing.json")
			if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
				test.Fatal(err)
			}
			harness.app.PickFiles = func(nsgotest.FilePick) []core.File {
				harness.backup.cancel()
				return []core.File{{Path: path}}
			}
			harness.app.SaveFile = func(nsgotest.FileSave) string {
				harness.backup.cancel()
				return path
			}
			harness.confirm(mode)
			harness.waitIdle()
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "original" {
				test.Fatalf("已取消的保存覆盖原文件：%q, %v", data, err)
			}
			if value := readStoredValue(test, harness.app, appearanceStorageKey); value != "light" {
				test.Fatal("已取消的文件选择恢复了设置")
			}
			if message := harness.surface.Find("id:app-settings-backup-status").Text; message != "备份操作已取消" {
				test.Fatalf("晚到回调状态 = %q", message)
			}
		})
	}
}

func TestSettingsBackupInvalidPassphraseClearsInput(test *testing.T) {
	harness := startBackupUITest(test, nil)
	harness.app.Post(func() {
		harness.backup.begin("export")
		harness.backup.passphrase.Set(strings.Repeat("a", backupMaxPassphraseBytes+1))
		harness.backup.confirm()
	})
	harness.app.Settle()
	if message := harness.surface.Find("id:app-settings-backup-status").Text; message != backupErrorMessage(ErrBackupPassphraseTooLong) {
		test.Fatalf("过长口令提示 = %q", message)
	}
	var input string
	harness.app.Post(func() { input = harness.backup.passphrase.GetUntracked() })
	harness.app.Settle()
	if input != "" || len(harness.app.Saves) != 0 {
		test.Fatal("不合法的口令被保留或触发保存")
	}
}

func TestSettingsBackupOwnerDisposalWaitsForWorker(test *testing.T) {
	var shown *core.Signal[bool]
	var backup *backupUI
	var exited atomic.Bool
	started := make(chan struct{})
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		shown = core.NewSignal(scope, true)
		return core.Show{When: shown.Get, Then: func(owner *core.Scope) core.Node {
			backup = newBackupUI(owner)
			backup.encrypt = func(ctx context.Context, _ string, _ map[string]string) ([]byte, error) {
				close(started)
				<-ctx.Done()
				exited.Store(true)
				return nil, ctx.Err()
			}
			return core.View{}
		}}
	})
	app.Post(func() {
		backup.begin("export")
		backup.passphrase.Set(testBackupPassphrase)
		backup.confirm()
	})
	app.Settle()
	select {
	case <-started:
	case <-time.After(time.Second):
		test.Fatal("后台任务未启动")
	}
	app.Post(func() { shown.Set(false) })
	app.Settle()
	if !exited.Load() || len(app.Saves) != 0 || !errors.Is(backup.ctx.Err(), context.Canceled) {
		test.Fatal("所有者销毁后仍有后台任务或保存请求")
	}
}

func TestSettingsBackupPromptSurvivesThemeAndClearsOnNavigation(test *testing.T) {
	harness := startDiagnosticsTest(test, Options{})
	harness.surface.Press("id:app-settings-nav-general")
	harness.surface.Press("id:app-settings-backup-export")
	harness.surface.Type("id:app-settings-backup-passphrase", testBackupPassphrase)
	harness.app.Post(func() { harness.scope.SetAppearance(core.AppearanceDark) })
	harness.app.Settle()
	if value := harness.surface.Find("id:app-settings-backup-passphrase").Text; value != testBackupPassphrase {
		test.Fatal("主题变化丢失口令输入")
	}
	harness.app.Post(func() { harness.section.Set(SectionAbout) })
	harness.app.Settle()
	harness.surface.WaitForGone("id:app-settings-backup-dialog", time.Second)
	harness.surface.Press("id:app-settings-nav-general")
	harness.surface.Press("id:app-settings-backup-export")
	if value := harness.surface.Find("id:app-settings-backup-passphrase").Text; value != "" {
		test.Fatal("离页后重新打开仍保留旧口令")
	}
	harness.surface.Press("id:app-settings-backup-cancel")
}
