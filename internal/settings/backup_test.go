package settings

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

const testBackupPassphrase = "correct horse battery"

func TestSettingsBackupCancelledCodecReturnsNoResult(test *testing.T) {
	test.Parallel()
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	data, err := encryptBackupValues(ctx, testBackupPassphrase, map[string]string{})
	if !errors.Is(err, context.Canceled) || data != nil {
		test.Fatalf("cancelled encryption = %x, %v", data, err)
	}
	values, err := decryptBackupValues(ctx, testBackupPassphrase, nil)
	if !errors.Is(err, context.Canceled) || values != nil {
		test.Fatalf("cancelled decryption = %v, %v", values, err)
	}
}

func startBackupApp(t *testing.T, seed map[string]string) (*nsgotest.App, *core.Scope) {
	t.Helper()
	var scope *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		scope = cx
		return core.View{}
	}, nsgotest.Storage(seed))

	return app, scope
}

// TestSettingsBackupRoundTrip 验证已知设置键可加密导出并在新实例恢复。
func TestSettingsBackupRoundTrip(t *testing.T) {
	seed := map[string]string{
		appearanceStorageKey:        "dark",
		windowMaterialStorageKey:    "mica",
		hotkeyStorageKey:            "Alt+Space",
		pluginRecoveryStorageKey:    "300",
		pluginUpdateCheckStorageKey: "0",
	}
	source, sourceScope := startBackupApp(t, seed)
	var encrypted []byte
	var encryptErr error
	source.Post(func() {
		encrypted, encryptErr = EncryptSettingsBackup(sourceScope, testBackupPassphrase)
	})
	source.Settle()
	if encryptErr != nil {
		t.Fatalf("EncryptSettingsBackup() error = %v", encryptErr)
	}
	if len(encrypted) == 0 {
		t.Fatal("加密备份为空")
	}

	target, targetScope := startBackupApp(t, nil)
	var decryptErr error
	target.Post(func() {
		decryptErr = DecryptSettingsBackup(targetScope, testBackupPassphrase, encrypted)
	})
	target.Settle()
	if decryptErr != nil {
		t.Fatalf("DecryptSettingsBackup() error = %v", decryptErr)
	}
	for key, want := range seed {
		var got string
		var ok bool
		target.Post(func() { got, ok = targetScope.Storage().GetItem(key) })
		target.Settle()
		if !ok || got != want {
			t.Fatalf("恢复后的 %q = %q, %v；期望 %q", key, got, ok, want)
		}
	}
}

// TestSettingsBackupWrongPassphraseKeepsSettings 验证错误口令不写入任何设置。
func TestSettingsBackupWrongPassphraseKeepsSettings(t *testing.T) {
	source, sourceScope := startBackupApp(t, map[string]string{appearanceStorageKey: "dark"})
	var encrypted []byte
	source.Post(func() {
		var err error
		encrypted, err = EncryptSettingsBackup(sourceScope, testBackupPassphrase)
		if err != nil {
			t.Fatal(err)
		}
	})
	source.Settle()

	target, targetScope := startBackupApp(t, map[string]string{appearanceStorageKey: "light"})
	var decryptErr error
	target.Post(func() {
		decryptErr = DecryptSettingsBackup(targetScope, "wrong passphrase here", encrypted)
	})
	target.Settle()
	if !errors.Is(decryptErr, ErrBackupPassphrase) {
		t.Fatalf("错误口令返回 %v，期望 ErrBackupPassphrase", decryptErr)
	}
	var got string
	target.Post(func() { got, _ = targetScope.Storage().GetItem(appearanceStorageKey) })
	target.Settle()
	if got != "light" {
		t.Fatalf("错误口令修改了设置：%q", got)
	}
}

// TestSettingsBackupRejectsTamperedCiphertext 验证密文被改动时认证失败。
func TestSettingsBackupRejectsTamperedCiphertext(t *testing.T) {
	source, sourceScope := startBackupApp(t, map[string]string{appearanceStorageKey: "dark"})
	var encrypted []byte
	source.Post(func() {
		var err error
		encrypted, err = EncryptSettingsBackup(sourceScope, testBackupPassphrase)
		if err != nil {
			t.Fatal(err)
		}
	})
	source.Settle()

	var envelope backupEnvelope
	if err := json.Unmarshal(encrypted, &envelope); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] ^= 0xFF
	envelope.Ciphertext = base64.StdEncoding.EncodeToString(raw)
	tampered, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}

	target, targetScope := startBackupApp(t, nil)
	var decryptErr error
	target.Post(func() {
		decryptErr = DecryptSettingsBackup(targetScope, testBackupPassphrase, tampered)
	})
	target.Settle()
	if !errors.Is(decryptErr, ErrBackupPassphrase) {
		t.Fatalf("篡改密文返回 %v，期望 ErrBackupPassphrase", decryptErr)
	}
}

// TestSettingsBackupValidation 验证短口令、未知键与非法值被拒绝。
func TestSettingsBackupValidation(t *testing.T) {
	if err := validateBackupPassphrase("short"); !errors.Is(err, ErrBackupPassphraseRequired) {
		t.Fatalf("短口令返回 %v", err)
	}
	if _, err := validateBackupValues(map[string]string{"secret.token": "x"}); !errors.Is(err, ErrBackupValue) {
		t.Fatalf("未知键返回 %v", err)
	}
	if _, err := validateBackupValues(map[string]string{appearanceStorageKey: "sepia"}); !errors.Is(err, ErrBackupValue) {
		t.Fatalf("非法外观值返回 %v", err)
	}
}

func TestSettingsBackupRejectsOversizedAndUnboundedHeaders(t *testing.T) {
	valid := backupEnvelope{
		Format: backupFormat, Version: backupVersion, Cipher: "aes-256-gcm", KDF: "argon2id",
		Time: backupArgonTime, Memory: backupArgonMemory, Threads: backupArgonThreads,
		Salt:       base64.StdEncoding.EncodeToString(make([]byte, backupSaltBytes)),
		Nonce:      base64.StdEncoding.EncodeToString(make([]byte, backupNonceBytes)),
		Ciphertext: base64.StdEncoding.EncodeToString(make([]byte, 16)),
	}
	validData, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBackupEnvelope(validData); err != nil {
		t.Fatalf("current profile rejected: %v", err)
	}
	if _, err := decodeBackupEnvelope(make([]byte, backupMaxFileBytes+1)); !errors.Is(err, ErrBackupFormat) {
		t.Fatalf("oversized document error = %v", err)
	}

	for _, testCase := range []struct {
		name   string
		mutate func(*backupEnvelope)
	}{
		{name: "high time", mutate: func(value *backupEnvelope) { value.Time++ }},
		{name: "high memory", mutate: func(value *backupEnvelope) { value.Memory += 1024 }},
		{name: "extra lanes", mutate: func(value *backupEnvelope) { value.Threads++ }},
		{name: "unsupported kdf", mutate: func(value *backupEnvelope) { value.KDF = "unsupported" }},
		{name: "weak cipher", mutate: func(value *backupEnvelope) { value.Cipher = "aes-128-gcm" }},
		{name: "noncanonical salt", mutate: func(value *backupEnvelope) { value.Salt = "YR==" }},
		{name: "short salt", mutate: func(value *backupEnvelope) { value.Salt = base64.StdEncoding.EncodeToString([]byte("short")) }},
		{name: "short nonce", mutate: func(value *backupEnvelope) { value.Nonce = base64.StdEncoding.EncodeToString([]byte("short")) }},
		{name: "short ciphertext", mutate: func(value *backupEnvelope) { value.Ciphertext = "YQ==" }},
		{name: "large ciphertext", mutate: func(value *backupEnvelope) {
			value.Ciphertext = base64.StdEncoding.EncodeToString(make([]byte, backupMaxCiphertextBytes+1))
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			candidate := valid
			testCase.mutate(&candidate)
			data, err := json.Marshal(candidate)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeBackupEnvelope(data); !errors.Is(err, ErrBackupFormat) {
				t.Fatalf("decodeBackupEnvelope() = %v", err)
			}
		})
	}
	for name, data := range map[string][]byte{
		"unknown member":      append(append([]byte(nil), validData[:len(validData)-1]...), []byte(`,"private-field":"private-marker"}`)...),
		"duplicate member":    append(append([]byte(nil), validData[:len(validData)-1]...), []byte(`,"time":3}`)...),
		"malformed plaintext": []byte(`{"private-marker":"truncated`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeBackupEnvelope(data); !errors.Is(err, ErrBackupFormat) || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("untrusted parse error was exposed: %v", err)
			}
		})
	}
}

func TestSettingsBackupPassphraseLength(t *testing.T) {
	if err := validateBackupPassphrase(strings.Repeat("a", backupMaxPassphraseBytes)); err != nil {
		t.Fatalf("maximum passphrase length rejected: %v", err)
	}
	if err := validateBackupPassphrase(strings.Repeat("a", backupMaxPassphraseBytes+1)); !errors.Is(err, ErrBackupPassphraseTooLong) {
		t.Fatalf("oversized passphrase error = %v", err)
	}
}

func TestSettingsBackupRejectsInvalidStoredValuesBeforeKDF(t *testing.T) {
	app, scope := startBackupApp(t, map[string]string{appearanceStorageKey: "sepia"})
	var backup []byte
	var encryptErr error
	app.Post(func() { backup, encryptErr = EncryptSettingsBackup(scope, testBackupPassphrase) })
	app.Settle()
	if !errors.Is(encryptErr, ErrBackupValue) || backup != nil {
		t.Fatalf("invalid settings export = %x, %v", backup, encryptErr)
	}
}

func FuzzBackupEnvelopeSchema(fuzz *testing.F) {
	valid := backupEnvelope{
		Format: backupFormat, Version: backupVersion, Cipher: "aes-256-gcm", KDF: "argon2id",
		Time: backupArgonTime, Memory: backupArgonMemory, Threads: backupArgonThreads,
		Salt:       base64.StdEncoding.EncodeToString(make([]byte, backupSaltBytes)),
		Nonce:      base64.StdEncoding.EncodeToString(make([]byte, backupNonceBytes)),
		Ciphertext: base64.StdEncoding.EncodeToString(make([]byte, 16)),
	}
	encoded, err := json.Marshal(valid)
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(encoded)
	fuzz.Add([]byte(`{"time":4294967295,"private-marker":"secret"`))
	fuzz.Add([]byte(`null`))
	fuzz.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > backupMaxFileBytes+1 {
			return
		}
		envelope, err := decodeBackupEnvelope(data)
		if err != nil {
			if envelope != (backupEnvelope{}) {
				t.Fatal("partial envelope returned after rejection")
			}
			return
		}
		reencoded, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeBackupEnvelope(reencoded); err != nil {
			t.Fatalf("accepted envelope failed after encoding: %v", err)
		}
	})
}
