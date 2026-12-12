package syncproto

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"maps"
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
}

func TestEnvelopeTreatsAlgorithmAndPayloadSchemaAsOpaque(t *testing.T) {
	envelope := validEnvelope()
	envelope.KDF = "test-kdf-not-supported"
	envelope.AEAD = "test-aead-not-supported"
	envelope.SchemaVersion = 42
	data, err := Encode(envelope)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(data)
	if err != nil || decoded != envelope {
		t.Fatalf("codec should preserve identifiers without claiming support: %+v, %v", decoded, err)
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
		{name: "zero schema", mutate: func(value *Envelope) { value.SchemaVersion = 0 }, want: ErrInvalidEnvelope},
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

func TestValidateRejectsInvalidFields(t *testing.T) {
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

func TestDecodeRequiresEveryFieldWithCorrectType(t *testing.T) {
	data, err := Encode(validEnvelope())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for field := range fields {
		for _, mode := range []string{"missing", "null", "array"} {
			t.Run(field+"/"+mode, func(test *testing.T) {
				candidate := maps.Clone(fields)
				switch mode {
				case "missing":
					delete(candidate, field)
				case "null":
					candidate[field] = nil
				case "array":
					candidate[field] = []any{}
				}
				encoded, err := json.Marshal(candidate)
				if err != nil {
					test.Fatal(err)
				}
				decoded, err := Decode(encoded)
				if !errors.Is(err, ErrInvalidEnvelope) || decoded != (Envelope{}) {
					test.Fatalf("Decode() = %+v, %v", decoded, err)
				}
			})
		}
	}
}

func TestDecodeRejectsMalformedJSONWithoutEchoingInput(t *testing.T) {
	encoded, err := Encode(validEnvelope())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"empty": "", "null": "null", "array": "[]", "trailing data": string(encoded) + "{}",
		"duplicate field":   strings.TrimSuffix(string(encoded), "}") + `,"kdf":"sensitive-input"}`,
		"unknown field":     strings.TrimSuffix(string(encoded), "}") + `,"sensitive-input":"private-data"}`,
		"invalid syntax":    `{"sensitive-input":"private-data"`,
		"fractional schema": strings.Replace(string(encoded), `"schemaVersion":1`, `"schemaVersion":1.5`, 1),
		"overflow schema":   strings.Replace(string(encoded), `"schemaVersion":1`, `"schemaVersion":4294967296`, 1),
	}
	for name, data := range cases {
		t.Run(name, func(test *testing.T) {
			decoded, err := Decode([]byte(data))
			if !errors.Is(err, ErrInvalidEnvelope) || decoded != (Envelope{}) {
				test.Fatalf("Decode() = %+v, %v", decoded, err)
			}
			if strings.Contains(err.Error(), "sensitive-input") || strings.Contains(err.Error(), "private-data") {
				test.Fatalf("error exposes input: %v", err)
			}
		})
	}
}

func TestEnvelopeMetadataLimits(t *testing.T) {
	envelope := validEnvelope()
	envelope.KDF = strings.Repeat("k", maxAlgorithmChars)
	envelope.AEAD = strings.Repeat("a", maxAlgorithmChars)
	envelope.Generation = strings.Repeat("g", maxGenerationChars)
	envelope.Salt = base64.StdEncoding.EncodeToString(make([]byte, maxSaltDecodedBytes))
	envelope.Nonce = base64.StdEncoding.EncodeToString(make([]byte, maxNonceDecodedBytes))
	if _, err := Encode(envelope); err != nil {
		t.Fatalf("exact metadata boundaries: %v", err)
	}
	cases := map[string]func(*Envelope){
		"long kdf":        func(value *Envelope) { value.KDF += "k" },
		"long aead":       func(value *Envelope) { value.AEAD += "a" },
		"long generation": func(value *Envelope) { value.Generation += "g" },
		"long salt": func(value *Envelope) {
			value.Salt = base64.StdEncoding.EncodeToString(make([]byte, maxSaltDecodedBytes+1))
		},
		"long nonce": func(value *Envelope) {
			value.Nonce = base64.StdEncoding.EncodeToString(make([]byte, maxNonceDecodedBytes+1))
		},
		"invalid utf8":        func(value *Envelope) { value.KDF = string([]byte{0xff}) },
		"space in identifier": func(value *Envelope) { value.AEAD = " invalid" },
		"control generation":  func(value *Envelope) { value.Generation = "generation\n" },
	}
	for name, mutate := range cases {
		t.Run(name, func(test *testing.T) {
			candidate := envelope
			mutate(&candidate)
			if err := Validate(candidate); !errors.Is(err, ErrInvalidEnvelope) {
				test.Fatalf("Validate() = %v", err)
			}
			if _, err := Encode(candidate); !errors.Is(err, ErrInvalidEnvelope) {
				test.Fatalf("Encode() = %v", err)
			}
		})
	}
}

func TestBase64CanonicalEncodingAndDecodedLimit(t *testing.T) {
	cases := []struct {
		name  string
		value string
		limit int
		valid bool
	}{
		{name: "exact limit with padding", value: "YQ==", limit: 1, valid: true},
		{name: "same encoded length but over limit", value: "YWI=", limit: 1},
		{name: "exact limit without padding", value: "YWJj", limit: 3, valid: true},
		{name: "encoded over limit", value: "YWJjZA==", limit: 3},
		{name: "empty", limit: 1}, {name: "nonzero tail bits", value: "YR==", limit: 1},
		{name: "unpadded", value: "YQ", limit: 1}, {name: "newline", value: "YQ==\n", limit: 8},
		{name: "space", value: "Y Q==", limit: 8}, {name: "tab", value: "Y\tQ==", limit: 8},
		{name: "concatenated padding", value: "YQ==Yg==", limit: 8},
		{name: "invalid character", value: "%%%?", limit: 8},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(test *testing.T) {
			err := validateBase64Field("test", testCase.value, testCase.limit)
			if (err == nil) != testCase.valid {
				test.Fatalf("validateBase64Field() = %v, valid=%v", err, testCase.valid)
			}
		})
	}
}

func FuzzEnvelopeRoundTrip(fuzz *testing.F) {
	encoded, err := Encode(validEnvelope())
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(encoded)
	fuzz.Add([]byte(`{"protocol":"nspark.sync"}`))
	fuzz.Add([]byte(`null`))
	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		decoded, err := Decode(data)
		if err != nil {
			if decoded != (Envelope{}) {
				test.Fatal("partial envelope returned on failure")
			}
			return
		}
		encoded, err := Encode(decoded)
		if err != nil {
			test.Fatalf("Encode(Decode()) = %v", err)
		}
		roundTrip, err := Decode(encoded)
		if err != nil || roundTrip != decoded {
			test.Fatalf("round trip changed envelope: %v", err)
		}
	})
}

func validEnvelope() Envelope {
	return Envelope{
		Protocol: ProtocolName, Version: CurrentVersion, SchemaVersion: 1,
		KDF: "test-kdf", AEAD: "test-aead",
		Salt:       base64.StdEncoding.EncodeToString([]byte("salt")),
		Nonce:      base64.StdEncoding.EncodeToString([]byte("nonce")),
		Ciphertext: base64.StdEncoding.EncodeToString([]byte("opaque test bytes, not encrypted")),
		Generation: "generation-1",
	}
}
