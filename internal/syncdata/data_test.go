package syncdata

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestCaptureAndListPreservePortableRecords(t *testing.T) {
	want := Records{
		Commands: []Command{{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}},
		Aliases:  []Alias{{ID: "settings", Alias: "设置", Target: "app-settings", Enabled: true}},
		Secrets:  []Secret{{ID: "github-token", Kind: "token", Value: "secret-value"}},
	}
	snapshot, err := Capture(want, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := List(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %+v, want %+v", got, want)
	}
	encoded := mustMarshalSnapshot(t, snapshot)
	if !bytes.Contains(encoded, []byte("secret-value")) {
		t.Fatal("secret value was omitted from the encryption-boundary snapshot")
	}
	for _, forbidden := range []string{"directory", "permission", "bundle", "private-value"} {
		if bytes.Contains(encoded, []byte(forbidden)) {
			t.Fatalf("portable records contain forbidden field %q", forbidden)
		}
	}
	got.Secrets[0].Value = "changed"
	if string(snapshot[SecretPrefix+"github-token"].Fields["value"]) != `"secret-value"` {
		t.Fatal("List() returned data sharing the snapshot")
	}
}

func TestCaptureRetainsDeletionTombstones(t *testing.T) {
	initial, err := Capture(Records{
		Commands: []Command{{ID: "first", Name: "第一条", Trigger: "one", Action: "one", Enabled: true}},
		Aliases:  []Alias{{ID: "first", Alias: "一", Target: "one", Enabled: true}},
		Secrets:  []Secret{{ID: "first", Kind: "key", Value: "one"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := Capture(Records{}, initial)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{CommandPrefix + "first", AliasPrefix + "first", SecretPrefix + "first"} {
		if !updated[key].Tombstone || len(updated[key].Fields) != 0 {
			t.Fatalf("%s was not retained as an empty tombstone: %+v", key, updated[key])
		}
	}
	reinstalled, err := Capture(Records{Secrets: []Secret{{ID: "first", Kind: "key", Value: "two"}}}, updated)
	if err != nil {
		t.Fatal(err)
	}
	if reinstalled[SecretPrefix+"first"].Tombstone {
		t.Fatal("reinstalled secret retained a tombstone")
	}
	if !updated[SecretPrefix+"first"].Tombstone {
		t.Fatal("Capture mutated the baseline")
	}
}

func TestCaptureRejectsDuplicateAndInvalidRecords(t *testing.T) {
	tests := []struct {
		name    string
		input   Records
		wantErr error
	}{
		{
			name: "duplicate command id",
			input: Records{
				Commands: []Command{
					{ID: "same", Name: "命令", Trigger: "x", Action: "x"},
					{ID: "same", Name: "第二条", Trigger: "y", Action: "y"},
				},
			},
			wantErr: ErrDuplicateID,
		},
		{
			name:    "invalid id",
			input:   Records{Commands: []Command{{ID: "../secret", Name: "命令", Trigger: "x", Action: "x"}}},
			wantErr: ErrInvalidData,
		},
		{
			name:    "invalid secret kind",
			input:   Records{Secrets: []Secret{{ID: "key", Kind: "unknown", Value: "value"}}},
			wantErr: ErrInvalidSecret,
		},
		{
			name:    "empty secret",
			input:   Records{Secrets: []Secret{{ID: "key", Kind: "token"}}},
			wantErr: ErrInvalidSecret,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := Capture(testCase.input, nil)
			if got != nil || !errors.Is(err, testCase.wantErr) {
				t.Fatalf("Capture() = %v, %v; want %v", got, err, testCase.wantErr)
			}
			if strings.Contains(err.Error(), "secret-value") {
				t.Fatal("error exposed secret value")
			}
		})
	}
}

func TestValidateRejectsUnknownFieldsAndRecords(t *testing.T) {
	base, err := Capture(Records{Commands: []Command{{ID: "command", Name: "命令", Trigger: "x", Action: "x"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(syncmerge.Snapshot){
		"unknown record": func(snapshot syncmerge.Snapshot) {
			snapshot["unknown"] = syncmerge.Record{ID: "unknown", Tombstone: true}
		},
		"unknown field": func(snapshot syncmerge.Snapshot) {
			snapshot[CommandPrefix+"command"].Fields["path"] = jsontext.Value(`"private-value"`)
		},
		"wrong field type": func(snapshot syncmerge.Snapshot) {
			snapshot[CommandPrefix+"command"].Fields["enabled"] = jsontext.Value(`"true"`)
		},
		"tombstone fields": func(snapshot syncmerge.Snapshot) {
			record := snapshot[CommandPrefix+"command"]
			record.Tombstone = true
			snapshot[CommandPrefix+"command"] = record
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			candidate := base.Clone()
			mutate(candidate)
			if err := Validate(candidate); !errors.Is(err, ErrInvalidData) {
				t.Fatalf("Validate() = %v, want ErrInvalidData", err)
			}
		})
	}
}

func TestSecretValidationDoesNotExposeValue(t *testing.T) {
	snapshot := syncmerge.Snapshot{
		SecretPrefix + "token": {
			ID: SecretPrefix + "token",
			Fields: map[string]jsontext.Value{
				"kind":  jsontext.Value(`"token"`),
				"value": jsontext.Value(`"private-value"`),
				"extra": jsontext.Value(`"private-value"`),
			},
		},
	}
	err := Validate(snapshot)
	if !errors.Is(err, ErrInvalidData) && !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("Validate() = %v", err)
	}
	if strings.Contains(err.Error(), "private-value") {
		t.Fatal("validation error exposed secret value")
	}
}

func mustMarshalSnapshot(t *testing.T, snapshot syncmerge.Snapshot) []byte {
	t.Helper()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
