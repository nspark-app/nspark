//go:build windows && integration

package syncflow_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

// 通过管道交付候选密文，模拟远端写入独立于本机日志和进程的生命周期。
func TestRecordedCrashChild(test *testing.T) {
	directory := os.Getenv(syncChildDirectory)
	if directory == "" {
		return
	}
	store, err := syncjournal.Open(directory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer store.Close()
	remote := &observedRemote{memoryRemote: &memoryRemote{}}
	stage := os.Getenv(syncChildStage)
	switch stage {
	case "staged":
		remote.beforeWrite = func(candidate []byte, _ syncremote.WriteOptions) {
			test.Fatal(pauseSyncChild(candidate))
		}
	case "uploaded":
		remote.afterWrite = func(result syncremote.Object) (syncremote.Object, error) {
			return result, pauseSyncChild(remote.object.Data)
		}
	case "confirmed", "completed":
	default:
		test.Fatal("未知同步断点")
	}
	client, codec := pairedClient(test, remote)
	committed := pairedCandidate(test, client, store)
	if stage == "completed" {
		_, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
			Enabled: true, Journal: store, ExpectedRevision: committed.RecoveryRevision,
			Checkpoint: pairedCheckpoint(test, codec, committed.Snapshot),
		})
		if err != nil {
			test.Fatal(err)
		}
	}
	test.Fatal(pauseSyncChild(remote.object.Data))
}

func TestRecordedRecoveryAfterForcedTermination(test *testing.T) {
	for _, stage := range []string{"staged", "uploaded", "confirmed", "completed"} {
		test.Run(stage, func(test *testing.T) {
			directory := test.TempDir()
			sealed := interruptSyncChild(test, "TestRecordedCrashChild", directory, stage)
			remote := &memoryRemote{}
			if stage != "staged" {
				remote.exists = true
				remote.object = syncremote.Object{Version: "-next", Data: sealed}
			}
			client, codec := pairedClient(test, remote)
			store, err := syncjournal.Open(directory, appliedProfile)
			if err != nil {
				test.Fatal(err)
			}
			defer store.Close()
			ctx, passphrase := test.Context(), []byte(testPassphrase)
			state, err := store.Load(ctx)
			if err != nil {
				test.Fatal(err)
			}
			request := syncflow.RecoveryRequest{Enabled: true, Journal: store}
			applied := syncflow.AppliedRequest{Enabled: true, Journal: store}
			if stage != "completed" {
				if state.Pending == nil || !bytes.Equal(state.Pending.Candidate, sealed) ||
					(state.Pending.ConfirmedVersion != "") != (stage == "confirmed") || state.Baseline != nil || state.Checkpoint != nil {
					test.Fatal("重启后候选、回执或基线与中断阶段不一致")
				}
				if _, err := client.ReadApplied(ctx, passphrase, applied); !errors.Is(err, syncflow.ErrRecoveryRequired) {
					test.Fatalf("恢复前未阻止新同步：%v", err)
				}
				report, err := client.InspectRecovery(ctx, passphrase, request)
				if err != nil || report.JournalRevision != state.Revision || remote.writes != 0 {
					test.Fatalf("恢复核对异常：%v", err)
				}
				if stage == "staged" {
					if report.RemoteState != syncflow.RecoveryRemoteMissing || !report.Discard.Available() {
						test.Fatal("未写入的首次候选应允许明确放弃")
					}
					if err := client.DiscardRecovery(ctx, passphrase, request, report.Discard); err != nil {
						test.Fatal(err)
					}
					original, err := client.ReadApplied(ctx, passphrase, applied)
					if err != nil || original.Baseline != nil || original.Checkpoint != nil || remote.writes != 0 {
						test.Fatalf("放弃候选后错误推进了基线或写入远端：%v", err)
					}
					return
				}
				if report.RemoteState != syncflow.RecoveryRemoteCandidate || report.Discard.Available() {
					test.Fatal("已上传的候选未被识别")
				}
				revision, err := client.ConfirmRecovery(ctx, passphrase, request, report.JournalRevision)
				if err != nil || (revision == state.Revision) != (stage == "confirmed") {
					test.Fatalf("补记回执异常：%v", err)
				}
				if _, err := client.CompleteApplied(ctx, passphrase, syncflow.CompleteAppliedRequest{
					Enabled: true, Journal: store, ExpectedRevision: revision,
					Checkpoint: pairedCheckpoint(test, codec, report.Candidate),
				}); err != nil {
					test.Fatal(err)
				}
			}
			final, err := store.Load(ctx)
			if err != nil || final.Pending != nil || !bytes.Equal(final.Baseline, sealed) || remote.writes != 0 {
				test.Fatalf("恢复后未发布原候选或重复上传：%v", err)
			}
			restored, err := client.ReadApplied(ctx, passphrase, applied)
			if err != nil || restored.Baseline == nil || !bytes.Equal(restored.Checkpoint, pairedCheckpoint(test, codec, restored.Baseline.Snapshot)) {
				test.Fatalf("检查点与共同基线不匹配：%v", err)
			}
		})
	}
}

func TestRecordedWebDAVFailureRecoversAfterJournalReopen(test *testing.T) {
	directory := test.TempDir()
	firstStore, err := syncjournal.Open(directory, "abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		test.Fatal(err)
	}
	defer firstStore.Close()
	var mutex sync.Mutex
	var data []byte
	writes := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		switch request.Method {
		case http.MethodGet:
			if data == nil {
				writer.WriteHeader(http.StatusNotFound)
				return
			}
			writer.Header().Set("ETag", `"v1"`)
			_, _ = writer.Write(data)
		case http.MethodPut:
			if data != nil || request.Header.Get("If-None-Match") != "*" {
				writer.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			body, err := io.ReadAll(io.LimitReader(request.Body, syncproto.MaxSealedBytes+1))
			if err != nil || len(body) > syncproto.MaxSealedBytes {
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			state, err := firstStore.Load(request.Context())
			if err != nil || state.Pending == nil || !bytes.Equal(body, state.Pending.Candidate) {
				test.Error("network write was not preceded by durable candidate")
				writer.WriteHeader(http.StatusInternalServerError)
				return
			}
			data = bytes.Clone(body)
			writes++
			writer.WriteHeader(http.StatusServiceUnavailable)
		default:
			writer.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	remote, err := syncremote.NewWebDAV(server.URL+"/sync.json", "", "", server.Client())
	if err != nil {
		test.Fatal(err)
	}
	plan := prepareRecorded(test, remote, firstStore)
	if _, err := plan.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncflow.ErrCommitUncertain) {
		test.Fatalf("failed acknowledgement = %v", err)
	}
	if err := firstStore.Close(); err != nil {
		test.Fatal(err)
	}
	reopened, err := syncjournal.Open(directory, "abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	before, err := reopened.Load(test.Context())
	if err != nil || before.Pending == nil || before.Pending.ConfirmedVersion != "" {
		test.Fatalf("restart lost unconfirmed evidence: %v", err)
	}
	report, err := testClient(test, remote).InspectRecovery(test.Context(), []byte(testPassphrase), syncflow.RecoveryRequest{
		Enabled: true, Journal: reopened,
	})
	if err != nil || report.RemoteState != syncflow.RecoveryRemoteCandidate || report.RemoteVersion != `"v1"` {
		test.Fatalf("remote reread = %+v, %v", report, err)
	}
	after, err := reopened.Load(test.Context())
	if err != nil || !reflect.DeepEqual(before, after) {
		test.Fatal("inspection changed recovery state")
	}
	mutex.Lock()
	actualWrites := writes
	mutex.Unlock()
	if actualWrites != 1 {
		test.Fatalf("recovery retried upload: %d", actualWrites)
	}
}
