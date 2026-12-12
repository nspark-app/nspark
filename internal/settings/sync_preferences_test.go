package settings

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

func TestSyncPreferencesRoundTrip(test *testing.T) {
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	values := map[string]string{
		appearanceStorageKey: "dark", windowMaterialStorageKey: "mica", hotkeyStorageKey: "Alt+Space",
		pluginRecoveryStorageKey: "300", autoPasteStorageKey: "3", pluginUpdateCheckStorageKey: "0",
	}
	snapshot, err := codec.Snapshot(values)
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := codec.Encode(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	decoded, err := codec.Decode(encoded)
	if err != nil {
		test.Fatal(err)
	}
	actual, err := codec.Values(decoded)
	if err != nil || !maps.Equal(actual, values) || codec.Version() != 1 {
		test.Fatalf("preference round trip: %v", err)
	}
	actual[appearanceStorageKey] = "light"
	repeated, err := codec.Values(decoded)
	if err != nil || repeated[appearanceStorageKey] != "dark" {
		test.Fatalf("returned values alias snapshot: %v", err)
	}
}

func TestSyncPreferencesRejectsUnsupportedData(test *testing.T) {
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	for name, values := range map[string]map[string]string{
		"telemetry": {telemetryStorageKey: "1"}, "secret": {"token": "private-value"},
		"unknown theme": {appearanceStorageKey: "future-theme"}, "unknown material": {windowMaterialStorageKey: "glass"},
		"invalid hotkey": {hotkeyStorageKey: "ctrl+ctrl+k"}, "bare key": {hotkeyStorageKey: "k"},
		"invalid recovery": {pluginRecoveryStorageKey: "999"}, "invalid autopaste": {autoPasteStorageKey: "999"},
		"invalid update": {pluginUpdateCheckStorageKey: "true"},
	} {
		test.Run(name, func(subtest *testing.T) {
			snapshot, err := codec.Snapshot(values)
			if snapshot != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
				subtest.Fatalf("Snapshot: %v", err)
			}
			fields := make(map[string]jsontext.Value, len(values))
			for key, value := range values {
				encoded, err := json.Marshal(value)
				if err != nil {
					subtest.Fatal(err)
				}
				fields[key] = encoded
			}
			encoded, err := json.Marshal(map[string]any{
				"format": syncpayload.Format, "version": 1,
				"records": map[string]any{syncPreferencesRecordID: map[string]any{"tombstone": false, "fields": fields}},
			})
			if err != nil {
				subtest.Fatal(err)
			}
			decoded, err := codec.Decode(encoded)
			if decoded != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
				subtest.Fatalf("Decode: %v", err)
			}
		})
	}
	for name, snapshot := range map[string]syncmerge.Snapshot{
		"no preferences":      {},
		"deleted preferences": {syncPreferencesRecordID: {ID: syncPreferencesRecordID, Tombstone: true}},
		"plugin code":         {"plugin": {ID: "plugin", Fields: map[string]jsontext.Value{"code": []byte(`"private-value"`)}}},
	} {
		test.Run(name, func(subtest *testing.T) {
			data, err := codec.Encode(snapshot)
			if data != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
				subtest.Fatalf("Encode: %v", err)
			}
		})
	}
}

func TestSyncPreferencesCapturesOnlyApprovedKeys(test *testing.T) {
	seed := map[string]string{
		appearanceStorageKey: "dark", hotkeyStorageKey: "Alt+Space", telemetryStorageKey: "0",
		"private.secret": "private-value", "clipboard.text": "private-value", "sync.credential": "private-value",
	}
	app, scope := startBackupApp(test, seed)
	var snapshot syncmerge.Snapshot
	var captureErr error
	app.Post(func() { snapshot, captureErr = CaptureSyncPreferences(scope) })
	app.Settle()
	if captureErr != nil {
		test.Fatal(captureErr)
	}
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	values, err := codec.Values(snapshot)
	if err != nil || !maps.Equal(values, map[string]string{appearanceStorageKey: "dark", hotkeyStorageKey: "Alt+Space"}) {
		test.Fatalf("unexpected captured keys: %v", err)
	}
	for key, original := range seed {
		var actual string
		app.Post(func() { actual, _ = scope.Storage().GetItem(key) })
		app.Settle()
		if actual != original {
			test.Fatal("capture modified local settings")
		}
	}
}

func TestSyncPreferencesMissingFieldsMeanDefaults(test *testing.T) {
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Snapshot(map[string]string{})
	if err != nil {
		test.Fatal(err)
	}
	values, err := codec.Values(snapshot)
	if err != nil || values == nil || len(values) != 0 {
		test.Fatalf("default snapshot: %v", err)
	}
}
