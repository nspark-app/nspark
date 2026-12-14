package syncproto

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	// MaxPlaintextBytes 是候选加密套件的单份明文上限，不是插件存储配额。
	MaxPlaintextBytes = 512 << 10
	// MaxSealedBytes 为 Base64 外壳预留空间，并低于当前 GitHub 适配器的对象上限。
	MaxSealedBytes = 768 << 10

	syncKDF        = "argon2id-v19-m65536-t3-p4"
	syncAEAD       = "aes-256-gcm"
	syncSaltDomain = "nspark.sync.v1\x00"
	syncSaltBytes  = 16
	syncNonceBytes = 12
	syncTagBytes   = 16
	syncKeyBytes   = 32
)

var (
	// ErrInvalidPlaintext 表示代次标识或载荷长度不符合候选协议。
	ErrInvalidPlaintext = errors.New("syncproto: invalid plaintext")
	// ErrInvalidPassphrase 表示口令的 UTF-8 编码或长度不符合输入规则。
	ErrInvalidPassphrase = errors.New("syncproto: invalid passphrase")
	// ErrUnsupportedSuite 拒绝未知算法和未列入固定套件的 KDF 参数。
	ErrUnsupportedSuite = errors.New("syncproto: unsupported cipher suite")
	// ErrUnsupportedSchema 表示载荷版本与本地选定版本不同，或 Cipher 未初始化。
	ErrUnsupportedSchema = errors.New("syncproto: unsupported payload schema")
	// ErrAuthentication 不区分错误口令和密文、认证头被篡改。
	ErrAuthentication     = errors.New("syncproto: authentication failed")
	errCipherConstruction = errors.New("syncproto: cipher construction failed")

	// 整个包最多同时运行一次 KDF；等待可取消，不为取消另起后台计算。
	cryptoSlot = make(chan struct{}, 1)
)

// Plaintext 是认证加密的输入或认证成功后的输出；Data 的结构仍须领域层校验。
// Generation 是不含用户信息的同步代次标识，不提供防回滚或密钥轮换语义。
type Plaintext struct {
	Generation string
	Data       []byte
}

// Cipher 实现同步流程使用的候选口令加密套件，不保存口令或派生密钥。
// 可并发调用；调用期间不得修改输入切片。昂贵的 KDF 应在 UI 图线程外运行。
type Cipher struct {
	schemaVersion uint32
}

// NewCipher 固定本地理解的载荷版本，不能使用远端头字段来选择该版本。
// 本层不定义载荷 schema；调用方解密后仍须完整校验数据，不能直接写入设置。
func NewCipher(schemaVersion uint32) (*Cipher, error) {
	if schemaVersion == 0 {
		return nil, ErrUnsupportedSchema
	}
	return &Cipher{schemaVersion: schemaVersion}, nil
}

// Seal 使用全新随机 salt 和 nonce 加密，不修改输入，不执行文件或网络操作。
// 所有非密文字段均加入 AAD；相同输入的重复加密不会复用密钥及 nonce。
func (codec *Cipher) Seal(ctx context.Context, passphrase []byte, payload Plaintext) ([]byte, error) {
	if err := codec.validateRequest(ctx, passphrase); err != nil {
		return nil, err
	}
	if err := validatePlaintext(payload); err != nil {
		return nil, err
	}
	if err := acquireCrypto(ctx); err != nil {
		return nil, err
	}
	defer func() { <-cryptoSlot }()

	salt := make([]byte, syncSaltBytes)
	nonce := make([]byte, syncNonceBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, errCipherConstruction
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, errCipherConstruction
	}
	envelope := Envelope{
		Protocol: ProtocolName, Version: CurrentVersion, SchemaVersion: codec.schemaVersion,
		KDF: syncKDF, AEAD: syncAEAD, Generation: payload.Generation,
		Salt: base64.StdEncoding.EncodeToString(salt), Nonce: base64.StdEncoding.EncodeToString(nonce),
	}
	associated, err := authenticatedHeader(envelope)
	if err != nil {
		return nil, err
	}
	aead, err := deriveSyncAEAD(ctx, passphrase, salt)
	if err != nil {
		return nil, err
	}
	envelope.Ciphertext = base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, payload.Data, associated))
	encoded, err := Encode(envelope)
	if err != nil {
		return nil, err
	}
	if len(encoded) > MaxSealedBytes {
		return nil, ErrInvalidEnvelope
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return encoded, nil
}

// Open 在认证前拒绝未知算法、载荷版本及异常尺寸；失败不返回部分明文或代次。
// 口令至少包含八个去除首尾空白后的 Unicode 字符，最多 1024 字节；派生时使用
// 原始 UTF-8 字节，不裁剪或规范化。忘记口令无法恢复旧密文。
func (codec *Cipher) Open(ctx context.Context, passphrase, data []byte) (Plaintext, error) {
	if err := codec.validateRequest(ctx, passphrase); err != nil {
		return Plaintext{}, err
	}
	envelope, salt, nonce, ciphertext, err := codec.decodeSealed(data)
	if err != nil {
		return Plaintext{}, err
	}
	associated, err := authenticatedHeader(envelope)
	if err != nil {
		return Plaintext{}, err
	}
	if err := acquireCrypto(ctx); err != nil {
		return Plaintext{}, err
	}
	defer func() { <-cryptoSlot }()

	aead, err := deriveSyncAEAD(ctx, passphrase, salt)
	if err != nil {
		return Plaintext{}, err
	}
	plain, err := aead.Open(nil, nonce, ciphertext, associated)
	if err != nil {
		clear(plain)
		return Plaintext{}, ErrAuthentication
	}
	if err := ctx.Err(); err != nil {
		clear(plain)
		return Plaintext{}, err
	}
	return Plaintext{Generation: envelope.Generation, Data: plain}, nil
}

func (codec *Cipher) validateRequest(ctx context.Context, passphrase []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if codec == nil || codec.schemaVersion == 0 {
		return ErrUnsupportedSchema
	}
	return ValidatePassphrase(passphrase)
}

// ValidatePassphrase 只校验输入，不裁剪或改写实际参与派生的字节。
func ValidatePassphrase(passphrase []byte) error {
	if len(passphrase) > 1024 || !utf8.Valid(passphrase) {
		return ErrInvalidPassphrase
	}
	if utf8.RuneCount(bytes.TrimSpace(passphrase)) < 8 {
		return ErrInvalidPassphrase
	}
	return nil
}

func (codec *Cipher) decodeSealed(data []byte) (Envelope, []byte, []byte, []byte, error) {
	if len(data) == 0 || len(data) > MaxSealedBytes {
		return Envelope{}, nil, nil, nil, ErrInvalidEnvelope
	}
	envelope, err := Decode(data)
	if err != nil {
		return Envelope{}, nil, nil, nil, err
	}
	if envelope.KDF != syncKDF || envelope.AEAD != syncAEAD {
		return Envelope{}, nil, nil, nil, ErrUnsupportedSuite
	}
	if envelope.SchemaVersion != codec.schemaVersion {
		return Envelope{}, nil, nil, nil, ErrUnsupportedSchema
	}
	salt, saltErr := base64.StdEncoding.Strict().DecodeString(envelope.Salt)
	if saltErr != nil || len(salt) != syncSaltBytes {
		return Envelope{}, nil, nil, nil, ErrInvalidEnvelope
	}
	nonce, nonceErr := base64.StdEncoding.Strict().DecodeString(envelope.Nonce)
	if nonceErr != nil || len(nonce) != syncNonceBytes {
		return Envelope{}, nil, nil, nil, ErrInvalidEnvelope
	}
	ciphertext, ciphertextErr := base64.StdEncoding.Strict().DecodeString(envelope.Ciphertext)
	if ciphertextErr != nil || len(ciphertext) <= syncTagBytes || len(ciphertext) > MaxPlaintextBytes+syncTagBytes {
		return Envelope{}, nil, nil, nil, ErrInvalidEnvelope
	}
	return envelope, salt, nonce, ciphertext, nil
}

func authenticatedHeader(envelope Envelope) ([]byte, error) {
	// AAD 固定为按 Envelope 字段顺序编码、ciphertext 置空的紧凑 JSON。
	// 不直接认证原始 JSON 字节，允许远端改变无语义的空白或成员顺序。
	envelope.Ciphertext = ""
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	return encoded, nil
}

func acquireCrypto(ctx context.Context) error {
	select {
	case cryptoSlot <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-cryptoSlot
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func deriveSyncAEAD(ctx context.Context, passphrase, salt []byte) (cipher.AEAD, error) {
	// 固定参数不能由未认证头选择；域分离避免与本地备份等用途共享派生密钥。
	// KDF 本身不可中断，取消在前后生效。clear 不保证运行时及密码库副本被擦除。
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := argon2.IDKey(passphrase, append([]byte(syncSaltDomain), salt...), 3, 64*1024, 4, syncKeyBytes)
	defer clear(key)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errCipherConstruction
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errCipherConstruction
	}
	return aead, nil
}
