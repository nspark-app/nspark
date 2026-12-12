package settings

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/crypto/argon2"
)

const (
	// backupFormat 是本地加密备份的文件标识；与远端同步协议无关。
	backupFormat = "nspark-settings"
	// backupVersion 是备份明文结构版本。
	backupVersion uint32 = 1
	// backupMinPassphrase 是最短口令长度，限制纯空格等弱输入。
	backupMinPassphrase = 8
	// Argon2id 参数：64 MiB 内存、3 轮、4 线程，32 字节密钥。
	// 参数写入文件头，后续调整仍可解密旧备份。
	backupArgonTime    uint32 = 3
	backupArgonMemory  uint32 = 64 * 1024
	backupArgonThreads uint8  = 4
	backupSaltBytes           = 16
	backupNonceBytes          = 12
	backupKeyBytes            = 32
	// 解密时接受的最大参数，避免恶意文件要求过高内存。
	backupArgonMaxTime    = 10
	backupArgonMaxMemory  = 128 * 1024
	backupArgonMaxThreads = 16
	// backupValueMaxRunes 限制单个设置值的长度。
	backupValueMaxRunes = 1024
)

var (
	// ErrBackupFormat 表示备份文件结构、版本或编码不合法。
	ErrBackupFormat = errors.New("settings: invalid backup file")
	// ErrBackupPassphrase 表示口令错误或密文被改动（GCM 认证失败）。
	ErrBackupPassphrase = errors.New("settings: backup passphrase is incorrect")
	// ErrBackupValue 表示备份包含未知键或不合法的设置值。
	ErrBackupValue = errors.New("settings: invalid backup value")
	// ErrBackupPassphraseRequired 表示口令为空或过短。
	ErrBackupPassphraseRequired = errors.New("settings: backup passphrase is too short")
)

// backupKeys 是允许导出与恢复的设置键；不包含秘密、令牌或插件数据。
var backupKeys = []string{
	appearanceStorageKey,
	windowMaterialStorageKey,
	hotkeyStorageKey,
	pluginRecoveryStorageKey,
	autoPasteStorageKey,
	pluginUpdateCheckStorageKey,
}

// backupPayload 是加密前的明文结构。
type backupPayload struct {
	Format  string            `json:"format"`
	Version uint32            `json:"version"`
	Values  map[string]string `json:"values"`
}

// backupEnvelope 是写入文件的加密结构；口令与派生密钥不落盘。
type backupEnvelope struct {
	Format     string `json:"format"`
	Version    uint32 `json:"version"`
	Cipher     string `json:"cipher"`
	KDF        string `json:"kdf"`
	Time       uint32 `json:"time"`
	Memory     uint32 `json:"memory"`
	Threads    uint8  `json:"threads"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// EncryptSettingsBackup 导出口令加密的设置快照。
//
// 只包含已知的主应用设置键，不包含插件数据、秘密、令牌或搜索内容；
// 口令不写入文件，忘记口令无法恢复旧备份。
func EncryptSettingsBackup(cx *core.Scope, passphrase string) ([]byte, error) {
	if cx == nil {
		return nil, errors.New("settings: nil scope")
	}
	if err := validateBackupPassphrase(passphrase); err != nil {
		return nil, err
	}

	values := make(map[string]string, len(backupKeys))
	storage := cx.Storage()
	for _, key := range backupKeys {
		if value, ok := storage.GetItem(key); ok {
			values[key] = value
		}
	}
	if err := storage.Err(); err != nil {
		return nil, fmt.Errorf("settings: read settings: %w", err)
	}

	plain, err := json.Marshal(backupPayload{Format: backupFormat, Version: backupVersion, Values: values})
	if err != nil {
		return nil, fmt.Errorf("settings: encode backup: %w", err)
	}

	salt := make([]byte, backupSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("settings: backup salt: %w", err)
	}
	key := deriveBackupKey(passphrase, salt, backupArgonTime, backupArgonMemory, backupArgonThreads)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("settings: backup cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("settings: backup aead: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("settings: backup nonce: %w", err)
	}

	envelope := backupEnvelope{
		Format: backupFormat, Version: backupVersion, Cipher: "aes-256-gcm",
		KDF: "argon2id", Time: backupArgonTime, Memory: backupArgonMemory, Threads: backupArgonThreads,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, plain, nil)),
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("settings: encode envelope: %w", err)
	}

	return data, nil
}

// DecryptSettingsBackup 校验口令并恢复备份中的设置值。
//
// 先完整校验所有键值，再逐项写入；备份中缺失的键保持当前值不变。口令错误、
// 密文被改动或备份版本不符时不会写入任何设置。
func DecryptSettingsBackup(cx *core.Scope, passphrase string, data []byte) error {
	if cx == nil {
		return errors.New("settings: nil scope")
	}
	if err := validateBackupPassphrase(passphrase); err != nil {
		return err
	}

	var envelope backupEnvelope
	if err := json.Unmarshal(data, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%w: %w", ErrBackupFormat, err)
	}
	if envelope.Format != backupFormat || envelope.Version != backupVersion ||
		envelope.Cipher != "aes-256-gcm" || envelope.KDF != "argon2id" {
		return fmt.Errorf("%w: unsupported backup header", ErrBackupFormat)
	}
	if envelope.Time == 0 || envelope.Time > backupArgonMaxTime ||
		envelope.Memory < 8*1024 || envelope.Memory > backupArgonMaxMemory ||
		envelope.Threads == 0 || envelope.Threads > backupArgonMaxThreads {
		return fmt.Errorf("%w: unsupported kdf parameters", ErrBackupFormat)
	}
	salt, err := base64.StdEncoding.DecodeString(envelope.Salt)
	if err != nil || len(salt) != backupSaltBytes {
		return fmt.Errorf("%w: invalid salt", ErrBackupFormat)
	}
	nonce, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != backupNonceBytes {
		return fmt.Errorf("%w: invalid nonce", ErrBackupFormat)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return fmt.Errorf("%w: invalid ciphertext", ErrBackupFormat)
	}

	key := deriveBackupKey(passphrase, salt, envelope.Time, envelope.Memory, envelope.Threads)
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("settings: backup cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("settings: backup aead: %w", err)
	}
	plain, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return ErrBackupPassphrase
	}

	var payload backupPayload
	if err := json.Unmarshal(plain, &payload, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%w: %w", ErrBackupFormat, err)
	}
	if payload.Format != backupFormat || payload.Version != backupVersion {
		return fmt.Errorf("%w: unsupported payload", ErrBackupFormat)
	}
	validated, err := validateBackupValues(payload.Values)
	if err != nil {
		return err
	}

	storage := cx.Storage()
	var errs []error
	for key, value := range validated {
		if err := storage.SetItem(key, value); err != nil {
			errs = append(errs, fmt.Errorf("settings: restore %q: %w", key, err))
		}
	}
	if storage.Err() != nil {
		errs = append(errs, storage.Err())
	}
	return errors.Join(errs...)
}

// validateBackupPassphrase 拒绝空、过短或纯空白口令。
func validateBackupPassphrase(passphrase string) error {
	if utf8.RuneCountInString(strings.TrimSpace(passphrase)) < backupMinPassphrase {
		return ErrBackupPassphraseRequired
	}
	return nil
}

// deriveBackupKey 用 Argon2id 派生 AES-256 密钥；参数来自文件头并已校验上限。
func deriveBackupKey(passphrase string, salt []byte, time uint32, memory uint32, threads uint8) []byte {
	return argon2.IDKey([]byte(passphrase), salt, time, memory, threads, backupKeyBytes)
}

// validateBackupValues 复制并校验允许的键值，未知键直接拒绝。
func validateBackupValues(values map[string]string) (map[string]string, error) {
	validated := make(map[string]string, len(values))
	for key, value := range values {
		if !isBackupKey(key) {
			return nil, fmt.Errorf("%w: unknown key %q", ErrBackupValue, key)
		}
		if utf8.RuneCountInString(value) > backupValueMaxRunes {
			return nil, fmt.Errorf("%w: %q is too long", ErrBackupValue, key)
		}
		if !validBackupValue(key, value) {
			return nil, fmt.Errorf("%w: %q", ErrBackupValue, key)
		}
		validated[key] = value
	}
	return validated, nil
}

func isBackupKey(key string) bool {
	for _, candidate := range backupKeys {
		if candidate == key {
			return true
		}
	}
	return false
}

// validBackupValue 复用现有设置规则校验备份值，不引入第二套枚举。
func validBackupValue(key, value string) bool {
	switch key {
	case appearanceStorageKey:
		switch value {
		case appearanceLightValue, appearanceDarkValue, appearanceSystemValue:
			return true
		}
		return false
	case windowMaterialStorageKey:
		_, ok := parseWindowMaterial(value)
		return ok
	case hotkeyStorageKey:
		_, ok := NormalizeHotkey(value)
		return ok
	case pluginRecoveryStorageKey:
		_, ok := parsePluginRecovery(value)
		return ok
	case autoPasteStorageKey:
		_, ok := parseAutoPaste(value)
		return ok
	case pluginUpdateCheckStorageKey:
		return value == "0" || value == "1"
	case telemetryStorageKey:
		return value == "0" || value == "1"
	default:
		return false
	}
}
