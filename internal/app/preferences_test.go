//go:build windows

package app

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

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
