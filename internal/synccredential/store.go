// Package synccredential 将同步访问凭据保存到当前 Windows 用户的凭据管理器。
//
// 只使用 NSpark 独立命名空间和不含账号信息的本地随机 ID，不枚举凭据、不写
// 普通配置文件、不联网，不自动保存同步口令。
package synccredential

import (
	"crypto/rand"
	"errors"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// MaxSecretBytes 对齐 Windows CRED_MAX_CREDENTIAL_BLOB_SIZE。
	MaxSecretBytes = 5 * 512
	targetPrefix   = "NSpark/sync/v1/"
)

var (
	ErrInvalidInput        = errors.New("synccredential: invalid input")
	ErrNotFound            = errors.New("synccredential: credential not found")
	ErrUnavailable         = errors.New("synccredential: credential store unavailable")
	ErrInvalidCredential   = errors.New("synccredential: invalid stored credential")
	ErrUnsupportedPlatform = errors.New("synccredential: unsupported platform")

	resolveIDSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
		return (&jsonschema.Schema{
			Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64),
			Pattern: `^[a-z2-7]+$`,
		}).Resolve(nil)
	})
)

// backend 返回独立的秘密切片；调用方负责在使用完毕后清除。
type backend interface {
	get(target string) ([]byte, error)
	set(target string, secret []byte) error
	delete(target string) error
}

// Store 使用当前用户、本机持久化的通用凭据，不在设备间漫游。
// Windows 调用不可中途取消；UI 应通过受生命周期管理的后台任务使用本接口。
// 凭据管理器不隔离同一用户下的其他程序，不能替代插件能力或进程隔离。
type Store struct {
	backend backend
}

func New() *Store {
	return &Store{backend: newPlatformBackend()}
}

// NewID 产生至少 128 位熵的随机 Base32 本地关联 ID。
func NewID() string {
	return strings.ToLower(rand.Text())
}

// Get 返回独立的秘密切片；不存在时返回 ErrNotFound，失败不返回部分数据。
func (store *Store) Get(id string) ([]byte, error) {
	target, err := store.target(id)
	if err != nil {
		return nil, err
	}
	secret, err := store.backend.get(target)
	if err != nil {
		clear(secret)
		return nil, err
	}
	if len(secret) == 0 || len(secret) > MaxSecretBytes {
		clear(secret)
		return nil, ErrInvalidCredential
	}
	return secret, nil
}

// Set 替换指定 ID 的单条秘密，不修改输入；它不提供多凭据事务或 CAS。
// ID 由 NewID 或 syncprofile 的随机实例绑定生成并持久化，不得直接使用账号、URL、令牌或同步口令。
func (store *Store) Set(id string, secret []byte) error {
	target, err := store.target(id)
	if err != nil {
		return err
	}
	if len(secret) == 0 || len(secret) > MaxSecretBytes {
		return ErrInvalidInput
	}
	return store.backend.set(target, secret)
}

// Delete 仅删除指定 ID 的秘密；目标不存在时仍成功，不扫描或清理其他凭据。
func (store *Store) Delete(id string) error {
	target, err := store.target(id)
	if err != nil {
		return err
	}
	err = store.backend.delete(target)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (store *Store) target(id string) (string, error) {
	if store == nil || store.backend == nil {
		return "", ErrUnavailable
	}
	schema, err := resolveIDSchema()
	if err != nil || schema.Validate(id) != nil {
		return "", ErrInvalidInput
	}
	return targetPrefix + id, nil
}
