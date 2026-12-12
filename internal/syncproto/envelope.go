// Package syncproto 提供主应用同步载荷的非密码学 wire 合同。
//
// 本包只负责 envelope 的结构、版本和输入边界，不实现口令派生、加密、
// 解密或远端传输。具体 KDF 与 AEAD 必须在安全评审后确定，不能由本包
// 擅自把占位符替换成算法。
package syncproto

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// ProtocolName 是同步 envelope 的固定协议名称。
	ProtocolName = "nspark.sync"
	// CurrentVersion 是当前 envelope 协议版本。
	CurrentVersion uint32 = 1
	// CurrentSchemaVersion 是当前加密明文载荷的 schema 版本。
	CurrentSchemaVersion uint32 = 1

	// PendingKDF 保留同步口令 KDF 的待定占位符。
	PendingKDF = "Argon2id"
	// PendingAEAD 保留同步载荷 AEAD 的待定占位符。
	PendingAEAD = "XChaCha20-Poly1305"

	maxEnvelopeBytes     = 128 << 20
	maxAlgorithmBytes    = 128
	maxGenerationBytes   = 256
	maxSaltEncodedBytes  = 1024
	maxNonceEncodedBytes = 1024
	maxCiphertextBytes   = 96 << 20
)

var (
	// ErrInvalidEnvelope 表示 envelope 的结构或字段不满足 wire 合同。
	ErrInvalidEnvelope = errors.New("syncproto: invalid envelope")
	// ErrUnsupportedVersion 表示 envelope 协议版本无法由当前宿主处理。
	ErrUnsupportedVersion = errors.New("syncproto: unsupported envelope version")
	// ErrUnsupportedSchema 表示加密明文载荷版本无法由当前宿主处理。
	ErrUnsupportedSchema = errors.New("syncproto: unsupported payload schema")
)

// Envelope 是写入同步目标的最小加密载荷外壳。
//
// Salt、Nonce 和 Ciphertext 均使用标准 Base64 编码；AEAD 的认证标签应随
// Ciphertext 一起编码。字段中没有明文配置数据，口令和派生密钥也不属于
// envelope。算法字段当前只作版本化标识，具体值仍由安全评审决定。
type Envelope struct {
	Protocol      string `json:"protocol"`
	Version       uint32 `json:"version"`
	SchemaVersion uint32 `json:"schemaVersion"`
	KDF           string `json:"kdf"`
	AEAD          string `json:"aead"`
	Salt          string `json:"salt"`
	Nonce         string `json:"nonce"`
	Ciphertext    string `json:"ciphertext"`
	Generation    string `json:"generation"`
}

// Encode 校验并编码一个同步 envelope。
//
// Encode 不进行加密，也不会从明文配置构造 envelope；调用方必须先使用
// 已经定稿并经过评审的密码学适配器产生字段，再交给本函数编码。
func Encode(envelope Envelope) ([]byte, error) {
	if err := Validate(envelope); err != nil {
		return nil, err
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("%w: encode: %v", ErrInvalidEnvelope, err)
	}
	if len(data) > maxEnvelopeBytes {
		return nil, fmt.Errorf("%w: encoded envelope exceeds limit", ErrInvalidEnvelope)
	}
	return data, nil
}

// Decode 严格解析并校验一个同步 envelope。
//
// 未知 JSON 字段、协议版本、载荷 schema、Base64 字段或长度越界都会失败；
// 失败时不返回可供调用方误用的部分 envelope。
func Decode(data []byte) (Envelope, error) {
	if len(data) == 0 || len(data) > maxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("%w: encoded size", ErrInvalidEnvelope)
	}

	var envelope Envelope
	if err := json.Unmarshal(data, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return Envelope{}, fmt.Errorf("%w: decode: %v", ErrInvalidEnvelope, err)
	}
	if err := Validate(envelope); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// Validate 检查 envelope 的协议版本、字段格式和大小，不改变输入。
func Validate(envelope Envelope) error {
	if envelope.Protocol != ProtocolName {
		return fmt.Errorf("%w: protocol", ErrInvalidEnvelope)
	}
	if envelope.Version != CurrentVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedVersion, envelope.Version)
	}
	if envelope.SchemaVersion != CurrentSchemaVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedSchema, envelope.SchemaVersion)
	}
	if err := validateIdentifier("kdf", envelope.KDF); err != nil {
		return err
	}
	if err := validateIdentifier("aead", envelope.AEAD); err != nil {
		return err
	}
	if err := validateBase64Field("salt", envelope.Salt, maxSaltEncodedBytes, false); err != nil {
		return err
	}
	if err := validateBase64Field("nonce", envelope.Nonce, maxNonceEncodedBytes, false); err != nil {
		return err
	}
	if err := validateBase64Field("ciphertext", envelope.Ciphertext, maxCiphertextBytes, true); err != nil {
		return err
	}
	if err := validateGeneration(envelope.Generation); err != nil {
		return err
	}
	return nil
}

func validateIdentifier(name, value string) error {
	if value == "" || len(value) > maxAlgorithmBytes || !utf8.ValidString(value) ||
		strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, name)
	}
	return nil
}

func validateGeneration(value string) error {
	if value == "" || len(value) > maxGenerationBytes || !utf8.ValidString(value) ||
		strings.ContainsRune(value, '\x00') {
		return fmt.Errorf("%w: invalid generation", ErrInvalidEnvelope)
	}
	return nil
}

func validateBase64Field(name, value string, maxEncodedBytes int, allowEmptyDecoded bool) error {
	if value == "" || len(value) > maxEncodedBytes || strings.ContainsAny(value, " \t\r\n") {
		return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, name)
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || (!allowEmptyDecoded && len(decoded) == 0) || len(decoded) > maxCiphertextBytes {
		return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, name)
	}
	return nil
}
