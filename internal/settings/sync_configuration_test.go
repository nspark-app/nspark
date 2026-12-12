package settings

import (
	"bytes"
	"errors"
	"maps"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

func TestSyncConfigurationCapturesPreferencesAndPortableInventory(test *testing.T) {
	app, scope := startBackupApp(test, map[string]string{appearanceStorageKey: "dark", "secret": "private-value"})
	record := configurationTestRecord(test)
	var snapshot syncmerge.Snapshot
	var captureErr error
	app.Post(func() { snapshot, captureErr = CaptureSyncConfiguration(scope, []catalog.Record{record}, nil, nil) })
	app.Settle()
	if captureErr != nil {
		test.Fatal(captureErr)
	}
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := codec.Encode(snapshot)
	if err != nil || codec.Version() != 2 || bytes.Contains(encoded, []byte("private-value")) {
		test.Fatalf("Encode: %v", err)
	}
	decoded, err := codec.Decode(encoded)
	if err != nil {
		test.Fatal(err)
	}
	values, err := codec.Values(decoded)
	if err != nil || !maps.Equal(values, map[string]string{appearanceStorageKey: "dark"}) {
		test.Fatalf("Values: %v", err)
	}
	plugins, err := codec.Plugins(decoded)
	if err != nil || len(plugins) != 1 || plugins[0].ID != record.Manifest.ID || plugins[0].Enabled != record.Enabled {
		test.Fatalf("Plugins: %+v, %v", plugins, err)
	}
	checkpoint, err := codec.InventoryCheckpoint(decoded, []catalog.Record{record})
	if err != nil {
		test.Fatal(err)
	}
	app.Post(func() { snapshot, captureErr = CaptureSyncConfiguration(scope, nil, decoded, checkpoint) })
	app.Settle()
	if captureErr != nil || !snapshot[syncinventory.Prefix+record.Manifest.ID].Tombstone {
		test.Fatalf("uninstall did not preserve deletion record: %v", captureErr)
	}
	if _, err := codec.Encode(snapshot); err != nil {
		test.Fatal(err)
	}
}

func TestSyncConfigurationRejectsAuthorityAndVersionMismatches(test *testing.T) {
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	preferences, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := preferences.Snapshot(nil)
	if err != nil {
		test.Fatal(err)
	}
	old, err := preferences.Encode(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	if decoded, err := codec.Decode(old); decoded != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
		test.Fatalf("v1 was silently reinterpreted as v2: %v", err)
	}
	inventory, err := syncinventory.Capture([]catalog.Record{configurationTestRecord(test)}, nil)
	if err != nil {
		test.Fatal(err)
	}
	for key, record := range inventory {
		snapshot[key] = record
	}
	for name, mutate := range map[string]func(syncmerge.Snapshot){
		"extra authority": func(snapshot syncmerge.Snapshot) {
			snapshot["plugin:dev.example.sync"].Fields["grants"] = []byte(`["network"]`)
		},
		"bad hotkey": func(snapshot syncmerge.Snapshot) {
			snapshot[syncPreferencesRecordID].Fields[hotkeyStorageKey] = []byte(`"ctrl+ctrl+k"`)
		},
		"unknown record": func(snapshot syncmerge.Snapshot) {
			snapshot["secrets"] = syncmerge.Record{ID: "secrets", Tombstone: true}
		},
		"invalid plugin version": func(snapshot syncmerge.Snapshot) {
			snapshot["plugin:dev.example.sync"].Fields["version"] = []byte(`"01.2.3"`)
		},
	} {
		test.Run(name, func(subtest *testing.T) {
			candidate := snapshot.Clone()
			mutate(candidate)
			if data, err := codec.Encode(candidate); data != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
				subtest.Fatalf("Encode: %v", err)
			}
		})
	}
}

func configurationTestRecord(test *testing.T) catalog.Record {
	test.Helper()
	id := "dev.example.sync"
	transaction := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	directory, err := catalog.VersionDirectory(id, "1.2.3", transaction)
	if err != nil {
		test.Fatal(err)
	}
	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion, TransactionID: transaction, Directory: directory, Enabled: true,
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "sync.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
			ID: id, Name: "Sync example", Version: "1.2.3", Entry: "bundle.js", HostAPIVersion: 1,
			Runtime: manifest.Runtime{NSGo: "0.5.0"},
		},
	}
}
