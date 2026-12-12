//go:build windows

package app

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

func TestApplicationUsesDurablePreferenceStore(test *testing.T) {
	host := New(nil, noApplications, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	host.EnablePreferencePersistence()
	var scope *core.Scope
	app := nsgotest.StartApp(test, func(owner *core.Scope) {
		scope = owner
		host.start(test.Context(), owner)
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{
		"appearance": "dark", "appearance.material": "mica", "launcher.hotkey": "ctrl+alt+j",
		"private.token": "not-migrated", "telemetry.enabled": "0",
	}))
	if appAppearance(test, app, scope) != core.AppearanceDark {
		test.Fatal("startup did not use migrated appearance")
	}
	var saveErr error
	app.Post(func() { saveErr = settingsview.SaveWindowMaterial(scope, desktop.WindowMaterialAcrylic) })
	app.Settle()
	if saveErr != nil {
		test.Fatal(saveErr)
	}
	data, err := os.ReadFile(filepath.Join(scope.DataDir(), "preferences", "preferences.json"))
	if err != nil || bytes.Contains(data, []byte("not-migrated")) || bytes.Contains(data, []byte("telemetry.enabled")) {
		test.Fatal("committed preference file missing or contains unrelated data")
	}
	var document struct {
		Payload jsontext.Value `json:"payload"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		test.Fatal(err)
	}
	codec, err := settingsview.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Decode(document.Payload)
	if err != nil {
		test.Fatal(err)
	}
	values, err := codec.Values(snapshot)
	if err != nil || values["appearance.material"] != "acrylic" || values["launcher.hotkey"] != "ctrl+alt+j" {
		test.Fatalf("file was not committed before save returned: %v, %v", values, err)
	}
	app.Post(func() {
		if value, _ := scope.Storage().GetItem("appearance.material"); value != "mica" {
			test.Error("formal path also wrote stale legacy preferences")
		}
	})
	app.Settle()
}

func TestApplicationBackupUsesCheckedPreferenceApplication(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("完整文件选择器及占用注入在无头模式验证")
	}
	const passphrase = "preference-backup-test-passphrase"
	const next = "ctrl+alt+k"
	values := map[string]string{
		"appearance": "dark", "launcher.hotkey": next, "appearance.material": "mica",
		"plugin.recovery": "60", "clipboard.autopaste": "5", "plugin.update-check": "0",
	}
	var encrypted []byte
	nsgotest.Start(test, func(scope *core.Scope) core.Node {
		var err error
		encrypted, err = settingsview.EncryptSettingsBackup(scope, passphrase)
		if err != nil {
			test.Fatal(err)
		}
		return core.Text{Content: "backup source"}
	}, nsgotest.Storage(values))
	path := filepath.Join(test.TempDir(), "preferences.json")
	if err := os.WriteFile(path, encrypted, 0o600); err != nil {
		test.Fatal(err)
	}
	for _, taken := range []bool{false, true} {
		name := "confirmed"
		if taken {
			name = "hotkey taken"
		}
		test.Run(name, func(test *testing.T) {
			host := New(nil, noApplications, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			host.EnablePreferencePersistence()
			var owner *core.Scope
			var before settingsview.PreferenceState
			options := []nsgotest.Option{testDesktopEnvironment(), nsgotest.Storage(map[string]string{"appearance": "light"})}
			if taken {
				options = append(options, nsgotest.HotKeyTaken(next))
			}
			app := nsgotest.StartApp(test, func(scope *core.Scope) {
				owner = scope
				host.start(test.Context(), scope)
				var err error
				before, err = settingsview.ReadPreferenceState(scope)
				if err != nil {
					test.Fatal(err)
				}
			}, options...)
			app.PickFiles = func(nsgotest.FilePick) []core.File { return []core.File{{Path: path}} }
			panel := launcherPanel(test, app)
			panel.Press("id:launcher-brand")
			panel.Press("id:app-settings-nav-general")
			panel.Press("id:app-settings-backup-import")
			panel.WaitFor("id:app-settings-backup-dialog", time.Second)
			panel.Type("id:app-settings-backup-passphrase", passphrase)
			panel.Press("id:app-settings-backup-confirm")
			wantStatus := "设置已恢复并应用"
			if taken {
				wantStatus = "备份中的呼出快捷键已被占用，未恢复设置"
			}
			panel.WaitUntil(4*time.Second, func() bool {
				return panel.Find("id:app-settings-backup-status").Text == wantStatus
			})
			postHotkey(test, app, func() {
				current, err := settingsview.ReadPreferenceState(owner)
				if err != nil {
					test.Fatal(err)
				}
				if taken {
					if current.Revision != before.Revision || !maps.Equal(current.Values, before.Values) {
						test.Fatal("unavailable hotkey allowed partial preference restore")
					}
					return
				}
				if !maps.Equal(current.Values, values) || current.Revision == before.Revision {
					test.Fatal("formal backup path did not commit the full candidate")
				}
			})
			if taken {
				if appAppearance(test, app, owner) != core.AppearanceLight {
					test.Fatal("failed application changed appearance")
				}
				return
			}
			waitHotkeyText(test, panel, "当前快捷键：Ctrl+Alt+K")
			if panel.Find("id:app-settings-plugin-recovery-value").Text != "1 分钟" ||
				panel.Find("id:app-settings-auto-paste-value").Text != "5 秒内" ||
				panel.Find("id:app-settings-plugin-update-check").Props.Checked {
				test.Fatal("runtime preference signals retained values from before bulk application")
			}
			if appAppearance(test, app, owner) != core.AppearanceDark {
				test.Fatal("formal backup application did not apply appearance")
			}
		})
	}
}
