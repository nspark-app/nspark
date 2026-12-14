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

const rotatedPassphrase = "  next-sync-passphrase  "

func prepareRotation(test *testing.T, remote *memoryRemote, journal *journalSpy) (*syncflow.Client, syncflow.AppliedState) {
	test.Helper()
	client, codec := pairedClient(test, remote)
	committed := pairedCandidate(test, client, journal)
	completed, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: journal, ExpectedRevision: committed.RecoveryRevision,
		Checkpoint: pairedCheckpoint(test, codec, committed.Snapshot, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"),
	})
	if err != nil {
		test.Fatal(err)
	}
	return client, completed
}

func TestRotateRecordedPreservesAppliedBaselineAndRemoteEdits(test *testing.T) {
	remote, journal := &memoryRemote{}, newJournal(test)
	client, before := prepareRotation(test, remote, journal)
	old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
	// 另一台设备更新的是远端快照，不能在换钥时把该修改误记为本机已应用。
	edited := before.Baseline.Snapshot.Clone()
	edited["preferences"].Fields["appearance"] = []byte(`"light"`)
	plan, err := client.Prepare(test.Context(), old, syncflow.Request{Enabled: true, Local: edited, Baseline: before.Baseline})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	commit, err := plan.Commit(test.Context(), old, nil)
	if err != nil {
		test.Fatal(err)
	}
	result, err := client.RotateRecorded(test.Context(), old, next, journal)
	if err != nil || result.Generation != commit.Generation || remote.lastCondition.ExpectedVersion != commit.RemoteVersion || remote.writes != 3 {
		test.Fatalf("轮换未按远端版本更新: %+v, %v", result, err)
	}
	request := syncflow.AppliedRequest{Enabled: true, Journal: journal}
	if _, err := client.ReadApplied(test.Context(), old, request); !errors.Is(err, syncproto.ErrAuthentication) {
		test.Fatalf("旧口令仍能读取本机配对: %v", err)
	}
	after, err := client.ReadApplied(test.Context(), next, request)
	if err != nil || after.JournalRevision == before.JournalRevision || !reflect.DeepEqual(after.Baseline, before.Baseline) || !bytes.Equal(after.Checkpoint, before.Checkpoint) {
		test.Fatalf("轮换改变了共同基线或检查点: %v", err)
	}
	preview, err := client.PrepareRecorded(test.Context(), next, syncflow.RecordedRequest{
		Enabled: true, Local: after.Baseline.Snapshot, AppliedRevision: after.JournalRevision,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer preview.Discard()
	merged, err := preview.Resolve(nil)
	if err != nil || !reflect.DeepEqual(merged, edited) {
		test.Fatalf("后续同步丢失远端修改: %v", err)
	}
}

type failingRekeyJournal struct {
	*journalSpy
	replaceFirst bool
}

func (journal failingRekeyJournal) RekeyApplied(ctx context.Context, revision string, baseline, checkpoint []byte) (syncjournal.State, error) {
	if journal.replaceFirst {
		if _, err := journal.Store.RekeyApplied(ctx, revision, baseline, checkpoint); err != nil {
			return syncjournal.State{}, err
		}
	}
	return syncjournal.State{}, syncjournal.ErrIO
}

func TestRotateRecordedReconcilesInterruptedWrites(test *testing.T) {
	for _, scenario := range []string{"lost response", "missing version", "before replace", "after replace", "late cancellation", "other device"} {
		test.Run(scenario, func(test *testing.T) {
			remote, journal := &memoryRemote{}, newJournal(test)
			client, before := prepareRotation(test, remote, journal)
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
			var target syncflow.RekeyJournal = journal
			switch scenario {
			case "lost response", "missing version":
				remote.afterWrite = func(syncremote.Object) (syncremote.Object, error) {
					if scenario == "lost response" {
						return syncremote.Object{}, syncremote.ErrUnavailable
					}
					return syncremote.Object{}, nil
				}
			case "before replace", "after replace":
				target = failingRekeyJournal{journal, scenario == "after replace"}
			case "late cancellation":
				remote.afterWrite = func(object syncremote.Object) (syncremote.Object, error) {
					cancel()
					return object, nil
				}
			case "other device":
				if _, err := client.Rotate(ctx, old, next); err != nil {
					test.Fatal(err)
				}
			}
			result, err := client.RotateRecorded(ctx, old, next, target)
			if scenario == "lost response" || scenario == "missing version" || scenario == "before replace" {
				if !errors.Is(err, syncflow.ErrRotationUncertain) || result != (syncflow.RotationResult{}) {
					test.Fatalf("未报告换钥中断: %v", err)
				}
				state, loadErr := journal.Load(ctx)
				if loadErr != nil || state.Revision != before.JournalRevision || state.Pending != nil {
					test.Fatalf("未确认时更改了本机日志: %v", loadErr)
				}
				result, err = client.RotateRecorded(ctx, old, next, journal)
			}
			if err != nil || remote.writes != 2 || result.RemoteVersion != remote.object.Version {
				test.Fatalf("恢复失败或重复写入远端: %v, writes=%d", err, remote.writes)
			}
			applied, err := client.ReadApplied(test.Context(), next, syncflow.AppliedRequest{Enabled: true, Journal: journal})
			if err != nil || !bytes.Equal(applied.Checkpoint, before.Checkpoint) || !reflect.DeepEqual(applied.Baseline, before.Baseline) {
				test.Fatalf("新口令无法读取原配对: %v", err)
			}
		})
	}
}

func TestRotateRecordedGuardsLocalAndRemoteState(test *testing.T) {
	remote, journal := &memoryRemote{}, newJournal(test)
	client, before := prepareRotation(test, remote, journal)
	old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
	for _, invalid := range []struct {
		current, next []byte
		want          error
	}{
		{old, old, syncflow.ErrSamePassphrase}, {old, []byte("short"), syncproto.ErrInvalidPassphrase},
		{[]byte("incorrect-passphrase"), next, syncproto.ErrAuthentication},
	} {
		if _, err := client.RotateRecorded(test.Context(), invalid.current, invalid.next, journal); !errors.Is(err, invalid.want) {
			test.Fatalf("无效口令: %v", err)
		}
	}
	if remote.reads != 1 || remote.writes != 1 {
		test.Fatal("本机认证失败时访问了远端")
	}
	remote.forceConflict = true
	if _, err := client.RotateRecorded(test.Context(), old, next, journal); !errors.Is(err, syncremote.ErrConflict) || errors.Is(err, syncflow.ErrRotationUncertain) {
		test.Fatalf("条件写入冲突: %v", err)
	}
	other := &memoryRemote{}
	otherClient, _ := pairedClient(test, other)
	pairedCandidate(test, otherClient, newJournal(test))
	if _, err := otherClient.RotateRecorded(test.Context(), old, next, journal); !errors.Is(err, syncflow.ErrGenerationChanged) || other.writes != 1 {
		test.Fatalf("接受不同代次: %v", err)
	}
	state, err := journal.Load(test.Context())
	if err != nil || state.Revision != before.JournalRevision {
		test.Fatalf("冲突后改变了本机配对: %v", err)
	}
}

func TestRotateRecordedFirstSyncAndPending(test *testing.T) {
	remote, pending, empty := &memoryRemote{}, newJournal(test), newJournal(test)
	client, _ := pairedClient(test, remote)
	pairedCandidate(test, client, pending)
	old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
	if _, err := client.RotateRecorded(test.Context(), old, next, pending); !errors.Is(err, syncflow.ErrRecoveryRequired) || remote.reads != 1 {
		test.Fatalf("绕过待恢复记录: %v", err)
	}
	if _, err := client.RotateRecorded(test.Context(), old, next, empty); err != nil || remote.writes != 2 {
		test.Fatalf("无基线设备换钥失败: %v", err)
	}
	if state, err := empty.Load(test.Context()); err != nil || state.Revision != "" {
		test.Fatalf("无基线设备生成了已应用记录: %v", err)
	}
}

func TestRecoveryAfterAnotherDeviceRotatesDuringPreview(test *testing.T) {
	remote, journal := &memoryRemote{}, newJournal(test)
	client, before := prepareRotation(test, remote, journal)
	old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
	plan, err := client.PrepareRecorded(test.Context(), old, syncflow.RecordedRequest{
		Enabled: true, Local: before.Baseline.Snapshot, AppliedRevision: before.JournalRevision,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	if _, err := client.Rotate(test.Context(), old, next); err != nil {
		test.Fatal(err)
	}
	if _, err := plan.Commit(test.Context(), old, nil); !errors.Is(err, syncremote.ErrConflict) {
		test.Fatalf("旧预览未被版本条件拒绝: %v", err)
	}
	request := syncflow.RecoveryRequest{Enabled: true, Journal: journal}
	if _, err := client.InspectRecovery(test.Context(), old, request); !errors.Is(err, syncproto.ErrAuthentication) {
		test.Fatalf("旧口令打开了远端密文: %v", err)
	}
	request.RemotePassphrase = next
	report, err := client.InspectRecovery(test.Context(), old, request)
	if err != nil || !report.Discard.Available() || report.RemoteState != syncflow.RecoveryRemoteDifferent {
		test.Fatalf("无法核对不同口令下的候选: %v", err)
	}
	if err := client.DiscardRecovery(test.Context(), next, request, report.Discard); !errors.Is(err, syncproto.ErrAuthentication) {
		test.Fatalf("新口令绕过了本机日志认证: %v", err)
	}
	wrong := request
	wrong.RemotePassphrase = []byte("wrong-remote-passphrase")
	if err := client.DiscardRecovery(test.Context(), old, wrong, report.Discard); !errors.Is(err, syncproto.ErrAuthentication) {
		test.Fatalf("错误远端口令仍能放弃候选: %v", err)
	}
	if err := client.DiscardRecovery(test.Context(), old, request, report.Discard); err != nil {
		test.Fatal(err)
	}
	if _, err := client.RotateRecorded(test.Context(), old, next, journal); err != nil || remote.writes != 3 {
		test.Fatalf("补齐本机口令失败或重写了远端: %v", err)
	}
	paired, err := client.ReadApplied(test.Context(), next, syncflow.AppliedRequest{Enabled: true, Journal: journal})
	if err != nil || !reflect.DeepEqual(paired.Baseline, before.Baseline) || !bytes.Equal(paired.Checkpoint, before.Checkpoint) {
		test.Fatalf("核对后丢失了原配对: %v", err)
	}
}
