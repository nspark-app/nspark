package settings

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestSyncConfigurationKeepsDeferredPluginIntentAfterReload(test *testing.T) {
	app, scope := startBackupApp(test, map[string]string{appearanceStorageKey: "dark"})
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	var baseline syncmerge.Snapshot
	var captureErr error
	app.Post(func() {
		baseline, captureErr = CaptureSyncConfiguration(scope, []catalog.Record{configurationTestRecord(test)}, nil, nil)
	})
	app.Settle()
	if captureErr != nil {
		test.Fatal(captureErr)
	}
	checkpoint, err := codec.InventoryCheckpoint(baseline, nil)
	if err != nil {
		test.Fatal(err)
	}
	data, err := syncinventory.EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	reopened, err := syncinventory.DecodeCheckpoint(data)
	if err != nil {
		test.Fatal(err)
	}
	var captured syncmerge.Snapshot
	app.Post(func() { captured, captureErr = CaptureSyncConfiguration(scope, nil, baseline, reopened) })
	app.Settle()
	if captureErr != nil || !reflect.DeepEqual(captured, baseline) {
		test.Fatalf("remote-only plugin was reported as uninstalled: %v, %v", captured, captureErr)
	}
	if _, err := codec.Encode(captured); err != nil {
		test.Fatal(err)
	}
}

func TestSyncConfigurationCheckpointBindsCustomDataRevision(test *testing.T) {
	t := test
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		t.Fatal(err)
	}
	preferences, err := NewSyncPreferencesCodec()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := preferences.Snapshot(nil)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := codec.InventoryCheckpointWithDataRevision(snapshot, nil, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err != nil {
		t.Fatal(err)
	}
	data, err := syncinventory.EncodeCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := codec.CheckpointDataRevision(snapshot, data)
	clear(data)
	if err != nil || revision != "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		t.Fatalf("checkpoint revision = %q, %v", revision, err)
	}
}

func TestSyncConfigurationRequiresPairedCheckpoint(test *testing.T) {
	app, scope := startBackupApp(test, nil)
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	var baseline syncmerge.Snapshot
	var captureErr error
	app.Post(func() {
		baseline, captureErr = CaptureSyncConfiguration(scope, []catalog.Record{configurationTestRecord(test)}, nil, nil)
	})
	app.Settle()
	if captureErr != nil {
		test.Fatal(captureErr)
	}
	checkpoint, err := codec.InventoryCheckpoint(baseline, nil)
	if err != nil {
		test.Fatal(err)
	}
	changed := baseline.Clone()
	changed[syncinventory.Prefix+configurationTestRecord(test).Manifest.ID].Fields["version"] = []byte(`"2.0.0"`)
	for _, testCase := range []struct {
		name       string
		baseline   syncmerge.Snapshot
		checkpoint *syncinventory.Checkpoint
		want       error
	}{
		{name: "missing checkpoint", baseline: baseline, want: syncinventory.ErrInvalidCheckpoint},
		{name: "missing baseline", checkpoint: checkpoint, want: syncinventory.ErrCheckpointBase},
		{name: "different baseline", baseline: changed, checkpoint: checkpoint, want: syncinventory.ErrCheckpointBase},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			// NSGo 的响应图和 Settle 必须由同一协程驱动。
			app, scope := startBackupApp(test, nil)
			var captured syncmerge.Snapshot
			var captureErr error
			app.Post(func() {
				captured, captureErr = CaptureSyncConfiguration(scope, nil, testCase.baseline, testCase.checkpoint)
			})
			app.Settle()
			if captured != nil || !errors.Is(captureErr, testCase.want) {
				test.Fatalf("mismatched capture = %v, %v", captured, captureErr)
			}
		})
	}
}
