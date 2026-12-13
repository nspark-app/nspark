//go:build windows

package syncflow_test

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

func TestRecoveryOnlyReadsAndAuthenticatesOriginalCandidate(test *testing.T) {
	for _, testCase := range []struct {
		name string
		kind syncflow.RecoveryRemoteState
	}{
		{name: "candidate", kind: syncflow.RecoveryRemoteCandidate},
		{name: "same envelope with whitespace", kind: syncflow.RecoveryRemoteCandidate},
		{name: "same values newly encrypted", kind: syncflow.RecoveryRemoteDifferent},
		{name: "different values", kind: syncflow.RecoveryRemoteDifferent},
		{name: "missing", kind: syncflow.RecoveryRemoteMissing},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			journal := newJournal(test)
			remote := &memoryRemote{}
			plan := prepareRecorded(test, remote, journal)
			result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
			if err != nil {
				test.Fatal(err)
			}
			before, err := journal.Load(test.Context())
			if err != nil {
				test.Fatal(err)
			}
			switch testCase.name {
			case "same envelope with whitespace":
				remote.object.Data = append([]byte("\n"), remote.object.Data...)
				remote.object.Data = append(remote.object.Data, '\n')
			case "same values newly encrypted":
				remote.object = remoteWithValues(test, result.Generation, map[string]string{"appearance": "dark"}).object
			case "different values":
				remote.object = remoteWithValues(test, result.Generation, map[string]string{"appearance": "light"}).object
			case "missing":
				remote.exists = false
			}
			report, err := testClient(test, remote).InspectRecovery(test.Context(), []byte(testPassphrase), syncflow.RecoveryRequest{
				Enabled: true, Journal: journal,
			})
			if err != nil || report.RemoteState != testCase.kind || report.JournalRevision != before.Revision {
				test.Fatalf("inspection = %+v, %v", report, err)
			}
			if !reflect.DeepEqual(report.Before, result.Snapshot) || !reflect.DeepEqual(report.Candidate, result.Snapshot) {
				test.Fatal("authenticated recovery snapshots differ")
			}
			if testCase.kind != syncflow.RecoveryRemoteMissing && report.RemoteVersion != remote.object.Version {
				test.Fatal("inspection omitted observed remote version")
			}
			clear(report.Candidate["preferences"].Fields["appearance"])
			after, err := journal.Load(test.Context())
			if err != nil || !reflect.DeepEqual(before, after) || journal.confirms != 1 || journal.stages != 1 || remote.writes != 1 {
				test.Fatal("inspection mutated journal or retried remote")
			}
		})
	}
}

func TestConfirmRecoveryRequiresOriginalCandidateAndCurrentRevision(test *testing.T) {
	journal := newJournal(test)
	remote := &memoryRemote{afterWrite: func(syncremote.Object) (syncremote.Object, error) {
		return syncremote.Object{}, syncremote.ErrUnavailable
	}}
	plan := prepareRecorded(test, remote, journal)
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrCommitUncertain) {
		test.Fatal(err)
	}
	before, err := journal.Load(test.Context())
	if err != nil || before.Pending == nil || before.Pending.ConfirmedVersion != "" {
		test.Fatal("未保留缺少回执的候选")
	}
	client := testClient(test, remote)
	confirm := func(revision string) (string, error) {
		return client.ConfirmRecovery(test.Context(), []byte(testPassphrase), syncflow.RecoveryRequest{
			Enabled: true, Journal: journal,
		}, revision)
	}
	if _, err := confirm("stale"); !errors.Is(err, syncflow.ErrRecoveryStateChanged) {
		test.Fatalf("旧修订号返回 %v", err)
	}
	remote.exists = false
	if _, err := confirm(before.Revision); !errors.Is(err, syncflow.ErrRecoveryStateChanged) {
		test.Fatalf("远端缺失返回 %v", err)
	}
	remote.exists = true
	original := remote.object.Data
	remote.object.Data = before.Pending.Before
	if _, err := confirm(before.Revision); !errors.Is(err, syncflow.ErrRecoveryStateChanged) || journal.confirms != 0 {
		test.Fatalf("不同密文返回 %v，确认次数 %d", err, journal.confirms)
	}
	remote.object.Data = original
	journal.confirmErr = syncjournal.ErrIO
	if _, err := confirm(before.Revision); !errors.Is(err, syncflow.ErrRecoveryRequired) || !errors.Is(err, syncjournal.ErrIO) {
		test.Fatalf("回执保存失败返回 %v", err)
	}
	journal.confirmErr = nil
	revision, err := confirm(before.Revision)
	if err != nil || revision == "" || revision == before.Revision {
		test.Fatalf("补记回执失败: %v", err)
	}
	if repeated, err := confirm(revision); err != nil || repeated != revision || journal.confirms != 2 || remote.writes != 1 {
		test.Fatalf("重复核对改变了已确认状态: %v", err)
	}
	after, err := journal.Load(test.Context())
	if err != nil || after.Pending == nil || after.Pending.ConfirmedVersion != remote.object.Version || after.Baseline != nil {
		test.Fatal("补记回执未保留待应用的候选")
	}
}

func TestRecoveryRejectsUnauthenticatedLocalSnapshotsBeforeRemote(test *testing.T) {
	for _, name := range []string{"before", "candidate", "baseline"} {
		test.Run(name, func(test *testing.T) {
			journal := newJournal(test)
			remote := remoteWithValues(test, "gen-1", map[string]string{"appearance": "dark"})
			broken, err := syncproto.Decode(remote.object.Data)
			if err != nil {
				test.Fatal(err)
			}
			broken.Ciphertext = "AQ=="
			invalid, err := syncproto.Encode(broken)
			if err != nil {
				test.Fatal(err)
			}
			pending := syncjournal.Pending{Before: bytes.Clone(remote.object.Data), Candidate: bytes.Clone(remote.object.Data), RequireAbsent: true}
			revision := ""
			switch name {
			case "before":
				pending.Before = invalid
			case "candidate":
				pending.Candidate = invalid
			case "baseline":
				initial, err := journal.Stage(test.Context(), "", syncjournal.Pending{Before: invalid, Candidate: invalid, RequireAbsent: true})
				if err != nil {
					test.Fatal(err)
				}
				initial, err = journal.Confirm(test.Context(), initial.Revision, "v1")
				if err != nil {
					test.Fatal(err)
				}
				initial, err = journal.Complete(test.Context(), initial.Revision)
				if err != nil {
					test.Fatal(err)
				}
				revision = initial.Revision
			}
			if _, err := journal.Stage(test.Context(), revision, pending); err != nil {
				test.Fatal(err)
			}
			report, err := testClient(test, remote).InspectRecovery(test.Context(), []byte(testPassphrase), syncflow.RecoveryRequest{
				Enabled: true, Journal: journal,
			})
			if err == nil || report.Before != nil || report.Candidate != nil || remote.reads != 0 {
				test.Fatal("unauthenticated local state exposed a partial report or read remote")
			}
		})
	}
}

func TestRecoveryErrorsDoNotReturnPartialReports(test *testing.T) {
	for _, name := range []string{"disabled", "no pending", "wrong passphrase", "remote failure", "remote generation", "invalid remote", "concurrent revision"} {
		test.Run(name, func(test *testing.T) {
			journal := newJournal(test)
			remote := &observedReadRemote{memoryRemote: &memoryRemote{}}
			client := testClient(test, remote)
			if name != "no pending" && name != "disabled" {
				plan := prepareRecorded(test, remote, journal)
				if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
					test.Fatal(err)
				}
			}
			passphrase := []byte(testPassphrase)
			var want error
			switch name {
			case "disabled":
				want = syncflow.ErrDisabled
			case "no pending":
				want = syncflow.ErrNoRecovery
			case "wrong passphrase":
				passphrase = []byte("wrong-passphrase")
				want = syncproto.ErrAuthentication
			case "remote failure":
				remote.readErr = syncremote.ErrUnavailable
				want = syncremote.ErrUnavailable
			case "remote generation":
				remote.object = remoteWithValues(test, "other-generation", map[string]string{"appearance": "dark"}).object
				want = syncflow.ErrGenerationChanged
			case "invalid remote":
				remote.object.Data = []byte("invalid")
				want = syncproto.ErrInvalidEnvelope
			case "concurrent revision":
				remote.afterRead = func() {
					state, err := journal.Load(test.Context())
					if err != nil {
						test.Fatal(err)
					}
					if _, err := journal.Complete(test.Context(), state.Revision); err != nil {
						test.Fatal(err)
					}
				}
				want = syncjournal.ErrConflict
			}
			report, err := client.InspectRecovery(test.Context(), passphrase, syncflow.RecoveryRequest{
				Enabled: name != "disabled", Journal: journal,
			})
			if !errors.Is(err, want) || !reflect.DeepEqual(report, syncflow.RecoveryReport{}) {
				test.Fatalf("report = %+v, error = %v; want %v", report, err, want)
			}
			if name == "concurrent revision" && !errors.Is(err, syncflow.ErrRecoveryStateChanged) {
				test.Fatal("concurrent recovery change was not identified")
			}
		})
	}
}

type observedReadRemote struct {
	*memoryRemote
	afterRead func()
}

func (remote *observedReadRemote) Read(ctx context.Context) (syncremote.Object, error) {
	object, err := remote.memoryRemote.Read(ctx)
	if remote.afterRead != nil {
		remote.afterRead()
	}
	return object, err
}
