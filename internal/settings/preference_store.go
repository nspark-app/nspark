package settings

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncmerge"
)

const (
	preferenceFilename = "preferences.json"
	preferenceLockname = "preferences.lock"
	maxPreferenceFile  = 64 << 10
)

var (
	ErrPreferenceStore     = errors.New("settings: preference store unavailable")
	ErrPreferenceConflict  = errors.New("settings: preferences changed")
	ErrPreferenceUncertain = errors.New("settings: preference commit requires reopening")
)

// PreferenceState 是六项可同步偏好的独立快照，缺失键表示产品默认值。
// Revision 仅用于本机比较，不上传；空修订号表示文件尚不存在、需要一次迁移。
type PreferenceState struct {
	Revision string
	Values   map[string]string
}

func (state PreferenceState) Clone() PreferenceState {
	state.Values = maps.Clone(state.Values)
	return state
}

// PreferenceStore 在单一文件内提交完整偏好；不存凭据、统计标识或插件数据。
// 文件 Sync 后同目录替换，不承诺断电一致性或与系统快捷键、同步日志的原子事务。
// 替换结果不确定时拒绝后续读写，须关闭后重开核对，不能用旧内存覆盖未知磁盘状态。
type PreferenceStore struct {
	mu    sync.Mutex
	root  *os.Root
	lock  *os.File
	codec *SyncPreferencesCodec
	state PreferenceState
	// damaged 仅在应用启动的只读恢复模式保留，空文件与文件缺失必须区分。
	damaged   []byte
	uncertain bool
	replace   func(string, string) error
}

// OpenPreferenceStore 要求宿主给出已存在的独占绝对目录；本函数不创建父目录。
func OpenPreferenceStore(ctx context.Context, directory string) (*PreferenceStore, error) {
	return openPreferenceStore(ctx, directory, false)
}

func openPreferenceStore(ctx context.Context, directory string, recovery bool) (*PreferenceStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !preferencePlatformSupported || directory == "" || !filepath.IsAbs(directory) {
		return nil, ErrPreferenceStore
	}
	info, err := os.Lstat(directory)
	if err != nil || preferenceUnsafeInfo(info) || !info.IsDir() {
		return nil, ErrPreferenceStore
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, ErrPreferenceStore
	}
	store := &PreferenceStore{root: root, replace: root.Rename}
	ready := false
	defer func() {
		if !ready {
			_ = store.Close()
		}
	}()
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(info, rootInfo) {
		return nil, ErrPreferenceStore
	}
	lockInfo, err := root.Lstat(preferenceLockname)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrPreferenceStore
	}
	if err == nil && (preferenceUnsafeInfo(lockInfo) || !lockInfo.Mode().IsRegular()) {
		return nil, ErrPreferenceStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	store.lock, err = root.OpenFile(preferenceLockname, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, ErrPreferenceStore
	}
	openedInfo, err := store.lock.Stat()
	if err != nil || preferenceUnsafeInfo(openedInfo) || !openedInfo.Mode().IsRegular() {
		return nil, ErrPreferenceStore
	}
	if lockInfo != nil && !os.SameFile(lockInfo, openedInfo) {
		return nil, ErrPreferenceStore
	}
	if err := lockPreferences(store.lock); err != nil {
		return nil, ErrPreferenceStore
	}
	finalInfo, err := root.Lstat(preferenceLockname)
	if err != nil || preferenceUnsafeInfo(finalInfo) || !os.SameFile(openedInfo, finalInfo) {
		return nil, ErrPreferenceStore
	}
	store.codec, err = NewSyncPreferencesCodec()
	if err != nil {
		return nil, ErrPreferenceStore
	}
	data, err := store.readBytes(ctx)
	if err != nil {
		return nil, err
	}
	store.state, err = store.decode(ctx, data)
	if err != nil {
		if !recovery || !errors.Is(err, errDamagedPreferences) {
			return nil, err
		}
		store.damaged = data
	}
	ready = true
	return store, nil
}

func (store *PreferenceStore) Close() error {
	if store == nil {
		return nil
	}
	store.mu.Lock()
	defer store.mu.Unlock()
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
		return ErrPreferenceStore
	}
	return nil
}

// Snapshot 返回上次已确认的磁盘快照；它不把读取失败当作未配置。
func (store *PreferenceStore) Snapshot() (PreferenceState, error) {
	if store == nil {
		return PreferenceState{}, ErrPreferenceStore
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := store.available(); err != nil {
		return PreferenceState{}, err
	}
	return store.state.Clone(), nil
}

// Replace 按准备时的修订号提交全部六项偏好；未提供的键恢复默认，而非保留旧值。
// 返回 nil 错误表示文件同步和替换均已确认；晚到取消不否定已发生的提交。
func (store *PreferenceStore) Replace(ctx context.Context, expected string, values map[string]string) (PreferenceState, error) {
	if store == nil {
		return PreferenceState{}, ErrPreferenceStore
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return PreferenceState{}, err
	}
	if err := store.available(); err != nil {
		return PreferenceState{}, err
	}
	if store.state.Revision != expected {
		return PreferenceState{}, ErrPreferenceConflict
	}
	snapshot, err := store.codec.Snapshot(values)
	if err != nil {
		return PreferenceState{}, ErrBackupValue
	}
	canonical, err := store.codec.Values(snapshot)
	if err != nil {
		return PreferenceState{}, ErrBackupValue
	}
	current, err := store.read(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return PreferenceState{}, err
	}
	if err != nil || current.Revision != store.state.Revision || !maps.Equal(current.Values, store.state.Values) {
		store.uncertain = true
		return PreferenceState{}, ErrPreferenceUncertain
	}
	if expected != "" && maps.Equal(store.state.Values, canonical) {
		return store.state.Clone(), nil
	}
	return store.commit(ctx, snapshot, canonical)
}

func (store *PreferenceStore) commit(ctx context.Context, snapshot syncmerge.Snapshot, canonical map[string]string) (PreferenceState, error) {
	payload, err := store.codec.Encode(snapshot)
	if err != nil {
		return PreferenceState{}, ErrBackupValue
	}
	next := PreferenceState{Revision: rand.Text(), Values: canonical}
	data, err := json.Marshal(preferenceDocument{
		Format: "nspark.preferences", Version: 1, Revision: next.Revision, Payload: payload,
	})
	if err != nil || len(data) > maxPreferenceFile {
		return PreferenceState{}, ErrBackupValue
	}
	if err := store.save(ctx, data); err != nil {
		return PreferenceState{}, err
	}
	store.state = next
	return next.Clone(), nil
}

func (store *PreferenceStore) available() error {
	if store.root == nil || store.damaged != nil {
		return ErrPreferenceStore
	}
	if store.uncertain {
		return ErrPreferenceUncertain
	}
	return nil
}

type preferenceDocument struct {
	Format   string         `json:"format"`
	Version  uint32         `json:"version"`
	Revision string         `json:"revision"`
	Payload  jsontext.Value `json:"payload"`
}

var preferenceDocumentSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object", Required: []string{"format", "version", "revision", "payload"},
		Properties: map[string]*jsonschema.Schema{
			"format":   {Const: jsonschema.Ptr(any("nspark.preferences"))},
			"version":  {Const: jsonschema.Ptr(any(1.0))},
			"revision": {Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64), Pattern: `^[A-Z2-7]+$`},
			"payload":  {Type: "object"},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

func (store *PreferenceStore) read(ctx context.Context) (PreferenceState, error) {
	data, err := store.readBytes(ctx)
	if err != nil {
		return PreferenceState{}, err
	}
	return store.decode(ctx, data)
}

func (store *PreferenceStore) readBytes(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := store.root.Lstat(preferenceFilename)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ctx.Err()
	}
	if err != nil || preferenceUnsafeInfo(info) || !info.Mode().IsRegular() || info.Size() > maxPreferenceFile {
		return nil, ErrPreferenceStore
	}
	file, err := store.root.Open(preferenceFilename)
	if err != nil {
		return nil, ErrPreferenceStore
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return nil, ErrPreferenceStore
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPreferenceFile+1))
	if err != nil || len(data) > maxPreferenceFile || int64(len(data)) != openedInfo.Size() {
		return nil, ErrPreferenceStore
	}
	return data, ctx.Err()
}

var errDamagedPreferences = errors.Join(ErrPreferenceStore, errors.New("settings: damaged preference document"))

func (store *PreferenceStore) decode(ctx context.Context, data []byte) (PreferenceState, error) {
	if err := ctx.Err(); err != nil {
		return PreferenceState{}, err
	}
	if data == nil {
		return PreferenceState{Values: make(map[string]string)}, nil
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return PreferenceState{}, errDamagedPreferences
	}
	schema, err := preferenceDocumentSchema()
	if err != nil {
		return PreferenceState{}, ErrPreferenceStore
	}
	if schema.Validate(raw) != nil {
		// 其他产品或更高版本的完整文档不可按损坏文件覆盖。
		if object, ok := raw.(map[string]any); ok {
			if format, exists := object["format"]; exists && format != "nspark.preferences" {
				return PreferenceState{}, ErrPreferenceStore
			}
			if version, exists := object["version"]; exists && version != 1.0 {
				return PreferenceState{}, ErrPreferenceStore
			}
		}
		return PreferenceState{}, errDamagedPreferences
	}
	var document preferenceDocument
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		return PreferenceState{}, errDamagedPreferences
	}
	snapshot, err := store.codec.Decode(document.Payload)
	if err != nil {
		return PreferenceState{}, errDamagedPreferences
	}
	values, err := store.codec.Values(snapshot)
	if err != nil {
		return PreferenceState{}, errDamagedPreferences
	}
	return PreferenceState{Revision: document.Revision, Values: values}, ctx.Err()
}

// recoverDefaults 只接受启动时已读到的同一份损坏内容。先独占创建备份并同步，
// 再走正常的同目录替换，任何阶段失败都不把内存默认值发布成有效偏好。
func (store *PreferenceStore) recoverDefaults(ctx context.Context) (PreferenceState, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.root == nil || store.damaged == nil || store.uncertain {
		return PreferenceState{}, ErrPreferenceStore
	}
	if err := store.checkDamagedFile(ctx); err != nil {
		return PreferenceState{}, err
	}
	if err := store.writeNew("preferences-damaged-"+rand.Text()+".bak", store.damaged); err != nil {
		return PreferenceState{}, err
	}
	defaults := map[string]string{}
	snapshot, err := store.codec.Snapshot(defaults)
	if err != nil {
		return PreferenceState{}, ErrPreferenceStore
	}
	state, err := store.commit(ctx, snapshot, defaults)
	if err == nil {
		store.damaged = nil
	}
	return state, err
}

func (store *PreferenceStore) checkDamagedFile(ctx context.Context) error {
	data, err := store.readBytes(ctx)
	if err != nil {
		return err
	}
	if data == nil || !bytes.Equal(data, store.damaged) {
		return ErrPreferenceConflict
	}
	return nil
}

func (store *PreferenceStore) save(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := ".preferences-" + rand.Text()
	if err := store.writeNew(name, data); err != nil {
		return err
	}
	defer store.root.Remove(name)
	if store.damaged != nil {
		if err := store.checkDamagedFile(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.replace(name, preferenceFilename); err != nil {
		store.uncertain = true
		return ErrPreferenceUncertain
	}
	return nil
}

func (store *PreferenceStore) writeNew(name string, data []byte) error {
	file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrPreferenceStore
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if errors.Join(writeErr, syncErr, closeErr) != nil {
		_ = store.root.Remove(name)
		return ErrPreferenceStore
	}
	return nil
}
