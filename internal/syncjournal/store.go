package syncjournal

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

// Store 在宿主指定的独占目录内保存单个 profile 的记录；不负责创建父目录。
// 文件 Sync 后同目录替换，进程锁防止协作写入者竞争；不承诺断电一致性、
// 与远端或设置数据库的原子事务，也不隔离同一用户下的恶意程序。
type Store struct {
	mu      sync.Mutex
	root    *os.Root
	lock    *os.File
	profile string
	// 仅供同包故障注入测试使用，正常路径调用根目录约束的替换操作。
	replace func(string, string) error
}

func Open(directory, profile string) (*Store, error) {
	if !supportedPlatform {
		return nil, ErrUnsupportedPlatform
	}
	if directory == "" || !filepath.IsAbs(directory) {
		return nil, ErrInvalidRoot
	}
	if _, err := encodeState(profile, State{Revision: rand.Text()}); err != nil {
		return nil, err
	}
	info, err := os.Lstat(directory)
	if err != nil || unsafeInfo(info) || !info.IsDir() {
		return nil, ErrInvalidRoot
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, ErrInvalidRoot
	}
	store := &Store{root: root, profile: profile, replace: root.Rename}
	ready := false
	defer func() {
		if !ready {
			_ = store.Close()
		}
	}()
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(info, rootInfo) {
		return nil, ErrInvalidRoot
	}
	lockInfo, err := root.Lstat(lockFilename)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrIO
	}
	if err == nil && (unsafeInfo(lockInfo) || !lockInfo.Mode().IsRegular()) {
		return nil, ErrInvalidRoot
	}
	store.lock, err = root.OpenFile(lockFilename, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, ErrIO
	}
	openedInfo, err := store.lock.Stat()
	if err != nil || unsafeInfo(openedInfo) || !openedInfo.Mode().IsRegular() {
		return nil, ErrInvalidRoot
	}
	if lockInfo != nil && !os.SameFile(lockInfo, openedInfo) {
		return nil, ErrInvalidRoot
	}
	if err := acquireLock(store.lock); err != nil {
		return nil, err
	}
	finalInfo, err := root.Lstat(lockFilename)
	if err != nil || unsafeInfo(finalInfo) || !os.SameFile(openedInfo, finalInfo) {
		return nil, ErrInvalidRoot
	}
	if _, err := store.load(); err != nil {
		return nil, err
	}
	ready = true
	return store, nil
}

func (store *Store) Close() error {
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
		return ErrIO
	}
	return nil
}

// Profile 返回打开时固定的本机目标标识，不包含地址或访问凭据。
func (store *Store) Profile() string {
	if store == nil {
		return ""
	}
	return store.profile
}

// CheckDirectory 确认配套配置与日志使用同一已打开目录，不能仅比较可能被替换的路径字符串。
// 不取得 directory 的所有权；调用方在核对期间保持句柄存活。
func (store *Store) CheckDirectory(ctx context.Context, directory *os.Root) error {
	if store == nil {
		return ErrClosed
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if store.root == nil {
		return ErrClosed
	}
	if directory == nil {
		return ErrInvalidRoot
	}
	expected, err := directory.Stat(".")
	if err != nil {
		return ErrInvalidRoot
	}
	actual, err := store.root.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		return ErrInvalidRoot
	}
	return ctx.Err()
}

func (store *Store) Load(ctx context.Context) (State, error) {
	if store == nil {
		return State{}, ErrClosed
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	state, err := store.load()
	if err != nil {
		return State{}, err
	}
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	return state, nil
}

// Stage 在任何网络写入前保存恢复候选，拒绝覆盖尚未处理的记录。
// expectedRevision 必须来自本次准备时读取的 State，而不是提交前临时重读的值。
func (store *Store) Stage(ctx context.Context, expectedRevision string, pending Pending) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending != nil {
			return ErrPending
		}
		if pending.ConfirmedVersion != "" {
			return ErrInvalidState
		}
		state.Pending = &pending
		return nil
	})
}

// DiscardUnconfirmed 仅在用户确认放弃且上层重新核对远端后调用，保留上一份已应用配对。
func (store *Store) DiscardUnconfirmed(ctx context.Context, expectedRevision string) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending == nil || state.Pending.ConfirmedVersion != "" {
			return ErrConflict
		}
		state.Pending = nil
		return nil
	})
}

// Confirm 记录已经收到的远端版本，不清理提交前本地快照，也不推进基线。
func (store *Store) Confirm(ctx context.Context, expectedRevision, remoteVersion string) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending == nil || remoteVersion == "" {
			return ErrNotConfirmed
		}
		if state.Pending.ConfirmedVersion != "" && state.Pending.ConfirmedVersion != remoteVersion {
			return ErrConflict
		}
		state.Pending.ConfirmedVersion = remoteVersion
		return nil
	})
}

// Complete 只能在本地应用并持久化成功后调用。失败时保留待恢复记录，不能仅因
// 远端提交成功就调用它，否则未安装的插件或未应用设置会被错误视作共同基线。
func (store *Store) Complete(ctx context.Context, expectedRevision string) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending == nil || state.Pending.ConfirmedVersion == "" {
			return ErrNotConfirmed
		}
		if len(state.Checkpoint) != 0 {
			return ErrCheckpointRequired
		}
		state.Baseline = state.Pending.Candidate
		state.Pending = nil
		return nil
	})
}

// CompleteWithCheckpoint 在一次本机文件替换中发布基线和应用检查点，避免两文件错配。
// 调用方必须先验证本地应用完成，并认证检查点与 profile、候选及领域数据的关联。
// 本层只校验密文外壳，失败须重读核对；不证明远端或系统资源的事务原子性。
func (store *Store) CompleteWithCheckpoint(
	ctx context.Context,
	expectedRevision string,
	checkpoint []byte,
) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending == nil || state.Pending.ConfirmedVersion == "" {
			return ErrNotConfirmed
		}
		if len(checkpoint) == 0 {
			return ErrCheckpointRequired
		}
		state.Baseline = state.Pending.Candidate
		state.Checkpoint = checkpoint
		state.Pending = nil
		return nil
	})
}

// RekeyApplied 原子替换已应用基线及其检查点的加密外壳，不改变领域数据和代次。
// 调用方必须先用旧口令认证并用新口令重新加密；本层只负责本地 CAS，不接触口令。
func (store *Store) RekeyApplied(
	ctx context.Context,
	expectedRevision string,
	baseline, checkpoint []byte,
) (State, error) {
	return store.change(ctx, expectedRevision, func(state *State) error {
		if state.Pending != nil {
			return ErrPending
		}
		if len(state.Checkpoint) == 0 || len(baseline) == 0 || len(checkpoint) == 0 {
			return ErrCheckpointRequired
		}
		previous, err := syncproto.Decode(state.Baseline)
		if err != nil {
			return ErrInvalidState
		}
		next, err := syncproto.Decode(baseline)
		if err != nil || previous.Generation != next.Generation || previous.SchemaVersion != next.SchemaVersion {
			return ErrInvalidState
		}
		state.Baseline, state.Checkpoint = baseline, checkpoint
		return nil
	})
}

func (store *Store) change(ctx context.Context, expected string, apply func(*State) error) (State, error) {
	if store == nil {
		return State{}, ErrClosed
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	state, err := store.load()
	if err != nil {
		return State{}, err
	}
	if state.Revision != expected {
		return State{}, ErrConflict
	}
	if err := apply(&state); err != nil {
		return State{}, err
	}
	state.Revision = rand.Text()
	data, err := encodeState(store.profile, state)
	if err != nil {
		return State{}, err
	}
	if err := store.save(ctx, data); err != nil {
		return State{}, err
	}
	return state.Clone(), nil
}

func (store *Store) load() (State, error) {
	if store.root == nil {
		return State{}, ErrClosed
	}
	info, err := store.root.Lstat(stateFilename)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, ErrIO
	}
	if unsafeInfo(info) || !info.Mode().IsRegular() || info.Size() > maxStateBytes {
		return State{}, ErrInvalidState
	}
	file, err := store.root.Open(stateFilename)
	if err != nil {
		return State{}, ErrIO
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return State{}, ErrInvalidState
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStateBytes+1))
	if err != nil {
		return State{}, ErrIO
	}
	return decodeState(store.profile, data)
}

func (store *Store) save(ctx context.Context, data []byte) error {
	name := ".pending-" + rand.Text()
	file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrIO
	}
	defer store.root.Remove(name)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if errors.Join(writeErr, syncErr, closeErr) != nil {
		return ErrIO
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.replace(name, stateFilename); err != nil {
		// 替换错误可能伴随已发生的目录项变化；后续必须 Load 重新核对。
		return ErrIO
	}
	return nil
}
