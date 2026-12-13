package syncinventory

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"reflect"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestCheckpointKeepsUninstalledAndUnappliedIntent(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	uninstalled := testInstalledRecord(test, "dev.example.remote")
	baseline, err := Capture([]catalog.Record{installed, uninstalled}, nil)
	if err != nil {
		test.Fatal(err)
	}
	key := Prefix + installed.Manifest.ID
	baseline[key].Fields["version"] = []byte(`"2.0.0"`)
	baseline[key].Fields["enabled"] = []byte(`false`)
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	data, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	reopened, err := DecodeCheckpoint(data)
	if err != nil {
		test.Fatal(err)
	}
	for _, candidate := range []*Checkpoint{checkpoint, reopened} {
		captured, err := candidate.Capture([]catalog.Record{installed}, baseline)
		if err != nil || !reflect.DeepEqual(captured, baseline) {
			test.Fatalf("unchanged installation overwrote intent: %v, %v", captured, err)
		}
		captured[key].Fields["name"][0] = '!'
		again, err := candidate.Capture([]catalog.Record{installed}, baseline)
		if err != nil || !reflect.DeepEqual(again, baseline) {
			test.Fatal("returned snapshot aliases checkpoint")
		}
	}
	baseline[key].Fields["name"] = []byte(`"mutated input"`)
	if _, err := checkpoint.Capture([]catalog.Record{installed}, baseline); !errors.Is(err, ErrCheckpointBase) {
		test.Fatal("checkpoint retained caller baseline")
	}
}

func TestCheckpointRoundTripsCustomDataRevision(test *testing.T) {
	t := test
	const revision = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	checkpoint, err := NewCheckpointWithDataRevision(nil, nil, revision)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := DecodeCheckpoint(encoded)
	if err != nil || reopened.DataRevision() != revision {
		t.Fatalf("data revision = %q, %v", reopened.DataRevision(), err)
	}
	if _, err := NewCheckpointWithDataRevision(nil, nil, "invalid"); !errors.Is(err, ErrInvalidCheckpoint) {
		t.Fatal("invalid data revision was accepted")
	}
}

func TestCheckpointProjectsOnlyChangesSinceObservation(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name       string
		remove     bool
		reinstall  bool
		changeFlag bool
		deleted    bool
	}{
		{name: "enabled change", changeFlag: true},
		{name: "uninstall", remove: true},
		{name: "same version reinstall", reinstall: true},
		{name: "deletion not applied", deleted: true},
		{name: "reinstall after deletion", deleted: true, reinstall: true},
		{name: "new modification after deletion", deleted: true, changeFlag: true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			installed := testInstalledRecord(test, "dev.example.local")
			key := Prefix + installed.Manifest.ID
			baseline, err := Capture([]catalog.Record{installed}, nil)
			if err != nil {
				test.Fatal(err)
			}
			baseline[key].Fields["version"] = []byte(`"2.0.0"`)
			baseline[key].Fields["name"] = []byte(`"Remote name"`)
			if testCase.deleted {
				baseline[key] = syncmerge.Record{ID: key, Tombstone: true}
			}
			checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
			if err != nil {
				test.Fatal(err)
			}
			if testCase.changeFlag {
				installed.Enabled = false
			}
			if testCase.reinstall {
				installed.TransactionID = "BCDEFGHIJKLMNOPQRSTUVWXYZA"
				installed.Directory, err = catalog.VersionDirectory(
					installed.Manifest.ID, installed.Manifest.Version, installed.TransactionID,
				)
				if err != nil {
					test.Fatal(err)
				}
			}
			records := []catalog.Record{installed}
			if testCase.remove {
				records = nil
			}
			captured, err := checkpoint.Capture(records, baseline)
			if err != nil {
				test.Fatal(err)
			}
			wantDeleted := testCase.remove || testCase.deleted && !testCase.reinstall && !testCase.changeFlag
			if wantDeleted {
				if !captured[key].Tombstone || len(captured[key].Fields) != 0 {
					test.Fatal("deletion resurrected by unchanged local installation")
				}
				return
			}
			plugins, err := List(captured)
			if err != nil || len(plugins) != 1 {
				test.Fatal(err)
			}
			wantVersion, wantName := "2.0.0", "Remote name"
			if testCase.reinstall || testCase.deleted {
				wantVersion, wantName = installed.Manifest.Version, installed.Manifest.Name
			}
			if plugins[0].Version != wantVersion || plugins[0].Name != wantName || plugins[0].Enabled != installed.Enabled {
				test.Fatalf("local delta did not preserve other intent fields: %+v", plugins[0])
			}
		})
	}
}

func TestCheckpointNewInstallationAndLaterRemoval(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.remote")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := NewCheckpoint(baseline, nil)
	if err != nil {
		test.Fatal(err)
	}
	installed.Enabled = false
	captured, err := checkpoint.Capture([]catalog.Record{installed}, baseline)
	if err != nil || string(captured[Prefix+installed.Manifest.ID].Fields["enabled"]) != "false" {
		test.Fatal("explicit installation did not change intent")
	}
	accepted, err := NewCheckpoint(captured, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	deleted, err := accepted.Capture(nil, captured)
	if err != nil || !deleted[Prefix+installed.Manifest.ID].Tombstone {
		test.Fatal("later local uninstall lost tombstone")
	}
}

func TestCheckpointKeepsNewRemoteConflictsUnresolved(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	local, err := checkpoint.Capture(nil, baseline)
	if err != nil {
		test.Fatal(err)
	}
	remote := baseline.Clone()
	remote[Prefix+installed.Manifest.ID].Fields["enabled"] = []byte(`false`)
	merged, err := syncmerge.Merge(baseline, local, remote)
	if err != nil || len(merged.Conflicts) != 1 || !merged.Conflicts[0].Key.Record {
		test.Fatalf("new concurrent deletion/modification was not a conflict: %+v, %v", merged.Conflicts, err)
	}
	if _, err := merged.Resolve(nil); !errors.Is(err, syncmerge.ErrUnresolvedConflict) {
		test.Fatal("checkpoint silently resolved a new remote conflict")
	}
}

func TestCheckpointRejectsInvalidOrMismatchedInputs(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	for _, invalid := range []*Checkpoint{nil, {}} {
		if result, err := invalid.Capture(nil, baseline); result != nil || !errors.Is(err, ErrInvalidCheckpoint) {
			test.Fatal("missing checkpoint accepted")
		}
		if data, err := EncodeCheckpoint(invalid); data != nil || !errors.Is(err, ErrInvalidCheckpoint) {
			test.Fatal("invalid checkpoint encoded")
		}
	}
	if _, err := NewCheckpoint(nil, []catalog.Record{installed}); !errors.Is(err, ErrInvalidCheckpoint) {
		test.Fatal("intent omitting an observed installation accepted")
	}
	if _, err := NewCheckpoint(baseline, []catalog.Record{installed, installed}); !errors.Is(err, ErrInvalidCheckpoint) {
		test.Fatal("duplicate local installation accepted")
	}
	if _, err := checkpoint.Capture(nil, nil); !errors.Is(err, ErrCheckpointBase) {
		test.Fatal("different baseline accepted")
	}
	installed.Directory = "outside"
	if result, err := checkpoint.Capture([]catalog.Record{installed}, baseline); result != nil || err == nil {
		test.Fatal("invalid local observation treated as uninstalled")
	}
}

func TestCheckpointLocalFormatCannotBeUploadedAsInventory(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	data, err := EncodeCheckpoint(checkpoint)
	if err != nil || !bytes.Contains(data, []byte(installed.TransactionID)) {
		test.Fatal("local checkpoint lost reinstall identity")
	}
	codec, err := inventoryCodec()
	if err != nil {
		test.Fatal(err)
	}
	if _, err := codec.Decode(data); err == nil {
		test.Fatal("local checkpoint accepted as remote payload")
	}
	projected, err := checkpoint.Capture([]catalog.Record{installed}, baseline)
	if err != nil {
		test.Fatal(err)
	}
	portable, err := codec.Encode(projected)
	if err != nil || bytes.Contains(portable, []byte(installed.TransactionID)) {
		test.Fatal("installation identity leaked into sync payload")
	}
	for _, forbidden := range []string{installed.Directory, installed.Source.Name, installed.Manifest.Entry} {
		if bytes.Contains(data, []byte(forbidden)) {
			test.Fatal("checkpoint contains install paths or package entries")
		}
	}
}

func TestCheckpointRejectsCorruptLocalDocuments(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	valid, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	codec, err := inventoryCodec()
	if err != nil {
		test.Fatal(err)
	}
	key := Prefix + installed.Manifest.ID
	tombstone, err := codec.Encode(syncmerge.Snapshot{key: {ID: key, Tombstone: true}})
	if err != nil {
		test.Fatal(err)
	}
	for name, mutate := range map[string]func(*checkpointDocument){
		"wrong version":       func(document *checkpointDocument) { document.Version = 2 },
		"wrong format":        func(document *checkpointDocument) { document.Format = "remote" },
		"missing transaction": func(document *checkpointDocument) { clear(document.Transactions) },
		"extra transaction": func(document *checkpointDocument) {
			document.Transactions[Prefix+"dev.example.extra"] = installed.TransactionID
		},
		"different transaction key": func(document *checkpointDocument) {
			clear(document.Transactions)
			document.Transactions[Prefix+"dev.example.extra"] = installed.TransactionID
		},
		"invalid transaction": func(document *checkpointDocument) {
			document.Transactions[Prefix+installed.Manifest.ID] = "invalid"
		},
		"missing intent": func(document *checkpointDocument) {
			document.Intent = []byte(`{"format":"nspark.sync.payload","version":2,"records":{}}`)
		},
		"observed tombstone": func(document *checkpointDocument) {
			document.Observed = tombstone
		},
	} {
		test.Run(name, func(test *testing.T) {
			var document checkpointDocument
			if err := json.Unmarshal(valid, &document); err != nil {
				test.Fatal(err)
			}
			mutate(&document)
			data, err := json.Marshal(document)
			if err != nil {
				test.Fatal(err)
			}
			if parsed, err := DecodeCheckpoint(data); parsed != nil || !errors.Is(err, ErrInvalidCheckpoint) {
				test.Fatal("corrupt checkpoint accepted")
			}
		})
	}
	for name, data := range map[string][]byte{
		"empty":       nil,
		"oversized":   bytes.Repeat([]byte(" "), MaxCheckpointBytes+1),
		"truncated":   valid[:len(valid)-1],
		"unknown key": bytes.Replace(valid, []byte(`"format":`), []byte(`"unknown":true,"format":`), 1),
		"duplicate":   bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
	} {
		test.Run(name, func(test *testing.T) {
			if parsed, err := DecodeCheckpoint(data); parsed != nil || !errors.Is(err, ErrInvalidCheckpoint) {
				test.Fatal("malformed checkpoint accepted")
			}
		})
	}
}

func TestCheckpointJSONSpellingDoesNotCreateLocalEdits(test *testing.T) {
	test.Parallel()
	installed := testInstalledRecord(test, "dev.example.local")
	baseline, err := Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	key := Prefix + installed.Manifest.ID
	baseline[key].Fields["name"] = []byte(`"Remote name"`)
	checkpoint, err := NewCheckpoint(baseline, []catalog.Record{installed})
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	encoded = bytes.ReplaceAll(encoded, []byte(`"Example"`), []byte(`"\u0045xample"`))
	reopened, err := DecodeCheckpoint(encoded)
	if err != nil {
		test.Fatal(err)
	}
	baseline[key].Fields["name"] = []byte(` "\u0052emote name" `)
	captured, err := reopened.Capture([]catalog.Record{installed}, baseline)
	if err != nil || string(captured[key].Fields["name"]) != `"Remote name"` {
		test.Fatalf("JSON spelling created a local name change: %v, %v", captured, err)
	}
}

func FuzzDecodeCheckpoint(test *testing.F) {
	checkpoint, err := NewCheckpoint(nil, nil)
	if err != nil {
		test.Fatal(err)
	}
	data, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	test.Add(data)
	test.Add([]byte(`{}`))
	test.Fuzz(func(test *testing.T, data []byte) {
		checkpoint, err := DecodeCheckpoint(data)
		if err != nil {
			return
		}
		encoded, err := EncodeCheckpoint(checkpoint)
		if err != nil {
			test.Fatal(err)
		}
		roundTrip, err := DecodeCheckpoint(encoded)
		if err != nil || !reflect.DeepEqual(checkpoint, roundTrip) {
			test.Fatal("accepted checkpoint cannot round trip")
		}
	})
}
