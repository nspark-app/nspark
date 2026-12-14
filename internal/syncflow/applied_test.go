//go:build windows

package syncflow_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

const appliedProfile = "abcdefghijklmnopqrstuvwxyz"

func TestCheckCheckpointSizeIncludesAppliedDocument(test *testing.T) {
	test.Parallel()
	if err := syncflow.CheckCheckpointSize(appliedProfile, []byte(`{"items":[]}`)); err != nil {
		test.Fatal(err)
	}
	oversized := append([]byte(`{"items":"`), bytes.Repeat([]byte("a"), syncproto.MaxPlaintextBytes-64)...)
	oversized = append(oversized, `"}`...)
	for _, checkpoint := range [][]byte{nil, []byte(`[]`), []byte(`{`), oversized} {
		if err := syncflow.CheckCheckpointSize(appliedProfile, checkpoint); !errors.Is(err, syncflow.ErrInvalidCheckpoint) {
			test.Fatalf("长度 %d 的无效检查点未被拒绝: %v", len(checkpoint), err)
		}
	}
}

func pairedClient(test *testing.T, remote syncflow.Remote) (*syncflow.Client, *settings.SyncConfigurationCodec) {
	test.Helper()
	codec, err := settings.NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	client, err := syncflow.New(remote, codec)
	if err != nil {
		test.Fatal(err)
	}
	return client, codec
}

func pairedCheckpoint(test *testing.T, codec *settings.SyncConfigurationCodec, snapshot syncmerge.Snapshot, revisions ...string) []byte {
	test.Helper()
	var revision string
	if len(revisions) > 0 {
		revision = revisions[0]
	}
	checkpoint, err := codec.InventoryCheckpointWithDataRevision(snapshot, nil, revision)
	if err != nil {
		test.Fatal(err)
	}
	encoded, err := syncinventory.EncodeCheckpoint(checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	return encoded
}

func pairedCandidate(test *testing.T, client *syncflow.Client, journal syncflow.Journal) syncflow.CommitResult {
	test.Helper()
	snapshot := preferenceSnapshot(test, map[string]string{"appearance": "dark"})
	const id = "plugin:dev.example.remote"
	snapshot[id] = syncmerge.Record{ID: id, Fields: map[string]jsontext.Value{
		"name": []byte(`"Remote-only plugin"`), "version": []byte(`"1.2.3"`), "enabled": []byte(`true`),
	}}
	plan, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: snapshot,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	return result
}

func TestAppliedCheckpointReopensWithBaselineAndKeepsRemoteOnlyPlugin(test *testing.T) {
	remote := &memoryRemote{}
	client, codec := pairedClient(test, remote)
	directory := test.TempDir()
	store, err := syncjournal.Open(directory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer store.Close()
	initial, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: store})
	if err != nil || initial.Baseline != nil || initial.Checkpoint != nil || remote.reads != 0 {
		test.Fatalf("first applied read = %+v, %v", initial, err)
	}
	committed := pairedCandidate(test, client, store)
	checkpoint := pairedCheckpoint(test, codec, committed.Snapshot, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	completed, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: store, ExpectedRevision: committed.RecoveryRevision, Checkpoint: checkpoint,
	})
	if err != nil || completed.Baseline == nil || !reflect.DeepEqual(completed.Baseline.Snapshot, committed.Snapshot) {
		test.Fatalf("complete applied = %+v, %v", completed, err)
	}
	clear(checkpoint)
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	reopened, err := syncjournal.Open(directory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	reads, writes := remote.reads, remote.writes
	loaded, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: reopened})
	if err != nil || !reflect.DeepEqual(loaded, completed) || remote.reads != reads || remote.writes != writes {
		test.Fatalf("reopen changed paired state or contacted remote: %v", err)
	}
	decoded, err := syncinventory.DecodeCheckpoint(loaded.Checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	inventory := loaded.Baseline.Snapshot.Clone()
	delete(inventory, "preferences")
	projected, err := decoded.Capture(nil, inventory)
	if err != nil || !reflect.DeepEqual(projected, inventory) {
		test.Fatal("reopen reported remote-only plugin as uninstalled")
	}
	data, err := os.ReadFile(filepath.Join(directory, "state.json"))
	if err != nil {
		test.Fatal(err)
	}
	for _, forbidden := range []string{"Remote-only plugin", "dev.example.remote", "nspark.sync.applied", "nspark.sync.inventory.local", testPassphrase} {
		if bytes.Contains(data, []byte(forbidden)) || bytes.Contains(remote.object.Data, []byte(forbidden)) {
			test.Fatal("local metadata or plaintext leaked into journal or remote")
		}
	}
	stale := loaded.JournalRevision
	for _, expected := range []string{"", stale + "A"} {
		if _, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
			Enabled: true, Local: loaded.Baseline.Snapshot, AppliedRevision: expected,
		}, reopened); !errors.Is(err, syncjournal.ErrConflict) {
			test.Fatal("capture from stale baseline reached remote")
		}
	}
	if remote.reads != reads {
		test.Fatal("stale preparation read remote")
	}
	plan, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: loaded.Baseline.Snapshot, AppliedRevision: loaded.JournalRevision,
	}, reopened)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	next, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	if _, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: reopened}); !errors.Is(err, syncflow.ErrRecoveryRequired) {
		test.Fatal("pending candidate presented as applied state")
	}
	report, err := client.InspectRecovery(test.Context(), []byte(testPassphrase), syncflow.RecoveryRequest{Enabled: true, Journal: reopened})
	if err != nil || report.RemoteState != syncflow.RecoveryRemoteCandidate || report.DataRevision != "ABCDEFGHIJKLMNOPQRSTUVWXYZ" {
		test.Fatal("valid paired baseline could not be inspected during recovery")
	}
	if _, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: reopened, ExpectedRevision: next.RecoveryRevision,
		Checkpoint: pairedCheckpoint(test, codec, next.Snapshot),
	}); err != nil {
		test.Fatal(err)
	}
}

func TestAppliedCheckpointRejectsInvalidCompletionWithoutChangingState(test *testing.T) {
	remote := &memoryRemote{}
	client, codec := pairedClient(test, remote)
	journal := newJournal(test)
	committed := pairedCandidate(test, client, journal)
	valid := pairedCheckpoint(test, codec, committed.Snapshot)
	wrongSnapshot := committed.Snapshot.Clone()
	wrongSnapshot["plugin:dev.example.remote"].Fields["enabled"] = []byte(`false`)
	wrong := pairedCheckpoint(test, codec, wrongSnapshot)
	before, err := journal.Load(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	for _, testCase := range []struct {
		name       string
		data       []byte
		passphrase string
		revision   string
		want       error
	}{
		{name: "missing data", revision: committed.RecoveryRevision, passphrase: testPassphrase, want: syncflow.ErrInvalidCheckpoint},
		{name: "invalid domain", data: []byte(`{}`), revision: committed.RecoveryRevision, passphrase: testPassphrase, want: syncflow.ErrInvalidCheckpoint},
		{name: "mismatched intent", data: wrong, revision: committed.RecoveryRevision, passphrase: testPassphrase, want: syncflow.ErrInvalidCheckpoint},
		{name: "oversized", data: bytes.Repeat([]byte(" "), syncproto.MaxPlaintextBytes+1), revision: committed.RecoveryRevision, passphrase: testPassphrase, want: syncflow.ErrInvalidCheckpoint},
		{name: "wrong passphrase", data: valid, revision: committed.RecoveryRevision, passphrase: "wrong-passphrase", want: syncproto.ErrAuthentication},
		{name: "stale revision", data: valid, passphrase: testPassphrase, want: syncjournal.ErrConflict},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			_, err := client.CompleteApplied(test.Context(), []byte(testCase.passphrase), syncflow.CompleteAppliedRequest{
				Enabled: true, Journal: journal, ExpectedRevision: testCase.revision, Checkpoint: testCase.data,
			})
			if !errors.Is(err, testCase.want) {
				test.Fatalf("completion = %v, want %v", err, testCase.want)
			}
			after, err := journal.Load(test.Context())
			if err != nil || !reflect.DeepEqual(before, after) {
				test.Fatal("failed checkpoint validation changed journal")
			}
		})
	}
}

func TestAppliedCheckpointRejectsSubstitutionBeforeNetwork(test *testing.T) {
	remote := &memoryRemote{}
	client, codec := pairedClient(test, remote)
	journal := newJournal(test)
	committed := pairedCandidate(test, client, journal)
	checkpoint := pairedCheckpoint(test, codec, committed.Snapshot)
	if _, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: journal, ExpectedRevision: committed.RecoveryRevision, Checkpoint: checkpoint,
	}); err != nil {
		test.Fatal(err)
	}
	valid, err := journal.Load(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		test.Fatal(err)
	}
	plain, err := cipher.Open(test.Context(), []byte(testPassphrase), valid.Baseline)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain.Data)
	reencrypted, err := cipher.Seal(test.Context(), []byte(testPassphrase), plain)
	if err != nil {
		test.Fatal(err)
	}
	for _, testCase := range []struct {
		name    string
		profile string
		mutate  func(*syncjournal.State)
		want    error
	}{
		{name: "different profile", profile: "bcdefghijklmnopqrstuvwxyza2", want: syncflow.ErrInvalidCheckpoint},
		{name: "missing checkpoint", mutate: func(state *syncjournal.State) { state.Checkpoint = nil }, want: syncflow.ErrInvalidCheckpoint},
		{name: "remote payload as local checkpoint", mutate: func(state *syncjournal.State) { state.Checkpoint = state.Baseline.Clone() }, want: syncflow.ErrInvalidCheckpoint},
		{name: "reencrypted same plaintext", mutate: func(state *syncjournal.State) { state.Baseline = reencrypted }, want: syncflow.ErrInvalidCheckpoint},
		{name: "tampered checkpoint", mutate: func(state *syncjournal.State) {
			envelope, err := syncproto.Decode(state.Checkpoint)
			if err != nil {
				test.Fatal(err)
			}
			sealed, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
			if err != nil {
				test.Fatal(err)
			}
			sealed[len(sealed)-1] ^= 1
			envelope.Ciphertext = base64.StdEncoding.EncodeToString(sealed)
			state.Checkpoint, err = syncproto.Encode(envelope)
			if err != nil {
				test.Fatal(err)
			}
		}, want: syncproto.ErrAuthentication},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			state := valid.Clone()
			if testCase.mutate != nil {
				testCase.mutate(&state)
			}
			view := &appliedJournalView{AppliedJournal: journal, state: &state, profile: testCase.profile}
			reads, writes := remote.reads, remote.writes
			if result, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: view}); !errors.Is(err, testCase.want) || result.Checkpoint != nil || result.Baseline != nil {
				test.Fatalf("invalid applied read = %+v, %v", result, err)
			}
			if plan, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
				Enabled: true, Local: committed.Snapshot, AppliedRevision: state.Revision,
			}, view); !errors.Is(err, testCase.want) || plan != nil {
				test.Fatalf("invalid paired preparation = %v", err)
			}
			if remote.reads != reads || remote.writes != writes {
				test.Fatal("invalid local checkpoint reached remote")
			}
		})
	}
	formatted := valid.Clone()
	if err := formatted.Baseline.Indent(); err != nil {
		test.Fatal(err)
	}
	view := &appliedJournalView{AppliedJournal: journal, state: &formatted}
	if _, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: view}); err != nil {
		test.Fatal("JSON whitespace incorrectly broke authenticated envelope binding")
	}
}

func TestAppliedFinalWriteFailureRequiresReload(test *testing.T) {
	for _, scenario := range []string{"before write", "after write", "different baseline", "different checkpoint", "old revision", "read error"} {
		test.Run(scenario, func(test *testing.T) {
			remote := &memoryRemote{}
			client, codec := pairedClient(test, remote)
			journal := newJournal(test)
			committed := pairedCandidate(test, client, journal)
			view := &appliedJournalView{AppliedJournal: journal, completeError: true, replaceFirst: scenario != "before write"}
			view.onReload = func(state *syncjournal.State) error {
				switch scenario {
				case "different baseline":
					state.Baseline = nil
				case "different checkpoint":
					state.Checkpoint = nil
				case "old revision":
					state.Revision = committed.RecoveryRevision
				case "read error":
					return syncjournal.ErrIO
				}
				return nil
			}
			checkpoint := pairedCheckpoint(test, codec, committed.Snapshot)
			result, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
				Enabled: true, Journal: view, ExpectedRevision: committed.RecoveryRevision,
				Checkpoint: checkpoint,
			})
			if remote.writes != 1 || view.loads != 2 {
				test.Fatalf("预期只复查一次本机日志，实际读取 %d 次，远端写入 %d 次", view.loads, remote.writes)
			}
			state, loadErr := journal.Load(test.Context())
			if loadErr != nil {
				test.Fatal(loadErr)
			}
			if scenario == "after write" {
				if err != nil || result.Baseline == nil || result.JournalRevision != state.Revision ||
					!reflect.DeepEqual(result.Baseline.Snapshot, committed.Snapshot) || !bytes.Equal(result.Checkpoint, checkpoint) {
					test.Fatalf("已落盘的完整配对未被识别: %v", err)
				}
			} else if !errors.Is(err, syncflow.ErrRecoveryRequired) || !errors.Is(err, syncjournal.ErrIO) || result.Baseline != nil {
				test.Fatalf("未核实的写入结果被误判: %v", err)
			}
			if view.replaceFirst {
				if state.Pending != nil || state.Baseline == nil || state.Checkpoint == nil {
					test.Fatal("completed write not recoverable as a pair")
				}
			} else if state.Pending == nil || state.Checkpoint != nil || state.Baseline != nil {
				test.Fatal("failed write discarded recovery evidence")
			}
		})
	}
}

func TestAppliedReadDetectsConcurrentRevisionAndHonorsCancellation(test *testing.T) {
	client, codec := pairedClient(test, &memoryRemote{})
	journal := newJournal(test)
	committed := pairedCandidate(test, client, journal)
	if _, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: journal, ExpectedRevision: committed.RecoveryRevision,
		Checkpoint: pairedCheckpoint(test, codec, committed.Snapshot),
	}); err != nil {
		test.Fatal(err)
	}
	view := &appliedJournalView{AppliedJournal: journal, changeRevision: true}
	if result, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: view}); !errors.Is(err, syncjournal.ErrConflict) || result.Checkpoint != nil {
		test.Fatal("concurrent revision accepted after decryption")
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	view = &appliedJournalView{AppliedJournal: journal}
	if _, err := client.ReadApplied(ctx, []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: view}); !errors.Is(err, context.Canceled) || view.loads != 0 {
		test.Fatal("canceled read touched journal")
	}
	if _, err := client.CompleteApplied(ctx, []byte(testPassphrase), syncflow.CompleteAppliedRequest{Enabled: true, Journal: view}); !errors.Is(err, context.Canceled) || view.loads != 0 {
		test.Fatal("canceled completion touched journal")
	}
	if _, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Journal: view}); !errors.Is(err, syncflow.ErrDisabled) || view.loads != 0 {
		test.Fatal("disabled read touched journal")
	}
}

type appliedJournalView struct {
	syncflow.AppliedJournal
	state          *syncjournal.State
	profile        string
	loads          int
	changeRevision bool
	completeError  bool
	replaceFirst   bool
	onReload       func(*syncjournal.State) error
}

func (view *appliedJournalView) Profile() string {
	if view.profile != "" {
		return view.profile
	}
	return view.AppliedJournal.Profile()
}

func (view *appliedJournalView) Load(ctx context.Context) (syncjournal.State, error) {
	view.loads++
	var state syncjournal.State
	var err error
	if view.state != nil {
		state = view.state.Clone()
	} else {
		state, err = view.AppliedJournal.Load(ctx)
	}
	if view.changeRevision && view.loads > 1 {
		state.Revision += "A"
	}
	if view.onReload != nil && view.loads > 1 && err == nil {
		err = view.onReload(&state)
	}
	return state, err
}

func (view *appliedJournalView) CompleteWithCheckpoint(ctx context.Context, revision string, sealed []byte) (syncjournal.State, error) {
	if !view.completeError {
		return view.AppliedJournal.CompleteWithCheckpoint(ctx, revision, sealed)
	}
	if view.replaceFirst {
		if _, err := view.AppliedJournal.CompleteWithCheckpoint(ctx, revision, sealed); err != nil {
			return syncjournal.State{}, err
		}
	}
	return syncjournal.State{}, syncjournal.ErrIO
}

func TestAppliedCiphertextHasLocalDomainAndValidMetadata(test *testing.T) {
	client, codec := pairedClient(test, &memoryRemote{})
	journal := newJournal(test)
	committed := pairedCandidate(test, client, journal)
	metadata := pairedCheckpoint(test, codec, committed.Snapshot)
	if _, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: journal, ExpectedRevision: committed.RecoveryRevision, Checkpoint: metadata,
	}); err != nil {
		test.Fatal(err)
	}
	state, err := journal.Load(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		test.Fatal(err)
	}
	plain, err := cipher.Open(test.Context(), []byte(testPassphrase), state.Checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain.Data)
	if _, err := codec.Decode(plain.Data); err == nil {
		test.Fatal("local checkpoint can be decoded as uploadable configuration")
	}
	var document map[string]jsontext.Value
	if err := json.Unmarshal(plain.Data, &document); err != nil {
		test.Fatal(err)
	}
	if string(document["profile"]) != `"`+journal.Profile()+`"` || !bytes.Equal(document["data"], metadata) {
		test.Fatal("checkpoint lacks authenticated profile or domain metadata")
	}
	document["data"] = []byte(`{}`)
	plain.Data, err = json.Marshal(document)
	if err != nil {
		test.Fatal(err)
	}
	state.Checkpoint, err = cipher.Seal(test.Context(), []byte(testPassphrase), plain)
	if err != nil {
		test.Fatal(err)
	}
	view := &appliedJournalView{AppliedJournal: journal, state: &state}
	if _, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: view}); !errors.Is(err, syncflow.ErrInvalidCheckpoint) {
		test.Fatal("authenticated but invalid domain checkpoint accepted")
	}
}
