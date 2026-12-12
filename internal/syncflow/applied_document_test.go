package syncflow

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

func TestAppliedDocumentRejectsMalformedMetadata(test *testing.T) {
	test.Parallel()
	valid, err := json.Marshal(appliedDocument{
		Format: "nspark.sync.applied", Version: 1, Profile: "abcdefghijklmnopqrstuvwxyz",
		Baseline: strings.Repeat("a", 64), Data: []byte(`{"format":"domain-specific"}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"empty":      nil,
		"null":       []byte("null"),
		"truncated":  valid[:len(valid)-1],
		"oversized":  bytes.Repeat([]byte(" "), syncproto.MaxPlaintextBytes+1),
		"unknown":    bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":1,"unknown":true`), 1),
		"duplicate":  bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		"version":    bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":2`), 1),
		"profile":    bytes.Replace(valid, []byte("abcdefghijklmnopqrstuvwxyz"), []byte("private-token"), 1),
		"digest":     bytes.Replace(valid, []byte(strings.Repeat("a", 64)), []byte("changed"), 1),
		"domain":     bytes.Replace(valid, []byte("nspark.sync.applied"), []byte("nspark.sync.payload"), 1),
		"null data":  bytes.Replace(valid, []byte(`{"format":"domain-specific"}`), []byte(`null`), 1),
		"array data": bytes.Replace(valid, []byte(`{"format":"domain-specific"}`), []byte(`[]`), 1),
	} {
		test.Run(name, func(test *testing.T) {
			if _, err := decodeAppliedDocument(data); !errors.Is(err, ErrInvalidCheckpoint) {
				test.Fatalf("malformed metadata accepted: %v", err)
			}
		})
	}
}

func FuzzAppliedDocument(fuzz *testing.F) {
	valid, err := json.Marshal(appliedDocument{
		Format: "nspark.sync.applied", Version: 1, Profile: "abcdefghijklmnopqrstuvwxyz",
		Baseline: strings.Repeat("a", 64), Data: []byte(`{"format":"domain-specific"}`),
	})
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(valid)
	fuzz.Add([]byte(`{}`))
	fuzz.Fuzz(func(test *testing.T, data []byte) {
		document, err := decodeAppliedDocument(data)
		if err != nil {
			return
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			test.Fatal(err)
		}
		decoded, err := decodeAppliedDocument(encoded)
		if err != nil {
			test.Fatal(err)
		}
		if err := document.Data.Compact(); err != nil {
			test.Fatal(err)
		}
		if !reflect.DeepEqual(document, decoded) {
			test.Fatal("accepted local envelope cannot round trip")
		}
	})
}
