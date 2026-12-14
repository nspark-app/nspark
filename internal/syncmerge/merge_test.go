package syncmerge

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"testing"
)

func TestMergeAutoMergesIndependentFields(t *testing.T) {
	base := snapshot(record("settings", map[string]string{"theme": `"system"`, "hotkey": `"Alt+Space"`}, false))
	local := snapshot(record("settings", map[string]string{"theme": `"dark"`, "hotkey": `"Alt+Space"`}, false))
	remote := snapshot(record("settings", map[string]string{"theme": `"system"`, "hotkey": `"Ctrl+K"`}, false))

	result, err := Merge(base, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v", result.Conflicts)
	}
	want := snapshot(record("settings", map[string]string{"theme": `"dark"`, "hotkey": `"Ctrl+K"`}, false))
	if !reflect.DeepEqual(result.AutoMerged, want) {
		t.Fatalf("auto merged = %#v, want %#v", result.AutoMerged, want)
	}
}

func TestMergeConflictingFieldRequiresResolution(t *testing.T) {
	base := snapshot(record("settings", map[string]string{"theme": `"system"`}, false))
	local := snapshot(record("settings", map[string]string{"theme": `"dark"`}, false))
	remote := snapshot(record("settings", map[string]string{"theme": `"light"`}, false))

	result, err := Merge(base, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	key := ConflictKey{RecordID: "settings", Field: "theme"}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Key != key {
		t.Fatalf("conflicts = %+v", result.Conflicts)
	}
	if got := string(result.AutoMerged["settings"].Fields["theme"]); got != `"system"` {
		t.Fatalf("conflict placeholder = %s, want base", got)
	}
	if _, err := result.Resolve(nil); !errors.Is(err, ErrUnresolvedConflict) {
		t.Fatalf("Resolve(nil) = %v, want unresolved conflict", err)
	}
	resolved, err := result.Resolve(map[ConflictKey]ResolutionChoice{key: ChoiceRemote})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(resolved["settings"].Fields["theme"]); got != `"light"` {
		t.Fatalf("resolved field = %s, want remote", got)
	}
}

func TestResolveIgnoresMutatedPublicPreview(t *testing.T) {
	base := snapshot(record("settings", map[string]string{"theme": `"system"`}, false))
	local := snapshot(record("settings", map[string]string{"theme": `"dark"`}, false))
	remote := snapshot(record("settings", map[string]string{"theme": `"light"`}, false))

	result, err := Merge(base, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	key := ConflictKey{RecordID: "settings", Field: "theme"}
	result.Conflicts = nil
	result.AutoMerged["settings"].Fields["theme"] = jsontext.Value(`"modified preview"`)
	if _, err := result.Resolve(nil); !errors.Is(err, ErrUnresolvedConflict) {
		t.Fatalf("Resolve(nil) after public result mutation = %v, want ErrUnresolvedConflict", err)
	}

	resolved, err := result.Resolve(map[ConflictKey]ResolutionChoice{key: ChoiceRemote})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(resolved["settings"].Fields["theme"]); got != `"light"` {
		t.Fatalf("resolved field = %s, want original remote value", got)
	}
}

func TestMergeDeletionConflictAndChoice(t *testing.T) {
	base := snapshot(record("settings", map[string]string{"theme": `"system"`}, false))
	local := snapshot(record("settings", map[string]string{}, false))
	remote := snapshot(record("settings", map[string]string{"theme": `"dark"`}, false))

	result, err := Merge(base, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	key := ConflictKey{RecordID: "settings", Field: "theme"}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Key != key || result.Conflicts[0].Local.Present {
		t.Fatalf("deletion conflict = %+v", result.Conflicts)
	}
	resolved, err := result.Resolve(map[ConflictKey]ResolutionChoice{key: ChoiceLocal})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resolved["settings"].Fields["theme"]; ok {
		t.Fatal("local deletion was not preserved")
	}
}

func TestMergeTombstoneRules(t *testing.T) {
	base := snapshot(record("plugin", map[string]string{"enabled": "true"}, false))
	unchanged := base.Clone()
	deleted := snapshot(record("plugin", nil, true))

	result, err := Merge(base, deleted, unchanged)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Conflicts) != 0 || !result.AutoMerged["plugin"].Tombstone {
		t.Fatalf("one-sided deletion = %+v, conflicts=%+v", result.AutoMerged, result.Conflicts)
	}

	changed := snapshot(record("plugin", map[string]string{"enabled": "false"}, false))
	result, err = Merge(base, deleted, changed)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Conflicts) != 1 || !result.Conflicts[0].Key.Record {
		t.Fatalf("delete/change conflict = %+v", result.Conflicts)
	}
	resolved, err := result.Resolve(map[ConflictKey]ResolutionChoice{
		{RecordID: "plugin", Record: true}: ChoiceRemote,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved["plugin"].Tombstone || string(resolved["plugin"].Fields["enabled"]) != "false" {
		t.Fatalf("remote choice = %+v", resolved["plugin"])
	}

	sameDelete, err := Merge(base, deleted, deleted)
	if err != nil {
		t.Fatal(err)
	}
	if len(sameDelete.Conflicts) != 0 || !sameDelete.AutoMerged["plugin"].Tombstone {
		t.Fatalf("same deletion = %+v, conflicts=%+v", sameDelete.AutoMerged, sameDelete.Conflicts)
	}
}

func TestRecordConflictShowsOnlyChangesOnSurvivingSide(test *testing.T) {
	base := snapshot(record("item", map[string]string{"name": `"原名"`, "enabled": "true", "removed": "1"}, false))
	changed := snapshot(record("item", map[string]string{"name": `"新名"`, "enabled": "true", "added": "2"}, false))
	deleted := snapshot(record("item", nil, true))
	for _, scenario := range []string{"local deletion", "remote deletion", "no baseline"} {
		test.Run(scenario, func(test *testing.T) {
			baseline, local, remote := base, deleted, changed
			want := []string{"added", "name", "removed"}
			choice := ChoiceRemote
			if scenario == "remote deletion" {
				local, remote, choice = changed, deleted, ChoiceLocal
			}
			if scenario == "no baseline" {
				baseline = nil
				want = []string{"added", "enabled", "name"}
			}
			result, err := Merge(baseline, local, remote)
			if err != nil || len(result.Conflicts) != 1 || !result.Conflicts[0].Key.Record {
				test.Fatalf("整条记录应只需一次决议: %v", err)
			}
			conflict := result.Conflicts[0]
			if len(conflict.Changes) != len(want) {
				test.Fatalf("字段变化数量不符: %v", conflict.Changes)
			}
			for index, name := range want {
				change := conflict.Changes[index]
				if change.Field != name || !bytes.Equal(change.Base.Value, baseline["item"].Fields[name]) ||
					!bytes.Equal(change.Local.Value, local["item"].Fields[name]) || !bytes.Equal(change.Remote.Value, remote["item"].Fields[name]) {
					test.Fatalf("字段 %s 的三方差异不符: %+v", name, change)
				}
			}
			if _, err := result.Resolve(nil); !errors.Is(err, ErrUnresolvedConflict) {
				test.Fatal("展示明细后自动选择了冲突结果")
			}
			resolved, err := result.Resolve(map[ConflictKey]ResolutionChoice{conflict.Key: choice})
			if err != nil || !reflect.DeepEqual(resolved, changed) {
				test.Fatalf("未完整保留所选记录: %v", err)
			}
		})
	}
}

func TestMergeRequiresTombstoneForMissingExistingRecord(t *testing.T) {
	base := snapshot(record("settings", map[string]string{"theme": `"system"`}, false))
	_, err := Merge(base, Snapshot{}, base)
	if !errors.Is(err, ErrMissingTombstone) {
		t.Fatalf("missing record = %v, want ErrMissingTombstone", err)
	}
}

func TestMergeRejectsInvalidSnapshots(t *testing.T) {
	cases := []struct {
		name     string
		snapshot Snapshot
		want     error
	}{
		{name: "mismatched ID", snapshot: Snapshot{"settings": {ID: "other"}}, want: ErrInvalidSnapshot},
		{name: "invalid JSON", snapshot: snapshot(record("settings", map[string]string{"theme": "{"}, false)), want: ErrInvalidSnapshot},
		{name: "tombstone fields", snapshot: snapshot(record("settings", map[string]string{"theme": `"dark"`}, true)), want: ErrInvalidSnapshot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(tc.snapshot); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestMergeCanonicalizesJSONWithoutMutatingInputs(t *testing.T) {
	baseValue := jsontext.Value(`{"number":1,"nested":{"b":2,"a":1}}`)
	localValue := jsontext.Value(`{ "nested": { "a": 1, "b": 2 }, "number": 1.0 }`)
	base := Snapshot{"settings": {ID: "settings", Fields: map[string]jsontext.Value{"value": baseValue}}}
	local := Snapshot{"settings": {ID: "settings", Fields: map[string]jsontext.Value{"value": localValue}}}
	remote := base.Clone()
	before := baseValue.Clone()

	result, err := Merge(base, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("canonical merge conflicts = %+v", result.Conflicts)
	}
	if !bytes.Equal(baseValue, before) {
		t.Fatal("Merge mutated the base input")
	}
	if got := string(result.AutoMerged["settings"].Fields["value"]); got != `{"nested":{"a":1,"b":2},"number":1}` {
		t.Fatalf("canonical JSON = %s", got)
	}
}

func record(id string, fields map[string]string, tombstone bool) Record {
	values := make(map[string]jsontext.Value, len(fields))
	for name, value := range fields {
		values[name] = jsontext.Value(value)
	}
	return Record{ID: id, Fields: values, Tombstone: tombstone}
}

func snapshot(record Record) Snapshot {
	return Snapshot{record.ID: record}
}
