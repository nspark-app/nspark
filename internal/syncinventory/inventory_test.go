package syncinventory

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestCaptureProjectsOnlyPortableMetadata(test *testing.T) {
	record := testInstalledRecord(test, "dev.example.alpha")
	record.Manifest.Description = "private-description"
	record.Manifest.Entries = []manifest.Entry{{Code: "view", Title: "View", Params: map[string]string{"label": "private-param"}}}
	record.Manifest.Capabilities = []string{"network"}
	record.Source.Name = "private-file.nspp"
	snapshot, err := Capture([]catalog.Record{record}, nil)
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	for _, forbidden := range []string{
		"private-description", "private-param", "private-file.nspp", record.TransactionID, "versions/", "bundle.js", "network",
	} {
		if bytes.Contains(encoded, []byte(forbidden)) {
			test.Fatalf("projection included nonportable data: %s", forbidden)
		}
	}
	plugins, err := List(snapshot)
	if err != nil || !reflect.DeepEqual(plugins, []Plugin{{ID: record.Manifest.ID, Name: "Example", Version: "1.2.3", Enabled: true}}) {
		test.Fatalf("portable list: %+v, %v", plugins, err)
	}
	if len(snapshot[Prefix+record.Manifest.ID].Fields) != 3 {
		test.Fatal("inventory contains fields beyond display name, version and enabled intent")
	}
}

func TestCapturePreservesDeletionAndReinstallation(test *testing.T) {
	first := testInstalledRecord(test, "dev.example.alpha")
	second := testInstalledRecord(test, "dev.example.beta")
	base, err := Capture([]catalog.Record{first, second}, nil)
	if err != nil {
		test.Fatal(err)
	}
	before := base.Clone()
	removed, err := Capture([]catalog.Record{first}, base)
	if err != nil || !removed[Prefix+second.Manifest.ID].Tombstone || !reflect.DeepEqual(base, before) {
		test.Fatalf("removal must retain a tombstone without modifying baseline: %v", err)
	}
	repeated, err := Capture([]catalog.Record{first}, removed)
	if err != nil || !repeated[Prefix+second.Manifest.ID].Tombstone {
		test.Fatalf("old tombstone lost: %v", err)
	}
	reinstalled, err := Capture([]catalog.Record{first, second}, repeated)
	if err != nil || reinstalled[Prefix+second.Manifest.ID].Tombstone {
		test.Fatalf("explicit reinstallation should restore live metadata: %v", err)
	}
}

func TestInventoryDeletionModificationConflict(test *testing.T) {
	record := testInstalledRecord(test, "dev.example.alpha")
	base, err := Capture([]catalog.Record{record}, nil)
	if err != nil {
		test.Fatal(err)
	}
	local, err := Capture(nil, base)
	if err != nil {
		test.Fatal(err)
	}
	record.Enabled = false
	remote, err := Capture([]catalog.Record{record}, base)
	if err != nil {
		test.Fatal(err)
	}
	merged, err := syncmerge.Merge(base, local, remote)
	if err != nil || len(merged.Conflicts) != 1 || !merged.Conflicts[0].Key.Record {
		test.Fatalf("uninstall versus modification must be a record conflict: %v", err)
	}
	if _, err := merged.Resolve(nil); !errors.Is(err, syncmerge.ErrUnresolvedConflict) {
		test.Fatalf("uninstall conflict resolved without a choice: %v", err)
	}
	resolved, err := merged.Resolve(map[syncmerge.ConflictKey]syncmerge.ResolutionChoice{
		merged.Conflicts[0].Key: syncmerge.ChoiceLocal,
	})
	if err != nil || Validate(resolved) != nil || !resolved[Prefix+record.Manifest.ID].Tombstone {
		test.Fatalf("chosen deletion lost tombstone: %v", err)
	}
}

func TestCaptureRejectsDuplicateAndInvalidLocalRecord(test *testing.T) {
	record := testInstalledRecord(test, "dev.example.alpha")
	if snapshot, err := Capture([]catalog.Record{record, record}, nil); snapshot != nil || !errors.Is(err, ErrInvalidInventory) {
		test.Fatalf("duplicate ID silently replaced: %v", err)
	}
	record.Directory = "outside"
	if snapshot, err := Capture([]catalog.Record{record}, nil); snapshot != nil || !errors.Is(err, ErrInvalidInventory) {
		test.Fatalf("invalid local install record accepted: %v", err)
	}
}

func TestInventoryRejectsUnknownAndInvalidMetadata(test *testing.T) {
	base, err := Capture([]catalog.Record{testInstalledRecord(test, "dev.example.alpha")}, nil)
	if err != nil {
		test.Fatal(err)
	}
	key := Prefix + "dev.example.alpha"
	for name, mutate := range map[string]func(syncmerge.Snapshot){
		"authority injection": func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["granted"] = []byte(`["network"]`) },
		"path injection":      func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["directory"] = []byte(`"outside"`) },
		"code injection":      func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["code"] = []byte(`"private-value"`) },
		"missing enabled":     func(snapshot syncmerge.Snapshot) { delete(snapshot[key].Fields, "enabled") },
		"wrong enabled type":  func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["enabled"] = []byte(`"true"`) },
		"short version":       func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["version"] = []byte(`"1.2"`) },
		"invalid semver":      func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["version"] = []byte(`"01.2.3"`) },
		"blank name":          func(snapshot syncmerge.Snapshot) { snapshot[key].Fields["name"] = []byte(`"  "`) },
		"unknown record": func(snapshot syncmerge.Snapshot) {
			snapshot["private-value"] = syncmerge.Record{ID: "private-value", Tombstone: true}
		},
		"reserved ID": func(snapshot syncmerge.Snapshot) {
			snapshot["plugin:con.example"] = syncmerge.Record{ID: "plugin:con.example", Tombstone: true}
		},
		"long ID": func(snapshot syncmerge.Snapshot) {
			id := Prefix + "dev." + strings.Repeat("a", 125)
			snapshot[id] = syncmerge.Record{ID: id, Tombstone: true}
		},
	} {
		test.Run(name, func(subtest *testing.T) {
			snapshot := base.Clone()
			mutate(snapshot)
			if err := Validate(snapshot); !errors.Is(err, ErrInvalidInventory) {
				subtest.Fatalf("Validate: %v", err)
			}
			if plugins, err := List(snapshot); plugins != nil || !errors.Is(err, ErrInvalidInventory) {
				subtest.Fatalf("List returned partially valid data: %v", err)
			}
		})
	}
}

func TestListIsSortedAndDoesNotGrantCapabilities(test *testing.T) {
	alpha := testInstalledRecord(test, "dev.example.alpha")
	beta := testInstalledRecord(test, "dev.example.beta")
	snapshot, err := Capture([]catalog.Record{beta, alpha}, nil)
	if err != nil {
		test.Fatal(err)
	}
	snapshot[Prefix+"dev.example.deleted"] = syncmerge.Record{ID: Prefix + "dev.example.deleted", Tombstone: true}
	list, err := List(snapshot)
	if err != nil || len(list) != 2 || list[0].ID != alpha.Manifest.ID || list[1].ID != beta.Manifest.ID {
		test.Fatalf("sorted list: %+v, %v", list, err)
	}
	list[0].Name = "mutated"
	if string(snapshot[Prefix+alpha.Manifest.ID].Fields["name"]) != `"Example"` {
		test.Fatal("list aliases snapshot")
	}
}

func testInstalledRecord(test *testing.T, id string) catalog.Record {
	test.Helper()
	transaction := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	directory, err := catalog.VersionDirectory(id, "1.2.3", transaction)
	if err != nil {
		test.Fatal(err)
	}
	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion, TransactionID: transaction, Directory: directory, Enabled: true,
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "example.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
			ID: id, Name: "Example", Version: "1.2.3", Entry: "bundle.js", HostAPIVersion: 1,
			Runtime: manifest.Runtime{NSGo: "0.5.0"},
		},
	}
}
