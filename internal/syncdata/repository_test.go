package syncdata

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNewIDReturnsValidUniqueIdentifiers(t *testing.T) {
	seen := make(map[string]struct{}, 32)
	for range 32 {
		id := NewID()
		if !validRecordID(CommandPrefix + id) {
			t.Fatalf("NewID() = %q, which is not a valid record identifier", id)
		}
		if _, exists := seen[id]; exists {
			t.Fatalf("NewID() returned duplicate identifier %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestRepositoryCRUDUsesRevisionCAS(t *testing.T) {
	requireStorePlatform(t)
	store := openTestStore(t, t.TempDir(), testStoreKey(t))
	repository := NewRepository(store)

	command := Command{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}
	revision, err := repository.CreateCommand(t.Context(), "", command)
	if err != nil {
		t.Fatal(err)
	}
	if revision == "" {
		t.Fatal("CreateCommand() returned an empty revision")
	}

	updated := command
	updated.Name = "终端"
	revision, err = repository.UpdateCommand(t.Context(), revision, updated)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.DeleteCommand(t.Context(), "stale", command.ID); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("DeleteCommand(stale) = %v, want ErrStoreConflict", err)
	}
	revision, err = repository.DeleteCommand(t.Context(), revision, command.ID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := repository.Snapshot()
	if err != nil || len(state.Records.Commands) != 0 {
		t.Fatalf("DeleteCommand() left commands: %+v, %v", state.Records.Commands, err)
	}
}

func TestRepositoryRejectsDuplicateAndMissingRecords(t *testing.T) {
	requireStorePlatform(t)
	repository := NewRepository(openTestStore(t, t.TempDir(), testStoreKey(t)))
	command := Command{ID: "first", Name: "第一条", Trigger: "one", Action: "one"}
	revision, err := repository.CreateCommand(t.Context(), "", command)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		call func() error
		want error
	}{
		{
			name: "duplicate command",
			call: func() error {
				_, err := repository.CreateCommand(t.Context(), revision, command)
				return err
			},
			want: ErrDuplicateID,
		},
		{
			name: "missing alias update",
			call: func() error {
				_, err := repository.UpdateAlias(t.Context(), revision, Alias{
					ID: "missing", Alias: "缺失", Target: "target",
				})
				return err
			},
			want: ErrRecordNotFound,
		},
		{
			name: "missing secret delete",
			call: func() error {
				_, err := repository.DeleteSecret(t.Context(), revision, "missing")
				return err
			},
			want: ErrRecordNotFound,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if err := testCase.call(); !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestRepositoryViewHidesSecretValues(t *testing.T) {
	requireStorePlatform(t)
	repository := NewRepository(openTestStore(t, t.TempDir(), testStoreKey(t)))
	secret := Secret{ID: "api-token", Kind: "token", Value: "private-value"}
	revision, err := repository.CreateSecret(t.Context(), "", secret)
	if err != nil {
		t.Fatal(err)
	}

	view, err := repository.View()
	if err != nil {
		t.Fatal(err)
	}
	if view.Revision != revision || !reflect.DeepEqual(view.Secrets, []SecretMetadata{{ID: secret.ID, Kind: secret.Kind}}) {
		t.Fatalf("View() = %+v", view)
	}
	if strings.Contains(strings.Join([]string{view.Secrets[0].ID, view.Secrets[0].Kind}, " "), secret.Value) {
		t.Fatal("View() exposed secret value")
	}

	got, err := repository.Secret(secret.ID)
	if err != nil || !reflect.DeepEqual(got, secret) {
		t.Fatalf("Secret() = %+v, %v; want %+v", got, err, secret)
	}
}

func TestRepositoryValidatesReplacementAndContext(t *testing.T) {
	requireStorePlatform(t)
	repository := NewRepository(openTestStore(t, t.TempDir(), testStoreKey(t)))
	if _, err := repository.Replace(nil, "", Records{}); !errors.Is(err, ErrInvalidContext) {
		t.Fatalf("Replace(nil) = %v, want ErrInvalidContext", err)
	}

	secret := Secret{ID: "private", Kind: "token", Value: "private-value"}
	revision, err := repository.Replace(t.Context(), "", Records{Secrets: []Secret{secret}})
	if err != nil {
		t.Fatal(err)
	}
	if revision == "" {
		t.Fatal("Replace() returned an empty revision")
	}
	if _, err := repository.Replace(t.Context(), "", Records{}); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("Replace(stale) = %v, want ErrStoreConflict", err)
	}

	if _, err := repository.UpdateSecret(t.Context(), "", Secret{ID: "private", Kind: "token", Value: "new-value"}); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("UpdateSecret(stale) = %v, want ErrStoreConflict", err)
	}
}
