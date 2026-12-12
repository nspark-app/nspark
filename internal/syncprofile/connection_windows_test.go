package syncprofile

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

type credentialFunc func(string) ([]byte, error)

func (read credentialFunc) Get(id string) ([]byte, error) { return read(id) }

type transportFunc func(*http.Request) (*http.Response, error)

func (roundTrip transportFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

type testCheckpointCodec struct{ *syncpayload.Codec }

func (testCheckpointCodec) ValidateCheckpoint(_ syncmerge.Snapshot, data []byte) error {
	checkpoint, err := syncinventory.DecodeCheckpoint(data)
	if err != nil {
		return err
	}
	return checkpoint.CheckBaseline(syncmerge.Snapshot{})
}

func connectionOptions(test *testing.T, profile *Profile, client *http.Client) ConnectOptions {
	test.Helper()
	payload, err := syncpayload.New(2, &jsonschema.Schema{
		Type: "object", Required: []string{"preferences"},
		Properties: map[string]*jsonschema.Schema{
			"preferences": {Properties: map[string]*jsonschema.Schema{
				"tombstone": {Const: jsonschema.Ptr(any(false))},
				"fields": {Type: "object", Properties: map[string]*jsonschema.Schema{
					"appearance": {Type: "string", Enum: []any{"light", "dark"}},
				}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}},
			}},
		}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	})
	if err != nil {
		test.Fatal(err)
	}
	codec := testCheckpointCodec{Codec: payload}
	return ConnectOptions{
		Enabled: true, Codec: codec, HTTPClient: client,
		Credentials: credentialFunc(func(id string) ([]byte, error) {
			if id != profile.ID() {
				test.Error("read access credential belonging to another profile")
			}
			return []byte("test-only-access-secret"), nil
		}),
	}
}

func localSnapshot(test *testing.T) syncmerge.Snapshot {
	test.Helper()
	return syncmerge.Snapshot{"preferences": {ID: "preferences", Fields: map[string]jsontext.Value{
		"appearance": jsontext.Value(`"dark"`),
	}}}
}

func TestConnectRejectsDisabledMissingAndInvalidCredentials(test *testing.T) {
	test.Parallel()
	profile := createProfile(test, test.TempDir())
	var requests atomic.Int32
	client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, errors.New("unexpected network request")
	})}
	options := connectionOptions(test, profile, client)
	for _, testCase := range []struct {
		name   string
		secret []byte
		err    error
	}{
		{name: "not found", err: synccredential.ErrNotFound},
		{name: "backend error", secret: []byte("private"), err: errors.New("private backend error")},
		{name: "empty", secret: []byte{}},
		{name: "oversized", secret: bytes.Repeat([]byte("a"), synccredential.MaxSecretBytes+1)},
		{name: "invalid utf8", secret: []byte{0xff}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			secret := bytes.Clone(testCase.secret)
			options.Credentials = credentialFunc(func(id string) ([]byte, error) {
				if id != profile.ID() {
					test.Fatal("credential identity changed")
				}
				return secret, testCase.err
			})
			if connection, err := profile.Connect(test.Context(), options); !errors.Is(err, ErrCredential) || connection != nil {
				test.Fatalf("invalid credential accepted: %v", err)
			}
			if !bytes.Equal(secret, make([]byte, len(secret))) {
				test.Fatal("credential bytes not cleared")
			}
		})
	}
	reads := 0
	options.Credentials = credentialFunc(func(string) ([]byte, error) { reads++; return []byte("unused"), nil })
	options.Enabled = false
	if _, err := profile.Connect(test.Context(), options); !errors.Is(err, syncflow.ErrDisabled) {
		test.Fatal(err)
	}
	options.Enabled = true
	options.Codec = nil
	if _, err := profile.Connect(test.Context(), options); !errors.Is(err, syncflow.ErrInvalidConfig) {
		test.Fatal(err)
	}
	if reads != 0 || requests.Load() != 0 {
		test.Fatal("invalid connection read credentials or contacted network")
	}
}

func TestConnectBindsCredentialAndDoesNotContactNetwork(test *testing.T) {
	test.Parallel()
	profile := createProfile(test, test.TempDir())
	secret := []byte("test-only-access-secret")
	options := connectionOptions(test, profile, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		test.Error("connecting/read-applied unexpectedly contacted remote")
		return nil, errors.New("unexpected network request")
	})})
	options.Credentials = credentialFunc(func(id string) ([]byte, error) {
		if id != profile.ID() {
			test.Fatal("credential ID mismatch")
		}
		return secret, nil
	})
	connection, err := profile.Connect(test.Context(), options)
	if err != nil {
		test.Fatal(err)
	}
	if !bytes.Equal(secret, make([]byte, len(secret))) {
		test.Fatal("credential bytes retained")
	}
	state, err := connection.ReadApplied(test.Context(), []byte("test-only-passphrase"))
	if err != nil || state.Baseline != nil || state.JournalRevision != "" {
		test.Fatalf("initial state: %v", err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	if _, err := connection.ReadApplied(test.Context(), nil); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
	if _, err := connection.Prepare(test.Context(), nil, syncflow.RecordedRequest{}); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
	if _, err := connection.InspectRecovery(test.Context(), nil); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
	if _, err := connection.CompleteApplied(test.Context(), nil, "", nil); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
}

func TestConnectionCloseCancelsAndWaitsForRead(test *testing.T) {
	test.Parallel()
	profile := createProfile(test, test.TempDir())
	entered := make(chan struct{})
	client := &http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
		close(entered)
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	connection, err := profile.Connect(test.Context(), connectionOptions(test, profile, client))
	if err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	local := localSnapshot(test)
	go func() {
		_, err := connection.Prepare(ctx, []byte("test-only-passphrase"), syncflow.RecordedRequest{Enabled: true, Local: local})
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		test.Fatal("remote read did not start")
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		test.Fatalf("close did not cancel remote read: %v", err)
	}
}

func TestConnectionWaitsForUncancelableCredentialRead(test *testing.T) {
	test.Parallel()
	profile := createProfile(test, test.TempDir())
	options := connectionOptions(test, profile, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	options.Credentials = credentialFunc(func(string) ([]byte, error) {
		close(entered)
		<-release
		return []byte("test-only-access-secret"), nil
	})
	connected := make(chan error, 1)
	go func() { _, err := profile.Connect(test.Context(), options); connected <- err }()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- profile.Close() }()
	<-profile.ctx.Done()
	select {
	case <-closed:
		test.Error("close released profile before credential operation ended")
	default:
	}
	close(release)
	if err := <-connected; !errors.Is(err, context.Canceled) {
		test.Fatalf("canceled connection returned a client: %v", err)
	}
	if err := <-closed; err != nil {
		test.Fatal(err)
	}
}

func TestPlanCannotWriteAfterProfileChangeOrClose(test *testing.T) {
	for _, closeProfile := range []bool{false, true} {
		name := "changed"
		if closeProfile {
			name = "closed"
		}
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			profile := createProfile(test, directory)
			var writes atomic.Int32
			client := &http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodGet {
					writes.Add(1)
				}
				username, password, ok := request.BasicAuth()
				if !ok || username != webDAVTarget().Username || password != "test-only-access-secret" {
					test.Error("request did not use fixed profile credential")
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			})}
			connection, err := profile.Connect(test.Context(), connectionOptions(test, profile, client))
			if err != nil {
				test.Fatal(err)
			}
			plan, err := connection.Prepare(test.Context(), []byte("test-only-passphrase"), syncflow.RecordedRequest{
				Enabled: true, Local: localSnapshot(test),
			})
			if err != nil {
				test.Fatal(err)
			}
			defer plan.Discard()
			preview, err := plan.Preview()
			if err != nil || preview.Generation == "" {
				test.Fatal("preview unavailable")
			}
			want := ErrChanged
			if closeProfile {
				want = ErrClosed
				if err := profile.Close(); err != nil {
					test.Fatal(err)
				}
			} else {
				_, replacement := testDocument(test)
				if err := os.WriteFile(filepath.Join(directory, profileFilename), replacement, 0o600); err != nil {
					test.Fatal(err)
				}
			}
			if _, err := plan.Commit(test.Context(), []byte("test-only-passphrase"), nil); !errors.Is(err, want) {
				test.Fatal(err)
			}
			if writes.Load() != 0 {
				test.Fatal("invalidated profile wrote remote")
			}
			if _, err := os.Stat(filepath.Join(directory, "state.json")); !errors.Is(err, os.ErrNotExist) {
				test.Fatal("invalidated profile staged recovery transaction")
			}
		})
	}
}

func TestNilConnectionAndPlan(test *testing.T) {
	var connection *Connection
	if _, err := connection.ReadApplied(test.Context(), nil); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
	var plan *Plan
	if _, err := plan.Preview(); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatal(err)
	}
	if _, err := plan.Commit(test.Context(), nil, nil); !errors.Is(err, syncflow.ErrConsumed) {
		test.Fatal(err)
	}
	if err := plan.Discard(); err != nil {
		test.Fatal(err)
	}
}

// HTTP 在读取响应时观察到取消不能证明提交结果，关闭后仍必须保留待核对候选。
func TestProfileClosePreservesUncertainRemoteWrite(test *testing.T) {
	directory := test.TempDir()
	profile := createProfile(test, directory)
	entered := make(chan struct{})
	client := &http.Client{Transport: transportFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			return nil, err
		}
		close(entered)
		<-request.Context().Done()
		return &http.Response{
			StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader("")),
			Header: http.Header{"Etag": []string{`"confirmed-before-close"`}},
		}, nil
	})}
	connection, err := profile.Connect(test.Context(), connectionOptions(test, profile, client))
	if err != nil {
		test.Fatal(err)
	}
	plan, err := connection.Prepare(test.Context(), []byte("test-only-passphrase"), syncflow.RecordedRequest{
		Enabled: true, Local: localSnapshot(test),
	})
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	type outcome struct {
		result syncflow.CommitResult
		err    error
	}
	committed := make(chan outcome, 1)
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	go func() {
		result, err := plan.Commit(ctx, []byte("test-only-passphrase"), nil)
		committed <- outcome{result: result, err: err}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		test.Fatal("commit never reached remote")
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	actual := <-committed
	if !errors.Is(actual.err, syncflow.ErrRecoveryRequired) || !errors.Is(actual.err, syncflow.ErrCommitUncertain) ||
		actual.result.RecoveryRevision != "" {
		test.Fatalf("canceled HTTP write was reported as confirmed: %v", actual.err)
	}
	reopened, err := Open(test.Context(), directory)
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	state, err := reopened.journal.Load(test.Context())
	if err != nil || state.Pending == nil || state.Pending.ConfirmedVersion != "" ||
		len(state.Pending.Candidate) == 0 || len(state.Pending.Before) == 0 || len(state.Baseline) != 0 {
		test.Fatalf("close lost recovery evidence or advanced baseline: %v", err)
	}
}
