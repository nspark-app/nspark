package syncdata

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncpayload"
)

const (
	storeFilename   = "data.json"
	storeLockname   = "data.lock"
	storeFormat     = "nspark.syncdata"
	storeVersion    = 1
	storeKeyBytes   = 32
	storeNonceBytes = 12
	storeTagBytes   = 16
)

// 文件包含 GCM 认证标签、Base64 密文和 JSON 元数据，明文仍受同步载荷上限约束。
func maxStoreFileBytes() int {
	return base64.StdEncoding.EncodedLen(syncpayload.MaxBytes+storeTagBytes) + (16 << 10)
}

var (
	ErrStore          = errors.New("syncdata: store unavailable")
	ErrStoreLocked    = errors.New("syncdata: store already open")
	ErrStoreConflict  = errors.New("syncdata: store revision changed")
	ErrStoreUncertain = errors.New("syncdata: store commit requires reopening")
	ErrInvalidKey     = errors.New("syncdata: invalid local key")
	ErrStoreFormat    = errors.New("syncdata: invalid store file")
)

// StoreState 是一次已经确认写入本地文件的自定义数据快照。
type StoreState struct {
	Revision string
	Records  Records
}

func (state StoreState) Clone() StoreState {
	return StoreState{Revision: state.Revision, Records: cloneRecords(state.Records)}
}

// Store 将自定义数据保存为本地口令无关的 AEAD 密文文件。
// key 由组合根从当前用户凭据存储读取；本类型不持久化或记录该密钥。
type Store struct {
	mu        sync.Mutex
	root      *os.Root
	lock      *os.File
	key       []byte
	codec     *syncpayload.Codec
	state     StoreState
	uncertain bool
	replace   func(string, string) error
}

// NewKey 生成供本地 Store 使用的随机密钥。调用方负责将它交给本机凭据存储。
func NewKey() ([]byte, error) {
	key := make([]byte, storeKeyBytes)
	if _, err := rand.Read(key); err != nil {
		clear(key)
		return nil, fmt.Errorf("%w: generate key", ErrInvalidKey)
	}
	return key, nil
}

// OpenStore 要求目录已经由宿主创建并且是安全的普通目录；不会创建父目录。
func OpenStore(ctx context.Context, directory string, key []byte) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(key) != storeKeyBytes {
		return nil, ErrInvalidKey
	}
	if !storePlatformSupported || directory == "" || !filepath.IsAbs(directory) {
		return nil, ErrStore
	}
	info, err := os.Lstat(directory)
	if err != nil || unsafeStoreInfo(info) || !info.IsDir() {
		return nil, ErrStore
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, ErrStore
	}
	store := &Store{root: root, key: bytesClone(key), replace: root.Rename}
	ready := false
	defer func() {
		if !ready {
			_ = store.Close()
		}
	}()
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(info, rootInfo) {
		return nil, ErrStore
	}
	lockInfo, err := root.Lstat(storeLockname)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrStore
	}
	if err == nil && (unsafeStoreInfo(lockInfo) || !lockInfo.Mode().IsRegular()) {
		return nil, ErrStore
	}
	store.lock, err = root.OpenFile(storeLockname, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, ErrStore
	}
	openedInfo, err := store.lock.Stat()
	if err != nil || unsafeStoreInfo(openedInfo) || !openedInfo.Mode().IsRegular() {
		return nil, ErrStore
	}
	if lockInfo != nil && !os.SameFile(lockInfo, openedInfo) {
		return nil, ErrStore
	}
	if err := lockSyncData(store.lock); err != nil {
		return nil, err
	}
	finalInfo, err := root.Lstat(storeLockname)
	if err != nil || unsafeStoreInfo(finalInfo) || !os.SameFile(openedInfo, finalInfo) {
		return nil, ErrStore
	}
	store.codec, err = resolveStoreCodec()
	if err != nil {
		return nil, ErrStore
	}
	store.state, err = store.read(ctx)
	if err != nil {
		return nil, err
	}
	ready = true
	return store, nil
}

// Close 关闭本地文件句柄并清除 Store 持有的密钥副本。
func (store *Store) Close() error {
	if store == nil {
		return nil
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	clear(store.key)
	store.key = nil
	store.state = StoreState{}
	var err error
	if store.lock != nil {
		err = store.lock.Close()
		store.lock = nil
	}
	if store.root != nil {
		err = errors.Join(err, store.root.Close())
		store.root = nil
	}
	if err != nil {
		return ErrStore
	}
	return nil
}

// Snapshot 返回最近一次确认写入的独立状态；损坏或读取失败不会当作空数据。
func (store *Store) Snapshot() (StoreState, error) {
	if store == nil {
		return StoreState{}, ErrStore
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := store.available(); err != nil {
		return StoreState{}, err
	}
	return store.state.Clone(), nil
}

// VerifiedSnapshot 在后台重新读取并认证磁盘文件，防止用已失效的内存快照同步。
func (store *Store) VerifiedSnapshot(ctx context.Context) (StoreState, error) {
	if store == nil {
		return StoreState{}, ErrStore
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := store.available(); err != nil {
		return StoreState{}, err
	}
	return store.verifyLocked(ctx)
}

func (store *Store) verifyLocked(ctx context.Context) (StoreState, error) {
	current, err := store.read(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return StoreState{}, err
	}
	if err != nil || current.Revision != store.state.Revision || !Equal(current.Records, store.state.Records) {
		store.uncertain = true
		return StoreState{}, ErrStoreUncertain
	}
	return current, nil
}

// Replace 以 expected 修订号提交完整本地数据；写入失败不报告成功。
func (store *Store) Replace(ctx context.Context, expected string, records Records) (StoreState, error) {
	if store == nil {
		return StoreState{}, ErrStore
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return StoreState{}, err
	}
	if err := store.available(); err != nil {
		return StoreState{}, err
	}
	if store.state.Revision != expected {
		return StoreState{}, ErrStoreConflict
	}
	validated, err := validateRecords(records)
	if err != nil {
		return StoreState{}, err
	}
	if _, err := store.verifyLocked(ctx); err != nil {
		return StoreState{}, err
	}
	if expected != "" && Equal(store.state.Records, validated) {
		return store.state.Clone(), nil
	}
	next := StoreState{Revision: rand.Text(), Records: validated}
	data, err := store.encode(next)
	if err != nil {
		return StoreState{}, err
	}
	if err := store.save(ctx, data); err != nil {
		return StoreState{}, err
	}
	store.state = next
	return next.Clone(), nil
}

func (store *Store) available() error {
	if store.root == nil || len(store.key) != storeKeyBytes || store.codec == nil {
		return ErrStore
	}
	if store.uncertain {
		return ErrStoreUncertain
	}
	return nil
}

type storeEnvelope struct {
	Format     string `json:"format"`
	Version    uint32 `json:"version"`
	Revision   string `json:"revision"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

var resolveStoreEnvelopeSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object", Required: []string{"format", "version", "revision", "nonce", "ciphertext"},
		Properties: map[string]*jsonschema.Schema{
			"format":     {Const: jsonschema.Ptr(any(storeFormat))},
			"version":    {Const: jsonschema.Ptr(any(float64(storeVersion)))},
			"revision":   {Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64), Pattern: `^[A-Z2-7]+$`},
			"nonce":      {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(base64.StdEncoding.EncodedLen(storeNonceBytes))},
			"ciphertext": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(base64.StdEncoding.EncodedLen(syncpayload.MaxBytes + storeTagBytes))},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

var resolveStoreCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	return syncpayload.New(1, Schema())
})

func (store *Store) read(ctx context.Context) (StoreState, error) {
	if err := ctx.Err(); err != nil {
		return StoreState{}, err
	}
	info, err := store.root.Lstat(storeFilename)
	if errors.Is(err, fs.ErrNotExist) {
		return StoreState{Records: Records{}}, ctx.Err()
	}
	if err != nil || unsafeStoreInfo(info) || !info.Mode().IsRegular() || info.Size() > int64(maxStoreFileBytes()) {
		return StoreState{}, ErrStore
	}
	file, err := store.root.Open(storeFilename)
	if err != nil {
		return StoreState{}, ErrStore
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return StoreState{}, ErrStore
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(maxStoreFileBytes())+1))
	if err != nil || len(data) == 0 || len(data) > maxStoreFileBytes() {
		return StoreState{}, ErrStore
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return StoreState{}, ErrStoreFormat
	}
	schema, err := resolveStoreEnvelopeSchema()
	if err != nil || schema.Validate(raw) != nil {
		return StoreState{}, ErrStoreFormat
	}
	var envelope storeEnvelope
	if err := json.Unmarshal(data, &envelope, json.RejectUnknownMembers(true)); err != nil {
		return StoreState{}, ErrStoreFormat
	}
	nonce, err := base64.StdEncoding.Strict().DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != storeNonceBytes {
		return StoreState{}, ErrStoreFormat
	}
	ciphertext, err := base64.StdEncoding.Strict().DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) < storeTagBytes || len(ciphertext) > syncpayload.MaxBytes+storeTagBytes {
		return StoreState{}, ErrStoreFormat
	}
	block, err := aes.NewCipher(store.key)
	if err != nil {
		return StoreState{}, ErrStore
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return StoreState{}, ErrStore
	}
	plain, err := aead.Open(nil, nonce, ciphertext, store.aad(envelope))
	if err != nil {
		return StoreState{}, ErrStoreFormat
	}
	defer clear(plain)
	snapshot, err := store.codec.Decode(plain)
	if err != nil {
		return StoreState{}, ErrStoreFormat
	}
	records, err := List(snapshot)
	if err != nil {
		return StoreState{}, ErrStoreFormat
	}
	return StoreState{Revision: envelope.Revision, Records: records}, ctx.Err()
}

func (store *Store) encode(state StoreState) ([]byte, error) {
	snapshot, err := Capture(state.Records, nil)
	if err != nil {
		return nil, err
	}
	plain, err := store.codec.Encode(snapshot)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	block, err := aes.NewCipher(store.key)
	if err != nil {
		return nil, ErrStore
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrStore
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, ErrStore
	}
	envelope := storeEnvelope{Format: storeFormat, Version: storeVersion, Revision: state.Revision,
		Nonce: base64.StdEncoding.EncodeToString(nonce)}
	envelope.Ciphertext = base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, plain, store.aad(envelope)))
	data, err := json.Marshal(envelope)
	if err != nil || len(data) > maxStoreFileBytes() {
		return nil, ErrStoreFormat
	}
	return data, nil
}

func (store *Store) aad(envelope storeEnvelope) []byte {
	data, _ := json.Marshal(struct {
		Format   string `json:"format"`
		Version  uint32 `json:"version"`
		Revision string `json:"revision"`
		Nonce    string `json:"nonce"`
	}{envelope.Format, envelope.Version, envelope.Revision, envelope.Nonce})
	return data
}

func (store *Store) save(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := ".data-" + rand.Text()
	file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrStore
	}
	defer store.root.Remove(name)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if errors.Join(writeErr, syncErr, closeErr) != nil {
		return ErrStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.replace(name, storeFilename); err != nil {
		store.uncertain = true
		return ErrStoreUncertain
	}
	return nil
}

func validateRecords(records Records) (Records, error) {
	snapshot, err := Capture(records, nil)
	if err != nil {
		return Records{}, err
	}
	return List(snapshot)
}

func cloneRecords(records Records) Records {
	return Records{Commands: slices.Clone(records.Commands), Aliases: slices.Clone(records.Aliases), Secrets: slices.Clone(records.Secrets)}
}

func bytesClone(value []byte) []byte {
	return append([]byte(nil), value...)
}
