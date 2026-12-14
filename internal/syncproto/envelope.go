// Package syncproto 提供主应用同步载荷的候选 envelope 编解码及口令加密套件。
//
// Encode、Decode 只校验结构和编码；Cipher 另行固定算法及本地载荷版本、
// 完成认证加解密。本包不定义载荷 schema、不传输或应用数据；候选协议及参数
// 已接入手动同步，仍须安全评审、实机跨设备与性能验证后定稿。
package syncproto

import (
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// ProtocolName 是同步 envelope 的固定协议名称。
	ProtocolName = "nspark.sync"
	// CurrentVersion 是当前内部候选外壳格式版本，不是已冻结的同步协议。
	CurrentVersion uint32 = 1

	maxAlgorithmChars         = 128
	maxGenerationChars        = 256
	maxSaltDecodedBytes       = 768
	maxNonceDecodedBytes      = 768
	maxCiphertextDecodedBytes = 96 << 20
	maxMetadataEncodedBytes   = 16 << 10
)

var (
	maxEnvelopeBytes = base64.StdEncoding.EncodedLen(maxCiphertextDecodedBytes) + maxMetadataEncodedBytes

	// ErrInvalidEnvelope 表示 envelope 的结构或字段不满足 wire 合同。
	ErrInvalidEnvelope = errors.New("syncproto: invalid envelope")
	// ErrUnsupportedVersion 表示外壳格式版本无法由当前编解码器处理。
	ErrUnsupportedVersion = errors.New("syncproto: unsupported envelope version")
)

// Envelope 是写入同步目标的最小加密载荷外壳。
//
// Salt、Nonce 和 Ciphertext 均使用标准 Base64 编码；AEAD 的认证标签应随
// Ciphertext 一起编码。口令和派生密钥不属于 envelope。算法及 schema 字段
// 只作不透明标识，格式校验通过不证明内容已加密、认证成功或算法受支持。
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
// Encode 不进行加密，也不会从明文配置构造 envelope；候选 Cipher.Seal
// 使用本函数编码密文。正式同步只能采用完成评审和兼容性验证的套件。
func Encode(envelope Envelope) ([]byte, error) {
	if err := Validate(envelope); err != nil {
		return nil, err
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("%w: encode", ErrInvalidEnvelope)
	}
	if len(data) > maxEnvelopeBytes {
		return nil, fmt.Errorf("%w: encoded envelope exceeds limit", ErrInvalidEnvelope)
	}
	return data, nil
}

// Decode 严格解析并校验一个同步 envelope。
//
// 未知字段、外壳版本、错误类型、缺失成员和非规范 Base64 都会失败。
// 成功后仍必须由密码学层检查算法、参数和载荷 schema，认证解密成功后才能
// 合并数据；不能把仅通过 Decode 的对象直接应用到本地配置。
func Decode(data []byte) (Envelope, error) {
	if len(data) == 0 || len(data) > maxEnvelopeBytes {
		return Envelope{}, fmt.Errorf("%w: encoded size", ErrInvalidEnvelope)
	}

	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return Envelope{}, fmt.Errorf("%w: decode", ErrInvalidEnvelope)
	}
	if err := validateShape(raw); err != nil {
		return Envelope{}, err
	}
	var envelope Envelope
	if err := json.Unmarshal(data, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return Envelope{}, fmt.Errorf("%w: decode", ErrInvalidEnvelope)
	}
	if err := validateEncoding(envelope); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// Validate 只检查 envelope 格式，不改变输入，不作密码学或兼容性保证。
func Validate(envelope Envelope) error {
	fields := map[string]any{
		"protocol": envelope.Protocol, "version": float64(envelope.Version),
		"schemaVersion": float64(envelope.SchemaVersion), "kdf": envelope.KDF, "aead": envelope.AEAD,
		"salt": envelope.Salt, "nonce": envelope.Nonce, "ciphertext": envelope.Ciphertext,
		"generation": envelope.Generation,
	}
	if err := validateShape(fields); err != nil {
		return err
	}
	return validateEncoding(envelope)
}

func validateEncoding(envelope Envelope) error {
	if envelope.Version != CurrentVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedVersion, envelope.Version)
	}
	if err := validateBase64Field("salt", envelope.Salt, maxSaltDecodedBytes); err != nil {
		return err
	}
	if err := validateBase64Field("nonce", envelope.Nonce, maxNonceDecodedBytes); err != nil {
		return err
	}
	return validateBase64Field("ciphertext", envelope.Ciphertext, maxCiphertextDecodedBytes)
}

func validateBase64Field(name, value string, maxDecodedBytes int) error {
	if value == "" || len(value) > base64.StdEncoding.EncodedLen(maxDecodedBytes) || strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, name)
	}
	// 流式检查尾位和实际字节数，不为校验再分配整份解码后的大载荷。
	decodedBytes, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(value)))
	if err != nil || decodedBytes == 0 || decodedBytes > int64(maxDecodedBytes) {
		return fmt.Errorf("%w: invalid %s", ErrInvalidEnvelope, name)
	}
	return nil
}
