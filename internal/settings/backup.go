package settings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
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
	backupMinPassphrase      = 8
	backupMaxPassphraseBytes = 1024
	backupMaxFileBytes       = 1 << 20
	backupMaxPlaintextBytes  = 64 << 10
	backupMaxCiphertextBytes = backupMaxPlaintextBytes + 16
	backupBase64Pattern      = `^[A-Za-z0-9+/]+={0,2}$`
	// Argon2id 参数：64 MiB 内存、3 轮、4 线程，32 字节密钥。
	// v1 仅接受原导出器的固定配置；新增配置须显式定义兼容版本，不能信任文件自选成本。
	backupArgonTime    uint32 = 3
	backupArgonMemory  uint32 = 64 * 1024
	backupArgonThreads uint8  = 4
	backupSaltBytes           = 16
	backupNonceBytes          = 12
	backupKeyBytes            = 32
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
	// ErrBackupPassphraseTooLong 表示口令超出当前导入界限。
	ErrBackupPassphraseTooLong = errors.New("settings: backup passphrase is too long")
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
// 口令不写入文件，忘记口令无法恢复旧备份。本同步接口须在图线程调用；
// 交互入口另行捕获快照，将昂贵的加密步骤交给后台任务。
func EncryptSettingsBackup(cx *core.Scope, passphrase string) ([]byte, error) {
	if cx == nil {
		return nil, errors.New("settings: nil scope")
	}
	if err := validateBackupPassphrase(passphrase); err != nil {
		return nil, err
	}
	values, err := captureBackupValues(cx)
	if err != nil {
		return nil, err
	}
	return encryptBackupValues(cx.Context(), passphrase, values)
}

// captureBackupValues 仅在图线程读取存储，返回后台任务独占的设置快照。
func captureBackupValues(cx *core.Scope) (map[string]string, error) {
	if binding := preferenceOwner.Use(cx); binding != nil {
		if binding.failure != nil {
			return nil, binding.failure
		}
		if binding.update != nil || binding.guard != nil {
			return nil, ErrPreferenceBusy
		}
		return maps.Clone(binding.state.Get().Values), nil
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
	return validateBackupValues(values)
}

// encryptBackupValues 不访问 Scope；取消只能在固定成本 KDF 的前后生效。
func encryptBackupValues(ctx context.Context, passphrase string, values map[string]string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBackupPassphrase(passphrase); err != nil {
		return nil, err
	}
	values, err := validateBackupValues(values)
	if err != nil {
		return nil, err
	}

	plain, err := json.Marshal(backupPayload{Format: backupFormat, Version: backupVersion, Values: values})
	if err != nil {
		return nil, fmt.Errorf("settings: encode backup: %w", err)
	}
	if len(plain) > backupMaxPlaintextBytes {
		clear(plain)
		return nil, ErrBackupFormat
	}
	defer clear(plain)

	salt := make([]byte, backupSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("settings: backup salt: %w", err)
	}
	key := deriveBackupKey(passphrase, salt, backupArgonTime, backupArgonMemory, backupArgonThreads)
	defer clear(key)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
	if len(data) > backupMaxFileBytes {
		return nil, ErrBackupFormat
	}

	return data, nil
}

// DecryptSettingsBackup 校验口令并恢复备份中的设置值。
//
// 先完整校验所有键值，再由偏好存储提交；备份中缺失的键保持当前值不变。口令错误、
// 密文被改动或备份版本不符时不会写入任何设置。本同步接口须在图线程调用；
// 交互入口在后台解密，只把已经验证的值送回图线程写入。
func DecryptSettingsBackup(cx *core.Scope, passphrase string, data []byte) error {
	if cx == nil {
		return errors.New("settings: nil scope")
	}
	values, err := decryptBackupValues(cx.Context(), passphrase, data)
	if err != nil {
		return err
	}
	return restoreBackupValues(cx, values)
}

// decryptBackupValues 只解密和校验，不写入设置，也不访问 UI 状态。
func decryptBackupValues(ctx context.Context, passphrase string, data []byte) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBackupPassphrase(passphrase); err != nil {
		return nil, err
	}
	envelope, err := decodeBackupEnvelope(data)
	if err != nil {
		return nil, err
	}
	salt, err := base64.StdEncoding.DecodeString(envelope.Salt)
	if err != nil || len(salt) != backupSaltBytes {
		return nil, ErrBackupFormat
	}
	nonce, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != backupNonceBytes {
		return nil, ErrBackupFormat
	}
	ciphertext, err := base64.StdEncoding.Strict().DecodeString(envelope.Ciphertext)
	if err != nil {
		return nil, ErrBackupFormat
	}

	key := deriveBackupKey(passphrase, salt, envelope.Time, envelope.Memory, envelope.Threads)
	defer clear(key)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("settings: backup cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("settings: backup aead: %w", err)
	}
	plain, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, ErrBackupPassphrase
	}
	defer clear(plain)

	var raw any
	if err := json.Unmarshal(plain, &raw); err != nil {
		return nil, ErrBackupFormat
	}
	payloadSchema, err := resolveBackupPayloadSchema()
	if err != nil || payloadSchema.Validate(raw) != nil {
		return nil, ErrBackupFormat
	}
	var payload backupPayload
	if err := json.Unmarshal(plain, &payload, json.RejectUnknownMembers(true)); err != nil {
		return nil, ErrBackupFormat
	}
	if payload.Format != backupFormat || payload.Version != backupVersion {
		return nil, ErrBackupFormat
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return validateBackupValues(payload.Values)
}

// restoreBackupValues 在图线程应用完整校验过的值；缺失键仍保留当前值。
// 正式宿主整份提交，未绑定受检存储的独立视图沿用逐键写入。
func restoreBackupValues(cx *core.Scope, validated map[string]string) error {
	if binding := preferenceOwner.Use(cx); binding != nil {
		values := maps.Clone(binding.state.GetUntracked().Values)
		maps.Copy(values, validated)
		return binding.replace(cx, values)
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

func decodeBackupEnvelope(data []byte) (backupEnvelope, error) {
	if len(data) == 0 || len(data) > backupMaxFileBytes {
		return backupEnvelope{}, ErrBackupFormat
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return backupEnvelope{}, ErrBackupFormat
	}
	schema, err := resolveBackupEnvelopeSchema()
	if err != nil || schema.Validate(raw) != nil {
		return backupEnvelope{}, ErrBackupFormat
	}
	var envelope backupEnvelope
	if err := json.Unmarshal(data, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return backupEnvelope{}, ErrBackupFormat
	}
	salt, saltErr := base64.StdEncoding.Strict().DecodeString(envelope.Salt)
	nonce, nonceErr := base64.StdEncoding.Strict().DecodeString(envelope.Nonce)
	ciphertext, ciphertextErr := base64.StdEncoding.Strict().DecodeString(envelope.Ciphertext)
	if saltErr != nil || len(salt) != backupSaltBytes || nonceErr != nil || len(nonce) != backupNonceBytes ||
		ciphertextErr != nil || len(ciphertext) < 16 || len(ciphertext) > backupMaxCiphertextBytes {
		return backupEnvelope{}, ErrBackupFormat
	}
	return envelope, nil
}

// validateBackupPassphrase 拒绝空、过短或纯空白口令。
func validateBackupPassphrase(passphrase string) error {
	if len(passphrase) > backupMaxPassphraseBytes {
		return ErrBackupPassphraseTooLong
	}
	if utf8.RuneCountInString(strings.TrimSpace(passphrase)) < backupMinPassphrase {
		return ErrBackupPassphraseRequired
	}
	return nil
}

// deriveBackupKey 用 Argon2id 派生 AES-256 密钥；参数必须来自当前允许的固定配置。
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
