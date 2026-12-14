//go:build windows

package syncjournal

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
)

func confirmedCheckpointStore(test *testing.T, directory string) (*Store, State) {
	test.Helper()
	store := openTestStore(test, directory)
	staged, err := store.Stage(test.Context(), "", testPending(test))
	if err != nil {
		test.Fatal(err)
	}
	confirmed, err := store.Confirm(test.Context(), staged.Revision, "v1")
	if err != nil {
		test.Fatal(err)
	}
	return store, confirmed
}

func TestStorePairedCheckpointPersistsAndCannotBeDropped(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store, confirmed := confirmedCheckpointStore(test, directory)
	checkpoint := testEnvelope(test, "generation-1")
	want := checkpoint.Clone()
	completed, err := store.CompleteWithCheckpoint(test.Context(), confirmed.Revision, checkpoint)
	if err != nil || !bytes.Equal(completed.Checkpoint, want) || completed.Pending != nil {
		test.Fatalf("paired completion = %+v, %v", completed, err)
	}
	clear(checkpoint)
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	reopened := openTestStore(test, directory)
	if reopened.Profile() != testProfile {
		test.Fatal("reopen lost fixed profile")
	}
	requireState(test, reopened, completed)
	next := testPending(test)
	next.RequireAbsent, next.ExpectedVersion = false, "v1"
	staged, err := reopened.Stage(test.Context(), completed.Revision, next)
	if err != nil || !bytes.Equal(staged.Checkpoint, want) {
		test.Fatal("staging next candidate discarded previous checkpoint")
	}
	confirmed, err = reopened.Confirm(test.Context(), staged.Revision, "v2")
	if err != nil {
		test.Fatal(err)
	}
	if _, err := reopened.Complete(test.Context(), confirmed.Revision); !errors.Is(err, ErrCheckpointRequired) {
		test.Fatal("legacy completion dropped paired metadata")
	}
	requireState(test, reopened, confirmed)
}

func TestStoreRekeyAppliedReplacesBothEncryptedArtifacts(test *testing.T) {
	directory := test.TempDir()
	store, confirmed := confirmedCheckpointStore(test, directory)
	original := testEnvelope(test, "generation-1")
	baseline := bytes.Replace(original, []byte("Aw=="), []byte("BA=="), 1)
	checkpoint := bytes.Replace(original, []byte("Aw=="), []byte("BQ=="), 1)
	if _, err := store.RekeyApplied(test.Context(), confirmed.Revision, baseline, checkpoint); !errors.Is(err, ErrPending) {
		test.Fatalf("换钥覆盖了待确认的同步记录: %v", err)
	}
	completed, err := store.CompleteWithCheckpoint(test.Context(), confirmed.Revision, testEnvelope(test, "generation-1"))
	if err != nil {
		test.Fatal(err)
	}
	other := testEnvelope(test, "generation-2")
	for _, pair := range [][2][]byte{{nil, checkpoint}, {baseline, nil}, {other, other}, {baseline, other}, {baseline, []byte(`{}`)}} {
		if _, err := store.RekeyApplied(test.Context(), completed.Revision, pair[0], pair[1]); err == nil {
			test.Fatal("接受了缺失、跨代次或无效的配对")
		}
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := store.RekeyApplied(ctx, completed.Revision, baseline, checkpoint); !errors.Is(err, context.Canceled) {
		test.Fatalf("取消后仍然换钥: %v", err)
	}
	requireState(test, store, completed)
	rekeyed, err := store.RekeyApplied(test.Context(), completed.Revision, baseline, checkpoint)
	if err != nil || rekeyed.Revision == completed.Revision || !bytes.Equal(rekeyed.Baseline, baseline) || !bytes.Equal(rekeyed.Checkpoint, checkpoint) {
		test.Fatalf("RekeyApplied() = %+v, %v", rekeyed, err)
	}
	if _, err := store.RekeyApplied(test.Context(), completed.Revision, original, original); !errors.Is(err, ErrConflict) {
		test.Fatalf("旧修订号覆盖了新密文: %v", err)
	}
	clear(baseline)
	clear(checkpoint)
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	requireState(test, openTestStore(test, directory), rekeyed)
}

func TestStorePairedCheckpointRejectsInvalidBeforeWriting(test *testing.T) {
	test.Parallel()
	store, confirmed := confirmedCheckpointStore(test, test.TempDir())
	for name, data := range map[string][]byte{
		"missing": nil, "plaintext": []byte(`{"private":"value"}`), "empty object": []byte(`{}`),
		"different generation": testEnvelope(test, "other"),
	} {
		test.Run(name, func(test *testing.T) {
			if _, err := store.CompleteWithCheckpoint(test.Context(), confirmed.Revision, data); err == nil {
				test.Fatal("invalid application checkpoint accepted")
			}
			requireState(test, store, confirmed)
		})
	}
	if _, err := store.CompleteWithCheckpoint(test.Context(), "", testEnvelope(test, "generation-1")); !errors.Is(err, ErrConflict) {
		test.Fatal("stale completion accepted")
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := store.CompleteWithCheckpoint(ctx, confirmed.Revision, testEnvelope(test, "generation-1")); !errors.Is(err, context.Canceled) {
		test.Fatal("canceled completion accepted")
	}
	requireState(test, store, confirmed)
}

func TestStorePairedReplacementFailureNeverMixesGenerations(test *testing.T) {
	test.Parallel()
	for _, replaceFirst := range []bool{false, true} {
		name := "before replacement"
		if replaceFirst {
			name = "after replacement"
		}
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			store, confirmed := confirmedCheckpointStore(test, directory)
			checkpoint := testEnvelope(test, "generation-1")
			store.replace = func(source, target string) error {
				if replaceFirst {
					if err := store.root.Rename(source, target); err != nil {
						test.Fatal(err)
					}
				}
				return errors.New("injected replacement failure")
			}
			if _, err := store.CompleteWithCheckpoint(test.Context(), confirmed.Revision, checkpoint); !errors.Is(err, ErrIO) {
				test.Fatal("injected failure not reported")
			}
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			reopened := openTestStore(test, directory)
			state, err := reopened.Load(test.Context())
			if err != nil {
				test.Fatal(err)
			}
			if replaceFirst {
				if state.Pending != nil || !bytes.Equal(state.Baseline, confirmed.Pending.Candidate) || !bytes.Equal(state.Checkpoint, checkpoint) {
					test.Fatal("replaced file mixed baseline and checkpoint")
				}
			} else if !reflect.DeepEqual(state, confirmed) {
				test.Fatal("failed replacement changed prior state")
			}
		})
	}
}
