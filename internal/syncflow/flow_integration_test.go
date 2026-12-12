//go:build integration

package syncflow_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

func TestWebDAVEncryptedPreferencesMergeAndVersionConflict(test *testing.T) {
	var mutex sync.Mutex
	var data []byte
	revision := 0
	rejections := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		username, password, ok := request.BasicAuth()
		if !ok || username != "local-test-user" || password != "local-test-credential" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		mutex.Lock()
		defer mutex.Unlock()
		etag := fmt.Sprintf(`"revision-%d"`, revision)
		switch request.Method {
		case http.MethodGet:
			if revision == 0 {
				writer.WriteHeader(http.StatusNotFound)
				return
			}
			writer.Header().Set("ETag", etag)
			_, _ = writer.Write(data)
		case http.MethodPut:
			create := revision == 0 && request.Header.Get("If-None-Match") == "*"
			update := revision != 0 && request.Header.Get("If-Match") == etag
			if !create && !update {
				rejections++
				writer.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			body, err := io.ReadAll(io.LimitReader(request.Body, syncproto.MaxSealedBytes+1))
			if err != nil || len(body) > syncproto.MaxSealedBytes {
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			if bytes.Contains(body, []byte(testPassphrase)) || bytes.Contains(body, []byte(`"appearance":"dark"`)) {
				test.Error("HTTP body contains sync passphrase or plaintext preferences")
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			data = bytes.Clone(body)
			revision++
			writer.Header().Set("ETag", fmt.Sprintf(`"revision-%d"`, revision))
			writer.WriteHeader(http.StatusCreated)
		default:
			writer.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	remote, err := syncremote.NewWebDAV(server.URL+"/nspark.json", "local-test-user", "local-test-credential", server.Client())
	if err != nil {
		test.Fatal(err)
	}
	client := testClient(test, remote)
	first, err := client.Prepare(test.Context(), []byte(testPassphrase), syncflow.Request{
		Enabled: true, Local: preferenceSnapshot(test, map[string]string{"appearance": "dark"}),
	})
	if err != nil {
		test.Fatal(err)
	}
	defer first.Discard()
	initial, err := first.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil {
		test.Fatal(err)
	}
	baseline := &syncflow.Baseline{Generation: initial.Generation, Snapshot: initial.Snapshot}
	requestA := syncflow.Request{Enabled: true, Baseline: baseline,
		Local: preferenceSnapshot(test, map[string]string{"appearance": "dark", "appearance.material": "mica"})}
	requestB := syncflow.Request{Enabled: true, Baseline: baseline,
		Local: preferenceSnapshot(test, map[string]string{"appearance": "light"})}
	planA, err := client.Prepare(test.Context(), []byte(testPassphrase), requestA)
	if err != nil {
		test.Fatal(err)
	}
	defer planA.Discard()
	planB, err := client.Prepare(test.Context(), []byte(testPassphrase), requestB)
	if err != nil {
		test.Fatal(err)
	}
	defer planB.Discard()
	if _, err := planB.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
		test.Fatal(err)
	}
	if _, err := planA.Commit(test.Context(), []byte(testPassphrase), nil); !errors.Is(err, syncremote.ErrConflict) {
		test.Fatalf("stale preview overwrote newer remote: %v", err)
	}
	reloaded, err := client.Prepare(test.Context(), []byte(testPassphrase), requestA)
	if err != nil {
		test.Fatal(err)
	}
	defer reloaded.Discard()
	preview, err := reloaded.Preview()
	if err != nil || len(preview.Conflicts) != 0 {
		test.Fatalf("independent fields should merge after reloading: %v", err)
	}
	if _, err := reloaded.Commit(test.Context(), []byte(testPassphrase), nil); err != nil {
		test.Fatal(err)
	}
	mutex.Lock()
	object := syncremote.Object{Version: fmt.Sprintf(`"revision-%d"`, revision), Data: bytes.Clone(data)}
	actualRejections := rejections
	mutex.Unlock()
	values := remoteValues(test, object)
	if !maps.Equal(values, map[string]string{"appearance": "light", "appearance.material": "mica"}) || actualRejections != 1 {
		test.Fatal("full encrypted adapter flow lost a device's independent change")
	}
}
