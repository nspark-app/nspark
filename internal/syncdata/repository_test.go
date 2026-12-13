package syncdata

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestRepositoryCRUDUsesRevisionCAS(t *testing.T) {
	requireStorePlatform(t)
	store := openTestStore(t, t.TempDir(), testStoreKey(t))
	repository := NewRepository(store)

	command := Command{ID: "open-terminal", Name: "打开终端", Trigger: "term", Action: "wt.exe", Enabled: true}
	state, err := repository.CreateCommand(t.Context(), "", command)
	if err != nil {
		t.Fatal(err)
	}
	if state.Revision == "" || !reflect.DeepEqual(state.Records.Commands, []Command{command}) {
		t.Fatalf("CreateCommand() = %+v", state)
	}

	updated := command
	updated.Name = "终端"
	state, err = repository.UpdateCommand(t.Context(), state.Revision, updated)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := repository.DeleteCommand(t.Context(), "stale", command.ID); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("DeleteCommand(stale) = %v, want ErrStoreConflict", err)
	}
	state, err = repository.DeleteCommand(t.Context(), state.Revision, command.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Records.Commands) != 0 {
		t.Fatalf("DeleteCommand() left commands: %+v", state.Records.Commands)
	}
}

func TestRepositoryRejectsDuplicateAndMissingRecords(t *testing.T) {
	requireStorePlatform(t)
	repository := NewRepository(openTestStore(t, t.TempDir(), testStoreKey(t)))
	command := Command{ID: "first", Name: "第一条", Trigger: "one", Action: "one"}
	state, err := repository.CreateCommand(t.Context(), "", command)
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
				_, err := repository.CreateCommand(t.Context(), state.Revision, command)
				return err
			},
			want: ErrDuplicateID,
		},
		{
			name: "missing alias update",
			call: func() error {
				_, err := repository.UpdateAlias(t.Context(), state.Revision, Alias{
					ID: "missing", Alias: "缺失", Target: "target",
				})
				return err
			},
			want: ErrRecordNotFound,
		},
		{
			name: "missing secret delete",
			call: func() error {
				_, err := repository.DeleteSecret(t.Context(), state.Revision, "missing")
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
	state, err := repository.CreateSecret(t.Context(), "", secret)
	if err != nil {
		t.Fatal(err)
	}

	view, err := repository.View()
	if err != nil {
		t.Fatal(err)
	}
	if view.Revision != state.Revision || !reflect.DeepEqual(view.Secrets, []SecretMetadata{{ID: secret.ID, Kind: secret.Kind}}) {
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
	if _, err := repository.Replace(t.Context(), "", Records{Secrets: []Secret{secret}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Replace(t.Context(), "", Records{}); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("Replace(stale) = %v, want ErrStoreConflict", err)
	}

	if _, err := repository.UpdateSecret(t.Context(), "", Secret{ID: "private", Kind: "token", Value: "new-value"}); !errors.Is(err, ErrStoreConflict) {
		t.Fatalf("UpdateSecret(stale) = %v, want ErrStoreConflict", err)
	}
}
