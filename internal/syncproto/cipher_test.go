package syncproto

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

func TestNewCipherRequiresLocalSchema(test *testing.T) {
	if codec, err := NewCipher(0); codec != nil || !errors.Is(err, ErrUnsupportedSchema) {
		test.Fatalf("NewCipher(0) = %v, %v", codec, err)
	}
	for name, codec := range map[string]*Cipher{"nil": nil, "zero": {}} {
		test.Run(name, func(subtest *testing.T) {
			encoded, err := codec.Seal(subtest.Context(), []byte("test-passphrase"), testPlaintext())
			if encoded != nil || !errors.Is(err, ErrUnsupportedSchema) {
				subtest.Fatalf("Seal: %v", err)
			}
			assertOpenError(subtest, codec, []byte("test-passphrase"), nil, ErrUnsupportedSchema)
		})
	}
}

func TestCipherRoundTripAndRandomness(test *testing.T) {
	codec := testCipher(test, 1)
	passphrase := []byte("  中文同步口令测试 text  ")
	passwordBefore := bytes.Clone(passphrase)
	payload := testPlaintext()
	payloadBefore := bytes.Clone(payload.Data)
	previous := Envelope{}
	for range 3 {
		encoded, err := codec.Seal(test.Context(), passphrase, payload)
		if err != nil {
			test.Fatal(err)
		}
		if bytes.Contains(encoded, payload.Data) || bytes.Contains(encoded, passphrase) {
			test.Fatal("plaintext or passphrase exposed in envelope")
		}
		envelope, err := Decode(encoded)
		if err != nil {
			test.Fatal(err)
		}
		if envelope.Salt == previous.Salt || envelope.Nonce == previous.Nonce || envelope.Ciphertext == previous.Ciphertext {
			test.Fatal("repeated encryption reused random material or ciphertext")
		}
		previous = envelope
		opened, err := codec.Open(test.Context(), passphrase, encoded)
		if err != nil || opened.Generation != payload.Generation || !bytes.Equal(opened.Data, payload.Data) {
			test.Fatalf("round trip: %v", err)
		}
		clear(opened.Data)
	}
	if !bytes.Equal(passphrase, passwordBefore) || !bytes.Equal(payload.Data, payloadBefore) {
		test.Fatal("encryption modified caller-owned buffers")
	}
	assertOpenError(test, codec, bytes.TrimSpace(passphrase), marshalEnvelope(test, previous), ErrAuthentication)
}

func TestCipherOpenFixedHeaderFixture(test *testing.T) {
	// 独立按候选 wire 规则组装夹具，不调用生产 AAD 或密钥派生辅助函数。
	passphrase := []byte("fixture-passphrase")
	salt := []byte("0123456789abcdef")
	nonce := []byte("0123456789ab")
	header := []byte(`{"protocol":"nspark.sync","version":1,"schemaVersion":1,"kdf":"argon2id-v19-m65536-t3-p4","aead":"aes-256-gcm","salt":"MDEyMzQ1Njc4OWFiY2RlZg==","nonce":"MDEyMzQ1Njc4OWFi","ciphertext":"","generation":"fixture-1"}`)
	key := argon2.IDKey(passphrase, append([]byte("nspark.sync.v1\x00"), salt...), 3, 65536, 4, 32)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		test.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		test.Fatal(err)
	}
	plain := []byte(`{"theme":"system","token":"private-fixture"}`)
	envelope := Envelope{
		Protocol: "nspark.sync", Version: 1, SchemaVersion: 1, KDF: "argon2id-v19-m65536-t3-p4", AEAD: "aes-256-gcm",
		Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, plain, header)), Generation: "fixture-1",
	}
	encoded := marshalEnvelope(test, envelope)
	codec := testCipher(test, 1)
	opened, err := codec.Open(test.Context(), passphrase, encoded)
	if err != nil || !bytes.Equal(opened.Data, plain) || opened.Generation != "fixture-1" {
		test.Fatalf("fixture decryption: %v", err)
	}

	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		test.Fatal(err)
	}
	reordered, err := json.Marshal(fields, jsontext.WithIndent("  "))
	if err != nil {
		test.Fatal(err)
	}
	opened, err = codec.Open(test.Context(), passphrase, reordered)
	if err != nil || !bytes.Equal(opened.Data, plain) {
		test.Fatalf("JSON order and whitespace should not alter AAD: %v", err)
	}
	assertOpenError(test, codec, []byte("wrong-passphrase"), encoded, ErrAuthentication)
}

func TestCipherAuthenticatesHeaderAndCiphertext(test *testing.T) {
	codec := testCipher(test, 1)
	passphrase := []byte("test-passphrase")
	encoded, err := codec.Seal(test.Context(), passphrase, testPlaintext())
	if err != nil {
		test.Fatal(err)
	}
	envelope, err := Decode(encoded)
	if err != nil {
		test.Fatal(err)
	}
	cases := []struct {
		name   string
		mutate func(*Envelope)
		want   error
		schema uint32
	}{
		{name: "protocol", mutate: func(value *Envelope) { value.Protocol = "wrong" }, want: ErrInvalidEnvelope},
		{name: "version", mutate: func(value *Envelope) { value.Version++ }, want: ErrUnsupportedVersion},
		{name: "kdf", mutate: func(value *Envelope) { value.KDF = "argon2id-v19-m999999999-t3-p4" }, want: ErrUnsupportedSuite},
		{name: "aead", mutate: func(value *Envelope) { value.AEAD = "aes-128-gcm" }, want: ErrUnsupportedSuite},
		{name: "unknown schema", mutate: func(value *Envelope) { value.SchemaVersion++ }, want: ErrUnsupportedSchema},
		{name: "supported schema tamper", mutate: func(value *Envelope) { value.SchemaVersion++ }, schema: 2, want: ErrAuthentication},
		{name: "generation", mutate: func(value *Envelope) { value.Generation = "different-generation" }, want: ErrAuthentication},
		{name: "salt", mutate: func(value *Envelope) { value.Salt = flipEncodedByte(test, value.Salt) }, want: ErrAuthentication},
		{name: "nonce", mutate: func(value *Envelope) { value.Nonce = flipEncodedByte(test, value.Nonce) }, want: ErrAuthentication},
		{name: "ciphertext", mutate: func(value *Envelope) { value.Ciphertext = flipEncodedByte(test, value.Ciphertext) }, want: ErrAuthentication},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(subtest *testing.T) {
			candidate := envelope
			testCase.mutate(&candidate)
			reader := codec
			if testCase.schema != 0 {
				reader = testCipher(subtest, testCase.schema)
			}
			assertOpenError(subtest, reader, passphrase, marshalEnvelope(subtest, candidate), testCase.want)
		})
	}
}

func TestCipherRejectsInputsBeforeKDF(test *testing.T) {
	codec := testCipher(test, 1)
	passphrase := []byte("test-passphrase")
	cryptoSlot <- struct{}{}
	defer func() { <-cryptoSlot }()

	for name, password := range map[string][]byte{
		"empty": nil, "short": []byte("1234567"), "spaces": []byte("         "),
		"trimmed short": []byte("  1234567  "), "too long": bytes.Repeat([]byte("x"), 1025),
		"invalid utf8": bytes.Repeat([]byte{0xff}, 8),
	} {
		test.Run("passphrase/"+name, func(subtest *testing.T) {
			ctx, cancel := context.WithTimeout(subtest.Context(), time.Second)
			defer cancel()
			sealed, err := codec.Seal(ctx, password, testPlaintext())
			if sealed != nil || !errors.Is(err, ErrInvalidPassphrase) {
				subtest.Fatalf("Seal: %v", err)
			}
			opened, err := codec.Open(ctx, password, nil)
			if opened.Data != nil || opened.Generation != "" || !errors.Is(err, ErrInvalidPassphrase) {
				subtest.Fatalf("Open: %v", err)
			}
		})
	}
	for name, payload := range map[string]Plaintext{
		"empty generation": {Data: []byte("data")},
		"bad generation":   {Generation: "private value\n", Data: []byte("data")},
		"long generation":  {Generation: strings.Repeat("g", 257), Data: []byte("data")},
		"invalid utf8":     {Generation: string([]byte{0xff}), Data: []byte("data")},
		"empty payload":    {Generation: "generation"},
		"large payload":    {Generation: "generation", Data: make([]byte, MaxPlaintextBytes+1)},
	} {
		test.Run("payload/"+name, func(subtest *testing.T) {
			ctx, cancel := context.WithTimeout(subtest.Context(), time.Second)
			defer cancel()
			sealed, err := codec.Seal(ctx, passphrase, payload)
			if sealed != nil || !errors.Is(err, ErrInvalidPlaintext) {
				subtest.Fatalf("Seal: %v", err)
			}
		})
	}
	envelope := Envelope{
		Protocol: ProtocolName, Version: 1, SchemaVersion: 1, KDF: syncKDF, AEAD: syncAEAD, Generation: "generation",
		Salt:       base64.StdEncoding.EncodeToString(make([]byte, syncSaltBytes)),
		Nonce:      base64.StdEncoding.EncodeToString(make([]byte, syncNonceBytes)),
		Ciphertext: base64.StdEncoding.EncodeToString(make([]byte, 17)),
	}
	for name, mutate := range map[string]func(*Envelope){
		"short salt":      func(value *Envelope) { value.Salt = "AQ==" },
		"long salt":       func(value *Envelope) { value.Salt = base64.StdEncoding.EncodeToString(make([]byte, 17)) },
		"short nonce":     func(value *Envelope) { value.Nonce = "AQ==" },
		"long nonce":      func(value *Envelope) { value.Nonce = base64.StdEncoding.EncodeToString(make([]byte, 13)) },
		"short tag":       func(value *Envelope) { value.Ciphertext = "AQ==" },
		"empty plaintext": func(value *Envelope) { value.Ciphertext = base64.StdEncoding.EncodeToString(make([]byte, 16)) },
		"large ciphertext": func(value *Envelope) {
			value.Ciphertext = base64.StdEncoding.EncodeToString(make([]byte, MaxPlaintextBytes+17))
		},
		"base64 newline": func(value *Envelope) { value.Salt += "\n" },
	} {
		test.Run("envelope/"+name, func(subtest *testing.T) {
			candidate := envelope
			mutate(&candidate)
			assertOpenError(subtest, codec, passphrase, marshalEnvelope(subtest, candidate), ErrInvalidEnvelope)
		})
	}
	assertOpenError(test, codec, passphrase, make([]byte, MaxSealedBytes+1), ErrInvalidEnvelope)
	assertOpenError(test, codec, passphrase, []byte(`{"private-value":"private-value"}`), ErrInvalidEnvelope)
}

func TestCipherExactSizeAndPassphraseBoundaries(test *testing.T) {
	codec := testCipher(test, 1)
	for _, passwordBytes := range []int{8, 1024} {
		password := bytes.Repeat([]byte("x"), passwordBytes)
		payload := Plaintext{Generation: strings.Repeat("g", 256), Data: bytes.Repeat([]byte{0xff}, MaxPlaintextBytes)}
		encoded, err := codec.Seal(test.Context(), password, payload)
		if err != nil || len(encoded) > MaxSealedBytes {
			test.Fatalf("Seal at boundary: %v", err)
		}
		opened, err := codec.Open(test.Context(), password, encoded)
		if err != nil || !bytes.Equal(opened.Data, payload.Data) || opened.Generation != payload.Generation {
			test.Fatalf("Open at boundary: %v", err)
		}
	}
}

func TestCipherCancellationDoesNotLeakCryptoSlot(test *testing.T) {
	codec := testCipher(test, 1)
	password := []byte("test-passphrase")
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	sealed, err := codec.Seal(ctx, password, testPlaintext())
	if sealed != nil || !errors.Is(err, context.Canceled) {
		test.Fatalf("pre-canceled Seal: %v", err)
	}
	opened, err := codec.Open(ctx, password, nil)
	if opened.Data != nil || opened.Generation != "" || !errors.Is(err, context.Canceled) {
		test.Fatalf("pre-canceled Open: %v", err)
	}

	cryptoSlot <- struct{}{}
	ctx, cancel = context.WithCancel(test.Context())
	observed := &observedCryptoContext{Context: ctx, observed: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		_, err := codec.Seal(observed, password, testPlaintext())
		result <- err
	}()
	<-observed.observed
	cancel()
	err = <-result
	<-cryptoSlot
	if !errors.Is(err, context.Canceled) {
		test.Fatalf("canceled while queued: %v", err)
	}
	if _, err := codec.Seal(test.Context(), password, testPlaintext()); err != nil {
		test.Fatalf("slot not reusable: %v", err)
	}
}

func TestCipherConcurrentCalls(test *testing.T) {
	codec := testCipher(test, 1)
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			password := []byte("test-passphrase")
			payload := testPlaintext()
			encoded, err := codec.Seal(test.Context(), password, payload)
			if err != nil {
				test.Error(err)
				return
			}
			opened, err := codec.Open(test.Context(), password, encoded)
			if err != nil || !bytes.Equal(opened.Data, payload.Data) || opened.Generation != payload.Generation {
				test.Errorf("concurrent round trip: %v", err)
			}
		})
	}
	workers.Wait()
}

func FuzzCipherDecodeSealed(fuzz *testing.F) {
	fuzz.Add([]byte(`null`))
	fuzz.Add([]byte(`{"protocol":"nspark.sync"}`))
	seed, err := Encode(Envelope{
		Protocol: ProtocolName, Version: 1, SchemaVersion: 1, KDF: syncKDF, AEAD: syncAEAD, Generation: "generation",
		Salt:       base64.StdEncoding.EncodeToString(make([]byte, syncSaltBytes)),
		Nonce:      base64.StdEncoding.EncodeToString(make([]byte, syncNonceBytes)),
		Ciphertext: base64.StdEncoding.EncodeToString(make([]byte, syncTagBytes+1)),
	})
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(seed)
	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		codec := testCipher(test, 1)
		envelope, salt, nonce, ciphertext, err := codec.decodeSealed(data)
		if err != nil {
			if envelope != (Envelope{}) || salt != nil || nonce != nil || ciphertext != nil {
				test.Fatal("failed decoding returned partial ciphertext")
			}
			return
		}
		if len(salt) != syncSaltBytes || len(nonce) != syncNonceBytes || len(ciphertext) <= syncTagBytes {
			test.Fatal("decoder accepted invalid cryptographic dimensions")
		}
		if envelope.KDF != syncKDF || envelope.AEAD != syncAEAD || envelope.SchemaVersion != 1 {
			test.Fatal("decoder accepted unsupported suite or schema")
		}
	})
}

type observedCryptoContext struct {
	context.Context
	observed chan struct{}
	once     sync.Once
}

func (ctx *observedCryptoContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.observed) })
	return ctx.Context.Done()
}

func testCipher(test *testing.T, schemaVersion uint32) *Cipher {
	test.Helper()
	codec, err := NewCipher(schemaVersion)
	if err != nil {
		test.Fatal(err)
	}
	return codec
}

func testPlaintext() Plaintext {
	return Plaintext{Generation: "generation-1", Data: []byte("private-value\x00中文\xff")}
}

func marshalEnvelope(test *testing.T, envelope Envelope) []byte {
	test.Helper()
	encoded, err := json.Marshal(envelope)
	if err != nil {
		test.Fatal(err)
	}
	return encoded
}

func flipEncodedByte(test *testing.T, value string) string {
	test.Helper()
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(decoded) == 0 {
		test.Fatalf("invalid test fixture: %v", err)
	}
	decoded[0] ^= 1
	return base64.StdEncoding.EncodeToString(decoded)
}

func assertOpenError(test *testing.T, codec *Cipher, password, encoded []byte, want error) {
	test.Helper()
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	opened, err := codec.Open(ctx, password, encoded)
	if !errors.Is(err, want) || opened.Data != nil || opened.Generation != "" {
		test.Fatalf("Open error = %v, want %v; output must be empty", err, want)
	}
	if strings.Contains(err.Error(), "private-value") || strings.Contains(err.Error(), string(password)) {
		test.Fatal("error exposed sensitive input")
	}
}
