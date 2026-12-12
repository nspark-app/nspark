package syncproto

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	envelope := validEnvelope()
	data, err := Encode(envelope)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, envelope) {
		t.Fatalf("decoded envelope = %+v, want %+v", decoded, envelope)
	}
	if strings.Contains(string(data), "theme") || strings.Contains(string(data), "token") {
		t.Fatalf("envelope contains plaintext payload fields: %s", data)
	}
}

func TestEnvelopeKeepsPendingAlgorithmPlaceholders(t *testing.T) {
	envelope := validEnvelope()
	envelope.KDF = PendingKDF
	envelope.AEAD = PendingAEAD
	if err := Validate(envelope); err != nil {
		t.Fatal(err)
	}
	if PendingKDF != "Argon2id" || PendingAEAD != "XChaCha20-Poly1305" {
		t.Fatal("同步算法占位符已被替换")
	}
}

func TestDecodeRejectsUnknownAndInvalidFields(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Envelope)
		suffix string
		want   error
	}{
		{name: "unknown field", suffix: `,"plaintext":"secret"`, want: ErrInvalidEnvelope},
		{name: "wrong protocol", mutate: func(value *Envelope) { value.Protocol = "other" }, want: ErrInvalidEnvelope},
		{name: "unsupported envelope version", mutate: func(value *Envelope) { value.Version = 2 }, want: ErrUnsupportedVersion},
		{name: "unsupported schema", mutate: func(value *Envelope) { value.SchemaVersion = 2 }, want: ErrUnsupportedSchema},
		{name: "invalid base64", mutate: func(value *Envelope) { value.Nonce = "%" }, want: ErrInvalidEnvelope},
		{name: "empty generation", mutate: func(value *Envelope) { value.Generation = "" }, want: ErrInvalidEnvelope},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			envelope := validEnvelope()
			if testCase.mutate != nil {
				testCase.mutate(&envelope)
			}
			data, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			if testCase.suffix != "" {
				data = []byte(strings.TrimSuffix(string(data), "}") + testCase.suffix + "}")
			}
			_, err = Decode(data)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("Decode() = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestValidateRejectsOversizedAndNonCanonicalBase64(t *testing.T) {
	tests := []struct {
		name     string
		envelope Envelope
	}{
		{
			name:     "nonce contains whitespace",
			envelope: func() Envelope { value := validEnvelope(); value.Nonce = "AQI=\n"; return value }(),
		},
		{
			name:     "ciphertext is empty",
			envelope: func() Envelope { value := validEnvelope(); value.Ciphertext = ""; return value }(),
		},
		{
			name:     "generation contains nul",
			envelope: func() Envelope { value := validEnvelope(); value.Generation = "generation\x00"; return value }(),
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if err := Validate(testCase.envelope); !errors.Is(err, ErrInvalidEnvelope) {
				t.Fatalf("Validate() = %v, want ErrInvalidEnvelope", err)
			}
		})
	}
}

func TestEncodeRejectsEnvelopeBeforeMarshalling(t *testing.T) {
	envelope := validEnvelope()
	envelope.Protocol = ""
	if _, err := Encode(envelope); !errors.Is(err, ErrInvalidEnvelope) {
		t.Fatalf("Encode() = %v, want ErrInvalidEnvelope", err)
	}
}

func validEnvelope() Envelope {
	return Envelope{
		Protocol: ProtocolName, Version: CurrentVersion, SchemaVersion: CurrentSchemaVersion,
		KDF: "pending-kdf", AEAD: "pending-aead",
		Salt:       base64.StdEncoding.EncodeToString([]byte("salt")),
		Nonce:      base64.StdEncoding.EncodeToString([]byte("nonce")),
		Ciphertext: base64.StdEncoding.EncodeToString([]byte("authenticated ciphertext")),
		Generation: "generation-1",
	}
}
