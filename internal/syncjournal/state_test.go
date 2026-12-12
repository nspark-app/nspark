package syncjournal

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

const (
	testProfile  = "abcdefghijklmnopqrstuvwxyz"
	testRevision = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
)

func testEnvelope(test testing.TB, generation string) jsontext.Value {
	test.Helper()
	data, err := syncproto.Encode(syncproto.Envelope{
		Protocol: syncproto.ProtocolName, Version: syncproto.CurrentVersion, SchemaVersion: 2,
		KDF: "test-only", AEAD: "test-only", Salt: "AQ==", Nonce: "Ag==", Ciphertext: "Aw==", Generation: generation,
	})
	if err != nil {
		test.Fatal(err)
	}
	return data
}

func testPending(test testing.TB) Pending {
	test.Helper()
	return Pending{
		Before: testEnvelope(test, "generation-1"), Candidate: testEnvelope(test, "generation-1"), RequireAbsent: true,
	}
}

func TestStateRoundTrip(test *testing.T) {
	test.Parallel()
	pending := testPending(test)
	for _, testCase := range []struct {
		name  string
		state State
	}{
		{name: "empty", state: State{Revision: testRevision}},
		{name: "pending", state: State{Revision: testRevision, Pending: &pending}},
		{name: "baseline", state: State{Revision: testRevision, Baseline: testEnvelope(test, "generation-1")}},
		{name: "paired baseline", state: State{
			Revision: testRevision, Baseline: testEnvelope(test, "generation-1"), Checkpoint: testEnvelope(test, "generation-1"),
		}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			data, err := encodeState(testProfile, testCase.state)
			if err != nil {
				test.Fatal(err)
			}
			decoded, err := decodeState(testProfile, data)
			if err != nil || !reflect.DeepEqual(decoded, testCase.state) {
				test.Fatalf("round trip = %+v, %v", decoded, err)
			}
		})
	}
}

func TestStateCloneOwnsEnvelopes(test *testing.T) {
	pending := testPending(test)
	state := State{Revision: testRevision, Baseline: pending.Before.Clone(), Checkpoint: pending.Before.Clone(), Pending: &pending}
	want := state.Clone()
	cloned := state.Clone()
	clear(cloned.Baseline)
	clear(cloned.Checkpoint)
	clear(cloned.Pending.Before)
	clear(cloned.Pending.Candidate)
	cloned.Pending.ConfirmedVersion = "changed"
	if !reflect.DeepEqual(state, want) {
		test.Fatal("clone aliases source")
	}
}

func TestStateRejectsInvalidFields(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name   string
		mutate func(*document)
	}{
		{name: "wrong format", mutate: func(value *document) { value.Format = "other" }},
		{name: "unknown version", mutate: func(value *document) { value.Version++ }},
		{name: "wrong profile", mutate: func(value *document) { value.Profile = strings.Repeat("a", 26) }},
		{name: "uppercase profile", mutate: func(value *document) { value.Profile = testRevision }},
		{name: "short profile", mutate: func(value *document) { value.Profile = "abc" }},
		{name: "missing revision", mutate: func(value *document) { value.State.Revision = "" }},
		{name: "invalid revision", mutate: func(value *document) { value.State.Revision = strings.Repeat("0", 26) }},
		{name: "null before", mutate: func(value *document) { value.State.Pending.Before = nil }},
		{name: "null candidate", mutate: func(value *document) { value.State.Pending.Candidate = nil }},
		{name: "plaintext", mutate: func(value *document) { value.State.Pending.Candidate = []byte(`{"theme":"dark"}`) }},
		{name: "empty envelope", mutate: func(value *document) { value.State.Pending.Candidate = []byte(`{}`) }},
		{name: "array baseline", mutate: func(value *document) { value.State.Baseline = []byte(`[]`) }},
		{name: "orphan checkpoint", mutate: func(value *document) { value.State.Checkpoint = testEnvelope(test, "generation-1") }},
		{name: "plaintext checkpoint", mutate: func(value *document) {
			value.State.Baseline = value.State.Pending.Before.Clone()
			value.State.Checkpoint = []byte(`{"name":"private"}`)
		}},
		{name: "empty checkpoint object", mutate: func(value *document) {
			value.State.Baseline = value.State.Pending.Before.Clone()
			value.State.Checkpoint = []byte(`{}`)
		}},
		{name: "checkpoint generation mismatch", mutate: func(value *document) {
			value.State.Baseline = value.State.Pending.Before.Clone()
			value.State.Checkpoint = testEnvelope(test, "other")
		}},
		{name: "checkpoint schema mismatch", mutate: func(value *document) {
			value.State.Baseline = value.State.Pending.Before.Clone()
			value.State.Checkpoint = bytes.ReplaceAll(value.State.Pending.Before, []byte(`"schemaVersion":2`), []byte(`"schemaVersion":3`))
		}},
		{name: "different generation", mutate: func(value *document) {
			value.State.Pending.Candidate = testEnvelope(test, "other")
		}},
		{name: "different baseline", mutate: func(value *document) { value.State.Baseline = testEnvelope(test, "other") }},
		{name: "different schema", mutate: func(value *document) {
			value.State.Pending.Candidate = bytes.ReplaceAll(value.State.Pending.Candidate, []byte(`"schemaVersion":2`), []byte(`"schemaVersion":3`))
		}},
		{name: "absent with version", mutate: func(value *document) { value.State.Pending.ExpectedVersion = `"v1"` }},
		{name: "update without version", mutate: func(value *document) { value.State.Pending.RequireAbsent = false }},
		{name: "invalid version", mutate: func(value *document) { value.State.Pending.ConfirmedVersion = "secret\n" }},
		{name: "version too long", mutate: func(value *document) { value.State.Pending.ConfirmedVersion = strings.Repeat("a", 1025) }},
		{name: "envelope too large", mutate: func(value *document) {
			value.State.Pending.Candidate = bytes.ReplaceAll(value.State.Pending.Candidate, []byte(`Aw==`), bytes.Repeat([]byte("Aw=="), syncproto.MaxSealedBytes/4+1))
		}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			pending := testPending(test)
			value := document{Format: format, Version: 1, Profile: testProfile, State: State{Revision: testRevision, Pending: &pending}}
			testCase.mutate(&value)
			data, err := json.Marshal(value)
			if err != nil {
				test.Fatal(err)
			}
			if _, err := decodeState(testProfile, data); !errors.Is(err, ErrInvalidState) {
				test.Fatalf("decode = %v", err)
			}
		})
	}
}

func TestStateRejectsMalformedDocument(test *testing.T) {
	test.Parallel()
	valid, err := encodeState(testProfile, State{Revision: testRevision})
	if err != nil {
		test.Fatal(err)
	}
	for _, testCase := range []struct {
		name string
		data []byte
	}{
		{name: "empty"},
		{name: "null", data: []byte("null")},
		{name: "partial", data: valid[:len(valid)-1]},
		{name: "extra value", data: append(bytes.Clone(valid), valid...)},
		{name: "unknown member", data: bytes.Replace(valid, []byte(`"state":`), []byte(`"unknown":true,"state":`), 1)},
		{name: "duplicate member", data: bytes.Replace(valid, []byte(`"state":`), []byte(`"state":null,"state":`), 1)},
		{name: "missing pending", data: bytes.Replace(valid, []byte(`,"pending":null`), nil, 1)},
		{name: "unknown state member", data: bytes.Replace(valid, []byte(`"pending":null`), []byte(`"pending":null,"other":null`), 1)},
		{name: "oversize", data: bytes.Repeat([]byte(" "), maxStateBytes+1)},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			if _, err := decodeState(testProfile, testCase.data); !errors.Is(err, ErrInvalidState) {
				test.Fatalf("decode = %v", err)
			}
		})
	}
}

func FuzzDecodeState(fuzz *testing.F) {
	data, err := encodeState(testProfile, State{Revision: testRevision})
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(data)
	pending := testPending(fuzz)
	data, err = encodeState(testProfile, State{Revision: testRevision, Pending: &pending})
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(data)
	fuzz.Fuzz(func(test *testing.T, data []byte) {
		state, err := decodeState(testProfile, data)
		if err != nil {
			return
		}
		encoded, err := encodeState(testProfile, state)
		if err != nil {
			test.Fatal(err)
		}
		decoded, err := decodeState(testProfile, encoded)
		if err != nil || !reflect.DeepEqual(state, decoded) {
			test.Fatal("accepted state does not round trip")
		}
	})
}
