package settings

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

const testBackupPassphrase = "correct horse battery"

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
