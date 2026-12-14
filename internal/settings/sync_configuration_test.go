package settings

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/syncdata"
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
	if err != nil || codec.Version() != 3 || bytes.Contains(encoded, []byte("private-value")) {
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

func TestSyncConfigurationPreviewLocalChanges(test *testing.T) {
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	preferences, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	before, err := preferences.Snapshot(map[string]string{appearanceStorageKey: "dark", pluginUpdateCheckStorageKey: "0"})
	if err != nil {
		test.Fatal(err)
	}
	after, err := preferences.Snapshot(map[string]string{appearanceStorageKey: "light"})
	if err != nil {
		test.Fatal(err)
	}
	local := syncdata.Records{
		Aliases: []syncdata.Alias{{ID: "old", Alias: "旧别名", Target: "app:settings"}},
		Secrets: []syncdata.Secret{{ID: "service", Kind: "token", Value: "old-value"}},
	}
	newData := syncdata.Records{
		Commands: []syncdata.Command{{ID: "clock", Name: "时钟", Trigger: "clock", Action: "open"}},
		Secrets:  []syncdata.Secret{{ID: "service", Kind: "token", Value: "new-value"}},
	}
	candidate, err := BuildSyncConfigurationSnapshotWithData(after, nil, &newData, nil, nil)
	if err != nil {
		test.Fatal(err)
	}
	changes, _, err := codec.Preview(before, local, candidate)
	want := SyncLocalChanges{
		Preferences: []string{appearanceStorageKey, pluginUpdateCheckStorageKey},
		Aliases:     SyncChangeCounts{Removed: 1}, Commands: SyncChangeCounts{Added: 1}, Secrets: SyncChangeCounts{Updated: 1},
	}
	if err != nil || !reflect.DeepEqual(changes, want) {
		test.Fatalf("本机变化与候选不符：%+v，错误 %v", changes, err)
	}
	changes, _, err = codec.Preview(before, local, before)
	if err != nil || !reflect.DeepEqual(changes, SyncLocalChanges{}) {
		test.Fatal("候选没有自定义数据时误报整批删除")
	}
	tombstones, err := syncdata.Capture(local, nil)
	if err != nil {
		test.Fatal(err)
	}
	deleted := before.Clone()
	for key := range tombstones {
		deleted[key] = syncmerge.Record{ID: key, Tombstone: true, Fields: map[string]jsontext.Value{}}
	}
	changes, _, err = codec.Preview(before, local, deleted)
	if err != nil || changes.Aliases.Removed != 1 || changes.Secrets.Removed != 1 {
		test.Fatal("未正确统计只含删除标记的候选")
	}
	changes, _, err = codec.Preview(before, syncdata.Records{}, deleted)
	if err != nil || !reflect.DeepEqual(changes, SyncLocalChanges{}) {
		test.Fatal("已应用的删除标记重复计数")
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
		test.Fatalf("v1 was silently reinterpreted as v3: %v", err)
	}
	oldV2 := []byte(`{"format":"nspark.sync.payload","version":2,"records":{"preferences":{"tombstone":false,"fields":{}}}}`)
	if decoded, err := codec.Decode(oldV2); decoded != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
		test.Fatalf("v2 was silently reinterpreted as v3: %v", err)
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

func TestSyncConfigurationCapturesExplicitCustomDataAndProtectsUnknownSource(test *testing.T) {
	preferences, err := NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	preferenceSnapshot, err := preferences.Snapshot(map[string]string{appearanceStorageKey: "dark"})
	if err != nil {
		test.Fatal(err)
	}
	customData := syncdata.Records{
		Commands: []syncdata.Command{{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}},
		Aliases:  []syncdata.Alias{{ID: "settings", Alias: "设置", Target: "app-settings", Enabled: true}},
		Secrets:  []syncdata.Secret{{ID: "api-token", Kind: "token", Value: "secret-value"}},
	}
	snapshot, err := BuildSyncConfigurationSnapshotWithData(preferenceSnapshot, nil, &customData, nil, nil)
	if err != nil {
		test.Fatal(err)
	}
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := codec.Encode(snapshot)
	if err != nil || !bytes.Contains(encoded, []byte("secret-value")) {
		test.Fatalf("secret missing at the encryption boundary: %v", err)
	}
	decoded, err := codec.Decode(encoded)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := codec.InventoryCheckpoint(snapshot, nil)
	if err != nil {
		test.Fatal(err)
	}
	got, err := codec.CustomData(decoded)
	if err != nil || !reflect.DeepEqual(got, customData) {
		test.Fatalf("CustomData() = %+v, %v", got, err)
	}
	hasCustomData, err := codec.HasCustomData(decoded)
	if err != nil || !hasCustomData {
		test.Fatalf("HasCustomData() = %v, %v", hasCustomData, err)
	}
	hasCustomRecords, err := codec.HasCustomDataRecords(decoded)
	if err != nil || !hasCustomRecords {
		test.Fatalf("HasCustomDataRecords() = %v, %v", hasCustomRecords, err)
	}
	if _, err := BuildSyncConfigurationSnapshot(preferenceSnapshot, nil, snapshot, checkpoint); !errors.Is(err, syncdata.ErrDataUnavailable) {
		test.Fatalf("missing data source should not delete remote records: %v", err)
	}
	empty := syncdata.Records{}
	deleted, err := BuildSyncConfigurationSnapshotWithData(preferenceSnapshot, nil, &empty, snapshot, checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	for key, record := range deleted {
		if strings.HasPrefix(key, syncdata.CommandPrefix) || strings.HasPrefix(key, syncdata.AliasPrefix) || strings.HasPrefix(key, syncdata.SecretPrefix) {
			if !record.Tombstone {
				test.Fatalf("explicit empty local data did not tombstone %s", key)
			}
		}
	}
	mutated := snapshot.Clone()
	mutated[syncdata.SecretPrefix+"api-token"].Fields["kind"] = []byte(`"unsupported"`)
	if data, err := codec.Encode(mutated); data != nil || !errors.Is(err, syncpayload.ErrInvalidPayload) {
		test.Fatalf("unsupported secret kind accepted: %v", err)
	}
	tombstones := snapshot.Clone()
	for key := range tombstones {
		if strings.HasPrefix(key, syncdata.CommandPrefix) || strings.HasPrefix(key, syncdata.AliasPrefix) || strings.HasPrefix(key, syncdata.SecretPrefix) {
			tombstones[key] = syncmerge.Record{ID: key, Fields: map[string]jsontext.Value{}, Tombstone: true}
		}
	}
	hasCustomData, err = codec.HasCustomData(tombstones)
	if err != nil || hasCustomData {
		test.Fatalf("tombstone-only custom data reported as live: %v, %v", hasCustomData, err)
	}
	hasCustomRecords, err = codec.HasCustomDataRecords(tombstones)
	if err != nil || !hasCustomRecords {
		test.Fatalf("tombstone-only custom data was not retained for local commit: %v, %v", hasCustomRecords, err)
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
