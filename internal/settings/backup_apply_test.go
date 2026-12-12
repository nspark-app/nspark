//go:build windows

package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func setBackupImportFixture(test *testing.T, harness *backupUIHarness) {
	test.Helper()
	path := filepath.Join(test.TempDir(), "fixture.json")
	if err := os.WriteFile(path, []byte("fixture for injected decoder"), 0o600); err != nil {
		test.Fatal(err)
	}
	harness.app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: path}} }
}

func TestBackupWaitsForHostApplicationAndKeepsOmittedValues(test *testing.T) {
	var pending *PreferenceUpdate
	var done func(error)
	var requestContext context.Context
	harness := startBackupUITest(test, func(backup *backupUI) {
		if err := BindLocalPreferences(backup.scope); err != nil {
			test.Fatal(err)
		}
		if err := SavePluginRecovery(backup.scope, time.Minute); err != nil {
			test.Fatal(err)
		}
		backup.decrypt = func(context.Context, string, []byte) (map[string]string, error) {
			return map[string]string{appearanceStorageKey: "dark"}, nil
		}
		backup.apply = func(ctx context.Context, change PreferenceChange, complete func(error)) {
			var err error
			pending, err = BeginPreferenceUpdate(ctx, backup.scope, change)
			if err != nil {
				test.Error(err)
				complete(err)
				return
			}
			requestContext, done = ctx, complete
		}
	})
	setBackupImportFixture(test, harness)
	harness.confirm("import")
	harness.surface.WaitUntil(time.Second, func() bool {
		return harness.surface.Find("id:app-settings-backup-status").Text == "正在应用设置并确认呼出快捷键…"
	})
	harness.app.Post(func() {
		if !harness.backup.busy.Get() || readSavedAppearance(harness.backup.scope) != core.AppearanceLight || done == nil {
			test.Fatal("backup reported success or wrote preferences before host confirmation")
		}
		if _, err := pending.Commit(requestContext); err != nil {
			test.Fatal(err)
		}
		harness.backup.cancel()
		done(nil)
	})
	harness.app.Settle()
	if got := harness.surface.Find("id:app-settings-backup-status").Text; got != "设置已恢复并应用" {
		test.Fatalf("late cancellation erased a confirmed application: %q", got)
	}
	harness.app.Post(func() {
		if ReadSavedPluginRecovery(harness.backup.scope) != time.Minute || readSavedAppearance(harness.backup.scope) != core.AppearanceDark {
			test.Fatal("backup merge lost an omitted preference")
		}
	})
	harness.app.Settle()
}

func TestBackupDoesNotOverwriteEditsDuringDecryption(test *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	harness := startBackupUITest(test, func(backup *backupUI) {
		if err := BindLocalPreferences(backup.scope); err != nil {
			test.Fatal(err)
		}
		backup.decrypt = func(ctx context.Context, _ string, _ []byte) (map[string]string, error) {
			close(started)
			select {
			case <-proceed:
				return map[string]string{appearanceStorageKey: "dark"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		backup.apply = func(ctx context.Context, change PreferenceChange, done func(error)) {
			update, err := BeginPreferenceUpdate(ctx, backup.scope, change)
			if err == nil {
				update.Close()
				test.Error("stale decrypted result acquired edit barrier")
			}
			done(err)
		}
	})
	setBackupImportFixture(test, harness)
	harness.confirm("import")
	select {
	case <-started:
	case <-time.After(time.Second):
		test.Fatal("decryption did not start")
	}
	harness.app.Post(func() {
		if err := SaveAutoPaste(harness.backup.scope, 5*time.Second); err != nil {
			test.Fatal(err)
		}
	})
	harness.app.Settle()
	release()
	harness.surface.WaitUntil(time.Second, func() bool {
		return harness.surface.Find("id:app-settings-backup-status").Text == "设置已在导入期间更改，请重新导入"
	})
	harness.app.Post(func() {
		if readSavedAppearance(harness.backup.scope) != core.AppearanceLight || ReadSavedAutoPaste(harness.backup.scope) != 5*time.Second {
			test.Fatal("stale import overwrote local preferences")
		}
	})
	harness.app.Settle()
}

func TestBackupCancelledApplicationStillReportsRestoreFailure(test *testing.T) {
	var done func(error)
	harness := startBackupUITest(test, func(backup *backupUI) {
		if err := BindLocalPreferences(backup.scope); err != nil {
			test.Fatal(err)
		}
		backup.decrypt = func(context.Context, string, []byte) (map[string]string, error) {
			return map[string]string{appearanceStorageKey: "dark"}, nil
		}
		backup.apply = func(_ context.Context, _ PreferenceChange, complete func(error)) { done = complete }
	})
	setBackupImportFixture(test, harness)
	harness.confirm("import")
	harness.surface.WaitUntil(time.Second, func() bool {
		return harness.surface.Find("id:app-settings-backup-status").Text == "正在应用设置并确认呼出快捷键…"
	})
	harness.app.Post(func() {
		harness.backup.cancel()
		done(errors.Join(context.Canceled, ErrPreferenceKeyRestore))
	})
	harness.app.Settle()
	if got := harness.surface.Find("id:app-settings-backup-status").Text; got != "恢复未完成，原快捷键未能恢复；请通过托盘打开并核对设置" {
		test.Fatalf("cancellation hid failed restoration: %q", got)
	}
}
