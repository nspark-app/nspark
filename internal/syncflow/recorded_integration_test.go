//go:build windows && integration

package syncflow_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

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
