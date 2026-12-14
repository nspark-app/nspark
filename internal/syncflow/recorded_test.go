//go:build windows

package syncflow_test

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

func newJournal(test *testing.T) *journalSpy {
	test.Helper()
	store, err := syncjournal.Open(test.TempDir(), "abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	})
	return &journalSpy{Store: store}
}

func prepareRecorded(test *testing.T, remote syncflow.Remote, journal syncflow.Journal) *syncflow.Plan {
	test.Helper()
	plan, err := testClient(test, remote).PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: preferenceSnapshot(test, map[string]string{"appearance": "dark"}),
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { plan.Discard() })
	return plan
}

func TestRecordedCommitStagesBeforeNetworkAndDoesNotApplyBaseline(test *testing.T) {
	journal := newJournal(test)
	remote := &observedRemote{memoryRemote: remoteWithValues(test, "gen-1", map[string]string{
		"appearance": "dark", "clipboard.autopaste": "5",
	})}
	localValues := map[string]string{"appearance": "dark", "appearance.material": "mica"}
	local := preferenceSnapshot(test, localValues)
	plan, err := testClient(test, remote).PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: local,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	if journal.stages != 0 || journal.confirms != 0 {
		test.Fatal("prepare mutated journal")
	}
	local["preferences"].Fields["appearance"] = []byte(`"light"`)
	remote.beforeWrite = func(data []byte, condition syncremote.WriteOptions) {
		state, err := journal.Store.Load(test.Context())
		if err != nil || state.Pending == nil || state.Baseline != nil {
			test.Fatalf("network ran before durable staging: %v", err)
		}
		if !bytes.Equal(data, state.Pending.Candidate) || state.Pending.ExpectedVersion != condition.ExpectedVersion || state.Pending.RequireAbsent != condition.RequireAbsent {
			test.Fatal("staged candidate does not bind uploaded bytes and condition")
		}
		if !maps.Equal(remoteValues(test, syncremote.Object{Data: state.Pending.Before}), localValues) {
			test.Fatal("original local snapshot was not frozen")
		}
	}
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil || result.RecoveryRevision == "" || result.RemoteVersion == "" {
		test.Fatalf("commit = %+v, %v", result, err)
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Pending == nil || state.Baseline != nil || state.Revision != result.RecoveryRevision {
		test.Fatalf("post commit journal = %+v, %v", state, err)
	}
	if state.Pending.ConfirmedVersion != result.RemoteVersion || journal.stages != 1 || journal.confirms != 1 {
		test.Fatal("remote acknowledgement not recorded exactly once")
	}
	want := maps.Clone(localValues)
	want["clipboard.autopaste"] = "5"
	if !maps.Equal(remoteValues(test, syncremote.Object{Data: state.Pending.Candidate}), want) {
		test.Fatal("candidate lost merged remote changes")
	}
	if _, err := testClient(test, remote).PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: result.Snapshot,
	}, journal); !errors.Is(err, syncflow.ErrRecoveryRequired) {
		test.Fatalf("new preparation bypassed pending recovery: %v", err)
	}
}

func TestRecordedUsesAuthenticatedAppliedBaseline(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	initial := prepareRecorded(test, remote, journal)
	result, err := initial.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	if _, err := journal.Complete(test.Context(), result.RecoveryRevision); err != nil {
		test.Fatal(err)
	}
	remoteChange := remoteWithValues(test, result.Generation, map[string]string{
		"appearance": "dark", "clipboard.autopaste": "5",
	})
	local := preferenceSnapshot(test, map[string]string{"appearance": "light"})
	client := testClient(test, remoteChange)
	if _, err := client.PrepareRecorded(test.Context(), []byte("wrong-passphrase"), syncflow.RecordedRequest{
		Enabled: true, Local: local,
	}, journal); err == nil || remoteChange.reads != 0 {
		test.Fatal("invalid baseline authentication reached remote")
	}
	plan, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: local,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	preview, err := plan.Preview()
	if err != nil || len(preview.Conflicts) != 0 {
		test.Fatalf("common baseline was not used: %v", err)
	}
	result, err = plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	if !maps.Equal(remoteValues(test, remoteChange.object), map[string]string{"appearance": "light", "clipboard.autopaste": "5"}) {
		test.Fatal("three-way merge ignored applied baseline")
	}
	state, err := journal.Load(test.Context())
	if err != nil || !maps.Equal(remoteValues(test, syncremote.Object{Data: state.Baseline}), map[string]string{"appearance": "dark"}) {
		test.Fatal("second commit advanced baseline before local application")
	}
}

func TestRecordedPrepareRejectsBeforeRemote(test *testing.T) {
	for _, testCase := range []struct {
		name     string
		enabled  bool
		invalid  bool
		loadErr  error
		want     error
		wantLoad int
	}{
		{name: "disabled", want: syncflow.ErrDisabled},
		{name: "invalid local", enabled: true, invalid: true, want: syncflow.ErrInvalidSnapshot},
		{name: "io failure", enabled: true, loadErr: syncjournal.ErrIO, want: syncjournal.ErrIO, wantLoad: 1},
		{name: "private error", enabled: true, loadErr: errors.New("account-secret"), want: syncflow.ErrJournal, wantLoad: 1},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			remote := &memoryRemote{}
			journal := newJournal(test)
			journal.loadErr = testCase.loadErr
			local := preferenceSnapshot(test, nil)
			if testCase.invalid {
				local = syncmerge.Snapshot{}
			}
			_, err := testClient(test, remote).PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
				Enabled: testCase.enabled, Local: local,
			}, journal)
			if !errors.Is(err, testCase.want) || journal.loads != testCase.wantLoad || remote.reads != 0 {
				test.Fatalf("prepare error = %v, loads = %d, reads = %d", err, journal.loads, remote.reads)
			}
			if strings.Contains(err.Error(), "account-secret") {
				test.Fatal("journal error leaked details")
			}
		})
	}
}

func TestRecordedStageFailurePreventsUploadAndConsumesPlan(test *testing.T) {
	for _, testCase := range []struct {
		name       string
		applied    bool
		loadFailed bool
	}{
		{name: "before save"},
		{name: "save succeeded then error", applied: true},
		{name: "cannot verify after error", loadFailed: true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			journal := newJournal(test)
			remote := &memoryRemote{}
			plan := prepareRecorded(test, remote, journal)
			if testCase.applied {
				journal.afterStage = func(syncjournal.State) error { return syncjournal.ErrIO }
			} else {
				journal.stageErr = syncjournal.ErrIO
			}
			if testCase.loadFailed {
				journal.loadErr = syncjournal.ErrIO
			}
			_, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
			needsRecovery := testCase.applied || testCase.loadFailed
			if errors.Is(err, syncflow.ErrRecoveryRequired) != needsRecovery ||
				errors.Is(err, syncflow.ErrStageNotSaved) == needsRecovery || !errors.Is(err, syncjournal.ErrIO) {
				test.Fatalf("日志保存失败，期望恢复状态 %v，实际错误 %v", needsRecovery, err)
			}
			if remote.writes != 0 || journal.confirms != 0 {
				test.Fatal("failed staging reached remote or confirmation")
			}
			journal.loadErr = nil
			state, err := journal.Load(test.Context())
			if err != nil || (state.Pending != nil) != testCase.applied {
				test.Fatalf("reloaded uncertain staging = %+v, %v", state, err)
			}
			if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrConsumed) {
				test.Fatalf("failed staging allowed reuse: %v", err)
			}
			if !needsRecovery {
				journal.stageErr = nil
				retry := prepareRecorded(test, remote, journal)
				if _, err := retry.Commit(test.Context(), []byte(testPassphrase), nil); err != nil || remote.writes != 1 {
					test.Fatalf("重新预览后无法正常提交: %v", err)
				}
			}
		})
	}
}

func TestRecordedStaleRevisionCannotUpload(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	first := prepareRecorded(test, remote, journal)
	stale := prepareRecorded(test, remote, journal)
	if _, err := first.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
		test.Fatal(err)
	}
	if _, err := stale.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncjournal.ErrConflict) {
		test.Fatal(err)
	}
	if remote.writes != 1 {
		test.Fatal("stale preparation reached network")
	}
}

func TestRecordedWriteFailureRetainsOriginalAndCandidate(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	plan := prepareRecorded(test, remote, journal)
	remote.afterWrite = func(syncremote.Object) (syncremote.Object, error) {
		return syncremote.Object{}, errors.New("account-secret")
	}
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if !errors.Is(err, syncflow.ErrCommitUncertain) || !errors.Is(err, syncflow.ErrRecoveryRequired) || result.Snapshot != nil {
		test.Fatalf("uncertain commit = %+v, %v", result, err)
	}
	if strings.Contains(err.Error(), "account-secret") {
		test.Fatal("remote error leaked private detail")
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Pending == nil || state.Pending.ConfirmedVersion != "" || state.Baseline != nil {
		test.Fatalf("uncertain write lost recovery evidence: %v", err)
	}
	if !bytes.Equal(state.Pending.Candidate, remote.object.Data) || journal.confirms != 0 {
		test.Fatal("uncertain upload was confirmed or its candidate lost")
	}
}

func TestRecordedConfirmationFailurePreservesKnownRemoteResult(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	plan := prepareRecorded(test, remote, journal)
	journal.confirmErr = syncjournal.ErrIO
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if !errors.Is(err, syncflow.ErrRecoveryRequired) || errors.Is(err, syncflow.ErrCommitUncertain) {
		test.Fatal(err)
	}
	if result.RemoteVersion != remote.object.Version || result.Snapshot == nil || result.RecoveryRevision != "" {
		test.Fatal("known remote result was discarded or falsely recorded")
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Pending == nil || state.Pending.ConfirmedVersion != "" || state.Baseline != nil {
		test.Fatalf("confirmation failure changed application baseline: %v", err)
	}
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatal(err)
	}
}

func TestRecordedConfirmationMayPersistBeforeReportingFailure(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	plan := prepareRecorded(test, remote, journal)
	journal.afterConfirm = func(syncjournal.State) error { return syncjournal.ErrIO }
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if !errors.Is(err, syncflow.ErrRecoveryRequired) || result.RecoveryRevision != "" || result.RemoteVersion == "" {
		test.Fatalf("uncertain local acknowledgement = %+v, %v", result, err)
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Pending == nil || state.Pending.ConfirmedVersion != result.RemoteVersion || state.Baseline != nil {
		test.Fatalf("reload lost acknowledgement or prematurely applied baseline: %v", err)
	}
	if remote.writes != 1 || journal.confirms != 1 {
		test.Fatal("failed acknowledgement was retried")
	}
}

func TestRecordedCancellationBoundaries(test *testing.T) {
	test.Run("after stage", func(test *testing.T) {
		journal := newJournal(test)
		remote := &memoryRemote{}
		plan := prepareRecorded(test, remote, journal)
		ctx, cancel := context.WithCancel(test.Context())
		defer cancel()
		journal.afterStage = func(syncjournal.State) error { cancel(); return nil }
		if _, err := plan.Commit(ctx, []byte(testPassphrase), nil); !errors.Is(err, context.Canceled) || !errors.Is(err, syncflow.ErrRecoveryRequired) {
			test.Fatal(err)
		}
		state, err := journal.Load(test.Context())
		if err != nil || state.Pending == nil || remote.writes != 0 {
			test.Fatal("cancellation after staging lost record or uploaded")
		}
	})
	test.Run("after remote acknowledgement", func(test *testing.T) {
		journal := newJournal(test)
		remote := &memoryRemote{}
		plan := prepareRecorded(test, remote, journal)
		ctx, cancel := context.WithCancel(test.Context())
		defer cancel()
		remote.afterWrite = func(object syncremote.Object) (syncremote.Object, error) { cancel(); return object, nil }
		journal.beforeConfirm = func(ctx context.Context) {
			if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil {
				test.Fatal("acknowledgement recording lost its bounded live context")
			}
		}
		result, err := plan.Commit(ctx, []byte(testPassphrase), nil)
		if err != nil || result.RecoveryRevision == "" {
			test.Fatalf("late cancel erased acknowledgement: %v", err)
		}
	})
}

func TestRecordedWrongPassphraseAndDiscardDoNotStage(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{}
	plan := prepareRecorded(test, remote, journal)
	if _, err := plan.Commit(test.Context(), []byte("wrong-passphrase"), nil); err == nil {
		test.Fatal("wrong passphrase accepted")
	}
	if journal.stages != 0 || remote.writes != 0 {
		test.Fatal("wrong passphrase staged or uploaded")
	}
	if err := plan.Discard(); err != nil {
		test.Fatal(err)
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Pending != nil || state.Baseline != nil {
		test.Fatal("discard changed journal")
	}
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatal(err)
	}
}

type journalSpy struct {
	*syncjournal.Store
	loads         int
	stages        int
	confirms      int
	loadErr       error
	stageErr      error
	confirmErr    error
	afterStage    func(syncjournal.State) error
	beforeConfirm func(context.Context)
	afterConfirm  func(syncjournal.State) error
}

func (journal *journalSpy) Load(ctx context.Context) (syncjournal.State, error) {
	journal.loads++
	if journal.loadErr != nil {
		return syncjournal.State{}, journal.loadErr
	}
	return journal.Store.Load(ctx)
}

func (journal *journalSpy) Stage(ctx context.Context, revision string, pending syncjournal.Pending) (syncjournal.State, error) {
	journal.stages++
	if journal.stageErr != nil {
		return syncjournal.State{}, journal.stageErr
	}
	state, err := journal.Store.Stage(ctx, revision, pending)
	if err == nil && journal.afterStage != nil {
		err = journal.afterStage(state)
	}
	return state, err
}

func (journal *journalSpy) Confirm(ctx context.Context, revision, version string) (syncjournal.State, error) {
	journal.confirms++
	if journal.beforeConfirm != nil {
		journal.beforeConfirm(ctx)
	}
	if journal.confirmErr != nil {
		return syncjournal.State{}, journal.confirmErr
	}
	state, err := journal.Store.Confirm(ctx, revision, version)
	if err == nil && journal.afterConfirm != nil {
		err = journal.afterConfirm(state)
	}
	return state, err
}

type observedRemote struct {
	*memoryRemote
	beforeWrite func([]byte, syncremote.WriteOptions)
}

func (remote *observedRemote) Write(ctx context.Context, data []byte, condition syncremote.WriteOptions) (syncremote.Object, error) {
	if remote.beforeWrite != nil {
		remote.beforeWrite(data, condition)
	}
	return remote.memoryRemote.Write(ctx, data, condition)
}
