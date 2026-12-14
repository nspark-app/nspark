package syncflow_test

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"reflect"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

const testPassphrase = "sync-flow-test-passphrase"

func TestConfigurationV2EncryptedInventoryDeletionConflict(test *testing.T) {
	codec, err := settings.NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	id := "dev.example.sync"
	transaction := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	directory, err := catalog.VersionDirectory(id, "1.2.3", transaction)
	if err != nil {
		test.Fatal(err)
	}
	installed := catalog.Record{
		FormatVersion: 1, TransactionID: transaction, Directory: directory, Enabled: true,
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "sync.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: 1, Target: manifest.Target,
			ID: id, Name: "Test plugin", Version: "1.2.3", Entry: "bundle.js", HostAPIVersion: 1,
			Runtime: manifest.Runtime{NSGo: "0.5.0"},
		},
	}
	inventory, err := syncinventory.Capture([]catalog.Record{installed}, nil)
	if err != nil {
		test.Fatal(err)
	}
	initialSnapshot := preferenceSnapshot(test, map[string]string{"appearance": "dark"})
	initialSnapshot[syncinventory.Prefix+id] = inventory[syncinventory.Prefix+id]
	remote := &memoryRemote{}
	client, err := syncflow.New(remote, codec)
	if err != nil {
		test.Fatal(err)
	}
	initial, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{Enabled: true, Local: initialSnapshot})
	if err != nil {
		test.Fatal(err)
	}
	defer initial.Discard()
	committed, err := initial.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	baseline := &syncflow.Baseline{Generation: committed.Generation, Snapshot: committed.Snapshot}
	disabled := initialSnapshot.Clone()
	disabled[syncinventory.Prefix+id].Fields["enabled"] = []byte(`false`)
	other, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: disabled, Baseline: baseline,
	})
	if err != nil {
		test.Fatal(err)
	}
	defer other.Discard()
	if _, err := other.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
		test.Fatal(err)
	}
	removed := initialSnapshot.Clone()
	removed[syncinventory.Prefix+id] = syncmerge.Record{ID: syncinventory.Prefix + id, Tombstone: true}
	plan, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: removed, Baseline: baseline,
	})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	preview, err := plan.Preview()
	if err != nil || len(preview.Conflicts) != 1 || !preview.Conflicts[0].Key.Record {
		test.Fatalf("expected uninstall-versus-disable conflict: %v", err)
	}
	changes := preview.Conflicts[0].Changes
	if len(changes) != 1 || changes[0].Field != "enabled" || string(changes[0].Base.Value) != "true" ||
		changes[0].Local.Present || string(changes[0].Remote.Value) != "false" {
		test.Fatal("卸载与禁用的冲突未显示启用状态变化")
	}
	changes[0].Remote.Value[0] = 'x'
	changes[0].Field = "changed"
	repeated, err := plan.Preview()
	if err != nil || repeated.Conflicts[0].Changes[0].Field != "enabled" || string(repeated.Conflicts[0].Changes[0].Remote.Value) != "false" {
		test.Fatal("修改预览明细影响了冻结计划")
	}
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrUnresolved) {
		test.Fatalf("inventory conflict silently resolved: %v", err)
	}
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), map[syncmerge.ConflictKey]syncmerge.ResolutionChoice{
		preview.Conflicts[0].Key: syncmerge.ChoiceLocal,
	})
	if err != nil || !result.Snapshot[syncinventory.Prefix+id].Tombstone {
		test.Fatalf("selected uninstall lost tombstone: %v", err)
	}
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		test.Fatal(err)
	}
	plain, err := cipher.Open(test.Context(), []byte(testPassphrase), remote.object.Data)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain.Data)
	decoded, err := codec.Decode(plain.Data)
	if err != nil || !decoded[syncinventory.Prefix+id].Tombstone {
		test.Fatalf("remote v2 payload lost uninstall: %v", err)
	}
	if bytes.Contains(plain.Data, []byte(installed.Directory)) || bytes.Contains(plain.Data, []byte(transaction)) {
		test.Fatal("portable inventory included local install identity")
	}
}

func TestPrepareDisabledAndInvalidInputsDoNotReadRemote(test *testing.T) {
	for name, request := range map[string]syncflow.Request{
		"disabled":                    {},
		"invalid local":               {Enabled: true, Local: syncmerge.Snapshot{}},
		"invalid baseline generation": {Enabled: true, Local: preferenceSnapshot(test, nil), Baseline: &syncflow.Baseline{}},
		"invalid baseline payload":    {Enabled: true, Local: preferenceSnapshot(test, nil), Baseline: &syncflow.Baseline{Generation: "gen-1"}},
	} {
		test.Run(name, func(subtest *testing.T) {
			remote := &memoryRemote{}
			client := testClient(subtest, remote)
			plan, err := client.Prepare(subtest.Context(), []byte(testPassphrase), request)
			if plan != nil || err == nil || remote.reads != 0 || remote.writes != 0 {
				subtest.Fatalf("invalid request reached remote: %v", err)
			}
		})
	}
}

func TestFirstUploadIsEncryptedConditionalAndFrozen(test *testing.T) {
	remote := &memoryRemote{}
	client := testClient(test, remote)
	local := preferenceSnapshot(test, map[string]string{"appearance": "dark"})
	plan, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{Enabled: true, Local: local})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	preview, err := plan.Preview()
	if err != nil || len(preview.Conflicts) != 0 || preview.Generation == "" {
		test.Fatalf("Preview: %v", err)
	}
	local["preferences"].Fields["appearance"] = []byte(`"light"`)
	preview.AutoMerged["preferences"].Fields["appearance"] = []byte(`"system"`)
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil || result.RemoteVersion == "" || result.Generation != preview.Generation {
		test.Fatalf("Commit: %v", err)
	}
	if !remote.lastCondition.RequireAbsent || remote.lastCondition.ExpectedVersion != "" || remote.writes != 1 {
		test.Fatal("first upload did not require an absent object")
	}
	values := remoteValues(test, remote.object)
	if !maps.Equal(values, map[string]string{"appearance": "dark"}) {
		test.Fatal("mutable caller data changed frozen plan")
	}
	if bytes.Contains(remote.object.Data, []byte(testPassphrase)) || bytes.Contains(remote.object.Data, []byte(`"appearance":"dark"`)) {
		test.Fatal("remote received plaintext or passphrase")
	}
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatalf("plan allowed another write: %v", err)
	}
}

func TestConflictRequiresCompleteExplicitResolution(test *testing.T) {
	base := preferenceSnapshot(test, map[string]string{"appearance": "dark"})
	local := preferenceSnapshot(test, map[string]string{"appearance": "light", "appearance.material": "mica"})
	remote := remoteWithValues(test, "gen-1", map[string]string{"appearance": "system", "clipboard.autopaste": "5"})
	client := testClient(test, remote)
	before := local.Clone()
	plan, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: local, Baseline: &syncflow.Baseline{Generation: "gen-1", Snapshot: base},
	})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	preview, err := plan.Preview()
	if err != nil || len(preview.Conflicts) != 1 || preview.Conflicts[0].Key.Field != "appearance" {
		test.Fatalf("expected appearance conflict: %v", err)
	}
	if result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrUnresolved) || result.Snapshot != nil {
		test.Fatalf("unresolved conflict committed: %v", err)
	}
	if remote.writes != 0 {
		test.Fatal("unresolved conflict wrote remote")
	}
	choices := map[syncmerge.ConflictKey]syncmerge.ResolutionChoice{preview.Conflicts[0].Key: syncmerge.ChoiceRemote}
	preview.Conflicts[0].Remote.Value = []byte(`"private-value"`)
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), choices)
	if err != nil || result.RemoteVersion == "" || remote.lastCondition.ExpectedVersion != "v1" {
		test.Fatalf("resolved Commit: %v", err)
	}
	want := map[string]string{"appearance": "system", "appearance.material": "mica", "clipboard.autopaste": "5"}
	if !maps.Equal(remoteValues(test, remote.object), want) || !reflect.DeepEqual(local, before) {
		test.Fatal("merge lost nonconflicting changes or modified local input")
	}
}

func TestFieldDeletionReturnsToDefault(test *testing.T) {
	base := preferenceSnapshot(test, map[string]string{"appearance": "dark"})
	remote := remoteWithValues(test, "gen-1", map[string]string{})
	plan, err := testClient(test, remote).Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: base.Clone(), Baseline: &syncflow.Baseline{Generation: "gen-1", Snapshot: base},
	})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil || len(result.Snapshot["preferences"].Fields) != 0 {
		test.Fatalf("field deletion was lost: %v", err)
	}
}

func TestPlanCannotSilentlyRotatePassphrase(test *testing.T) {
	for _, exists := range []bool{false, true} {
		name := "new remote"
		if exists {
			name = "existing remote"
		}
		test.Run(name, func(subtest *testing.T) {
			remote := &memoryRemote{}
			if exists {
				remote = remoteWithValues(subtest, "gen-1", nil)
			}
			client := testClient(subtest, remote)
			plan, err := client.Prepare(subtest.Context(), []byte(testPassphrase), syncflow.Request{
				Enabled: true, Local: preferenceSnapshot(subtest, nil),
			})
			if err != nil {
				subtest.Fatal(err)
			}
			defer plan.Discard()
			result, err := plan.Commit(subtest.Context(), []byte("different-passphrase"), nil)
			if !errors.Is(err, syncproto.ErrAuthentication) || result.Snapshot != nil || remote.writes != 0 {
				subtest.Fatalf("changed passphrase wrote remote: %v", err)
			}
			if _, err := plan.Commit(subtest.Context(), []byte(testPassphrase), nil); err != nil {
				subtest.Fatalf("valid retry before any write should succeed: %v", err)
			}
		})
	}
}

func TestRotateReencryptsRemoteWithoutChangingPayload(test *testing.T) {
	remote := &memoryRemote{}
	client := testClient(test, remote)
	initial, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: preferenceSnapshot(test, map[string]string{"appearance": "dark"}),
	})
	if err != nil {
		test.Fatal(err)
	}
	if _, err := initial.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
		test.Fatal(err)
	}
	oldVersion := remote.object.Version
	rotated, err := client.Rotate(test.Context(), []byte(testPassphrase), []byte("next-sync-flow-passphrase"))
	if err != nil || rotated.Generation == "" || rotated.RemoteVersion == "" || rotated.RemoteVersion == oldVersion {
		test.Fatalf("Rotate() = %+v, %v", rotated, err)
	}
	if remote.writes != 2 {
		test.Fatalf("remote writes = %d, want 2", remote.writes)
	}
	cipher, err := syncproto.NewCipher(1)
	if err != nil {
		test.Fatal(err)
	}
	if _, err := cipher.Open(test.Context(), []byte(testPassphrase), remote.object.Data); !errors.Is(err, syncproto.ErrAuthentication) {
		test.Fatalf("old passphrase opened rotated object: %v", err)
	}
	plain, err := cipher.Open(test.Context(), []byte("next-sync-flow-passphrase"), remote.object.Data)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain.Data)
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Decode(plain.Data)
	if err != nil {
		test.Fatalf("rotated payload decode: %v", err)
	}
	values, err := codec.Values(snapshot)
	if err != nil || values["appearance"] != "dark" {
		test.Fatalf("rotated payload changed: %v", err)
	}
}

func TestRotateRejectsInvalidPassphraseAndRemoteChanges(test *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(*memoryRemote)
		want   error
	}{
		{name: "same passphrase", want: syncflow.ErrSamePassphrase},
		{name: "wrong passphrase", want: syncproto.ErrAuthentication},
		{name: "remote conflict", mutate: func(remote *memoryRemote) { remote.forceConflict = true }, want: syncremote.ErrConflict},
	} {
		test.Run(testCase.name, func(subtest *testing.T) {
			remote := &memoryRemote{}
			client := testClient(subtest, remote)
			plan, err := client.Prepare(subtest.Context(), []byte(testPassphrase), syncflow.Request{
				Enabled: true, Local: preferenceSnapshot(subtest, nil),
			})
			if err != nil {
				subtest.Fatal(err)
			}
			if _, err := plan.Commit(subtest.Context(), []byte(testPassphrase), nil); err != nil {
				subtest.Fatal(err)
			}
			writes := remote.writes
			if testCase.mutate != nil {
				testCase.mutate(remote)
			}
			current := []byte(testPassphrase)
			next := []byte(testPassphrase)
			if testCase.name == "wrong passphrase" {
				current = []byte("wrong-sync-flow-passphrase")
				next = []byte("next-sync-flow-passphrase")
			} else if testCase.name == "remote conflict" {
				next = []byte("next-sync-flow-passphrase")
			}
			_, err = client.Rotate(subtest.Context(), current, next)
			wantWrites := writes
			if testCase.name == "remote conflict" {
				wantWrites++
			}
			if !errors.Is(err, testCase.want) || remote.writes != wantWrites {
				subtest.Fatalf("Rotate() = %v, want %v; writes=%d", err, testCase.want, remote.writes)
			}
		})
	}
}

func TestPrepareRefusesRemoteResetAndInvalidCiphertext(test *testing.T) {
	for name, scenario := range map[string]struct {
		remote   *memoryRemote
		baseline *syncflow.Baseline
		password string
		want     error
	}{
		"missing established remote": {remote: &memoryRemote{}, baseline: &syncflow.Baseline{Generation: "gen-1", Snapshot: preferenceSnapshot(test, nil)}, want: syncflow.ErrRemoteMissing},
		"changed generation":         {remote: remoteWithValues(test, "gen-2", nil), baseline: &syncflow.Baseline{Generation: "gen-1", Snapshot: preferenceSnapshot(test, nil)}, want: syncflow.ErrGenerationChanged},
		"wrong passphrase":           {remote: remoteWithValues(test, "gen-1", nil), password: "incorrect-passphrase", want: syncproto.ErrAuthentication},
		"plaintext remote":           {remote: &memoryRemote{exists: true, object: syncremote.Object{Version: "v1", Data: []byte(`{"private-value":"private-value"}`)}}, want: syncproto.ErrInvalidEnvelope},
		"oversized remote":           {remote: &memoryRemote{exists: true, object: syncremote.Object{Version: "v1", Data: make([]byte, syncproto.MaxSealedBytes+1)}}, want: syncflow.ErrRemote},
		"unknown remote error":       {remote: &memoryRemote{readErr: errors.New("private-value")}, want: syncflow.ErrRemote},
	} {
		test.Run(name, func(subtest *testing.T) {
			passphrase := scenario.password
			if passphrase == "" {
				passphrase = testPassphrase
			}
			plan, err := testClient(subtest, scenario.remote).Prepare(subtest.Context(), []byte(passphrase), syncflow.Request{
				Enabled: true, Local: preferenceSnapshot(subtest, nil), Baseline: scenario.baseline,
			})
			if plan != nil || !errors.Is(err, scenario.want) || scenario.remote.writes != 0 {
				subtest.Fatalf("Prepare: %v, want %v", err, scenario.want)
			}
		})
	}
}

func TestWriteFailureConsumesPlanWithoutApplyingLocal(test *testing.T) {
	for _, mode := range []string{"remote changed", "response lost", "missing acknowledgement"} {
		test.Run(mode, func(subtest *testing.T) {
			remote := remoteWithValues(subtest, "gen-1", nil)
			local := preferenceSnapshot(subtest, map[string]string{"appearance": "dark"})
			before := local.Clone()
			plan, err := testClient(subtest, remote).Prepare(subtest.Context(), []byte(testPassphrase), syncflow.Request{Enabled: true, Local: local})
			if err != nil {
				subtest.Fatal(err)
			}
			defer plan.Discard()
			switch mode {
			case "remote changed":
				remote.object.Version = "v2"
			case "response lost":
				remote.afterWrite = func(syncremote.Object) (syncremote.Object, error) {
					return syncremote.Object{}, errors.New("private-value")
				}
			case "missing acknowledgement":
				remote.afterWrite = func(syncremote.Object) (syncremote.Object, error) { return syncremote.Object{}, nil }
			}
			result, err := plan.Commit(subtest.Context(), []byte(testPassphrase), nil)
			if !errors.Is(err, syncflow.ErrCommitUncertain) || result.Snapshot != nil || !reflect.DeepEqual(local, before) {
				subtest.Fatalf("uncertain write changed local input or returned success: %v", err)
			}
			if _, err := plan.Commit(subtest.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrConsumed) || remote.writes != 1 {
				subtest.Fatalf("write error allowed automatic retry: %v", err)
			}
			if mode == "remote changed" && !errors.Is(err, syncremote.ErrConflict) {
				subtest.Fatal("remote conflict classification was lost")
			}
			if mode != "remote changed" && remote.object.Version == "v1" {
				subtest.Fatal("fixture must exercise a remote commit followed by lost acknowledgement")
			}
		})
	}
}

func TestConfirmedWriteSurvivesLateCancellation(test *testing.T) {
	remote := &memoryRemote{}
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	remote.afterWrite = func(object syncremote.Object) (syncremote.Object, error) { cancel(); return object, nil }
	plan, err := testClient(test, remote).Prepare(ctx, []byte(testPassphrase), syncflow.Request{Enabled: true, Local: preferenceSnapshot(test, nil)})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	result, err := plan.Commit(ctx, []byte(testPassphrase), nil)
	if err != nil || result.RemoteVersion == "" || ctx.Err() == nil {
		test.Fatalf("lost confirmed outcome on late cancellation: %v", err)
	}
}

func TestPlanCancellationAndConcurrentUse(test *testing.T) {
	remote := &memoryRemote{}
	plan, err := testClient(test, remote).Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{Enabled: true, Local: preferenceSnapshot(test, nil)})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := plan.Commit(ctx, []byte(testPassphrase), nil); !errors.Is(err, context.Canceled) || remote.writes != 0 {
		test.Fatalf("pre-cancelled commit: %v", err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	remote.afterWrite = func(object syncremote.Object) (syncremote.Object, error) {
		close(started)
		<-release
		return object, nil
	}
	finished := make(chan error, 1)
	go func() { _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); finished <- err }()
	<-started
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrBusy) {
		test.Errorf("concurrent write: %v", err)
	}
	if err := plan.Discard(); !errors.Is(err, syncflow.ErrBusy) {
		test.Errorf("discard during write: %v", err)
	}
	close(release)
	if err := <-finished; err != nil {
		test.Fatal(err)
	}
	if err := plan.Discard(); err != nil {
		test.Fatal(err)
	}
	if _, err := plan.Preview(); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatalf("discarded plan can still expose data: %v", err)
	}
}

func testClient(test *testing.T, remote syncflow.Remote) *syncflow.Client {
	test.Helper()
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	client, err := syncflow.New(remote, codec)
	if err != nil {
		test.Fatal(err)
	}
	return client
}

func preferenceSnapshot(test *testing.T, values map[string]string) syncmerge.Snapshot {
	test.Helper()
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Snapshot(values)
	if err != nil {
		test.Fatal(err)
	}
	return snapshot
}

func remoteWithValues(test *testing.T, generation string, values map[string]string) *memoryRemote {
	test.Helper()
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	data, err := codec.Encode(preferenceSnapshot(test, values))
	if err != nil {
		test.Fatal(err)
	}
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		test.Fatal(err)
	}
	sealed, err := cipher.Seal(test.Context(), []byte(testPassphrase), syncproto.Plaintext{Generation: generation, Data: data})
	clear(data)
	if err != nil {
		test.Fatal(err)
	}
	return &memoryRemote{exists: true, object: syncremote.Object{Version: "v1", Data: sealed}}
}

func remoteValues(test *testing.T, object syncremote.Object) map[string]string {
	test.Helper()
	cipher, err := syncproto.NewCipher(1)
	if err != nil {
		test.Fatal(err)
	}
	plain, err := cipher.Open(test.Context(), []byte(testPassphrase), object.Data)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(plain.Data)
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Decode(plain.Data)
	if err != nil {
		test.Fatal(err)
	}
	values, err := codec.Values(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	return values
}

type memoryRemote struct {
	mu            sync.Mutex
	exists        bool
	object        syncremote.Object
	reads         int
	writes        int
	readErr       error
	forceConflict bool
	lastCondition syncremote.WriteOptions
	afterWrite    func(syncremote.Object) (syncremote.Object, error)
}

func (remote *memoryRemote) Read(context.Context) (syncremote.Object, error) {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	remote.reads++
	if remote.readErr != nil {
		return syncremote.Object{}, remote.readErr
	}
	if !remote.exists {
		return syncremote.Object{}, syncremote.ErrNotFound
	}
	return syncremote.Object{Version: remote.object.Version, Data: bytes.Clone(remote.object.Data)}, nil
}

func (remote *memoryRemote) Write(_ context.Context, data []byte, condition syncremote.WriteOptions) (syncremote.Object, error) {
	remote.mu.Lock()
	remote.writes++
	remote.lastCondition = condition
	if remote.forceConflict {
		remote.mu.Unlock()
		return syncremote.Object{}, syncremote.ErrConflict
	}
	if condition.RequireAbsent && remote.exists || !condition.RequireAbsent && condition.ExpectedVersion != remote.object.Version {
		remote.mu.Unlock()
		return syncremote.Object{}, syncremote.ErrConflict
	}
	remote.exists = true
	remote.object = syncremote.Object{Version: remote.object.Version + "-next", Data: bytes.Clone(data)}
	result := syncremote.Object{Version: remote.object.Version}
	remote.mu.Unlock()
	if remote.afterWrite != nil {
		return remote.afterWrite(result)
	}
	return result, nil
}
