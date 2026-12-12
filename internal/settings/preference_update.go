package settings

import (
	"context"
	"errors"

	"github.com/nsgo-dev/nsgo/core"
)

var (
	ErrPreferenceBusy           = errors.New("settings: preference update is in progress")
	ErrPreferenceConsumed       = errors.New("settings: preference update has ended")
	ErrPreferenceKeyTaken       = errors.New("settings: requested hotkey is taken")
	ErrPreferenceKeyUnavailable = errors.New("settings: requested hotkey is unavailable")
	ErrPreferenceKeyTimeout     = errors.New("settings: requested hotkey confirmation timed out")
	ErrPreferenceKeyRestore     = errors.New("settings: previous hotkey could not be restored")
)

// PreferenceChange 表示整份候选偏好，缺失键恢复默认；Revision 来自准备前的受检快照。
type PreferenceChange struct {
	Revision string
	Values   map[string]string
	// Guard 可选；提供时沿用预览屏障，应用结束不释放它，由同步任务收尾后 Close。
	Guard *PreferenceGuard
}

// PreferenceApplier 在图线程发起平台确认，完成或回退后在应用根作用域下交付一次结果。
// 请求取消仍须清理注册与编辑锁；应用根销毁后不再交付回调，调用方必须同时跟踪其生命周期。
type PreferenceApplier func(context.Context, PreferenceChange, func(error))

// PreferenceUpdate 是一次候选应用的图线程编辑屏障，不允许并发访问。
// ctx 属于这次等待平台注册的操作，并继承可选预览屏障的取消；调用方始终 Close。
// 应用根销毁会释放屏障，借用的 Guard 则仍由其创建方清理。
// 本类型只提交偏好文件，不证明快捷键或其他系统资源已经生效。
type PreferenceUpdate struct {
	owner    *core.Scope
	binding  *preferenceBinding
	ctx      context.Context
	revision string
	values   map[string]string
	closed   bool
	consumed bool
	guard    *PreferenceGuard
}

// ReadPreferenceState 返回正式受检存储的独立快照；不回退到异步 KV 或把失败当成默认值。
// 必须在图线程、准备长任务前读取；候选应用期间拒绝再次捕获不稳定的状态。
func ReadPreferenceState(scope *core.Scope) (PreferenceState, error) {
	if scope == nil || scope.Disposed() {
		return PreferenceState{}, ErrPreferenceStore
	}
	binding := preferenceOwner.Use(scope)
	if binding == nil || binding.store == nil {
		return PreferenceState{}, ErrPreferenceStore
	}
	if binding.failure != nil {
		return PreferenceState{}, binding.failure
	}
	if binding.update != nil || binding.guard != nil {
		return PreferenceState{}, ErrPreferenceBusy
	}
	return binding.state.GetUntracked().Clone(), nil
}

// BeginPreferenceUpdate 在开始异步平台注册前核对原修订号并冻结候选，阻止普通保存与备份覆盖。
// 这里不写磁盘；长任务期间若用户编辑过设置，旧结果须重新准备，不能临时重取修订号覆盖。
func BeginPreferenceUpdate(ctx context.Context, scope *core.Scope, change PreferenceChange) (*PreferenceUpdate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var state PreferenceState
	var err error
	if change.Guard == nil {
		state, err = ReadPreferenceState(scope)
	} else {
		if scope == nil || scope.Disposed() || preferenceOwner.Use(scope) != change.Guard.binding {
			err = ErrPreferenceConflict
		} else {
			state, err = change.Guard.State()
		}
		if err == nil && change.Guard.used {
			err = ErrPreferenceConsumed
		}
	}
	if err != nil {
		return nil, err
	}
	if state.Revision != change.Revision {
		return nil, ErrPreferenceConflict
	}
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		return nil, ErrPreferenceStore
	}
	snapshot, err := codec.Snapshot(change.Values)
	if err != nil {
		return nil, ErrBackupValue
	}
	values, err := codec.Values(snapshot)
	if err != nil {
		return nil, ErrBackupValue
	}
	operation, cancel := context.WithCancel(ctx)
	update := &PreferenceUpdate{
		binding: preferenceOwner.Use(scope), ctx: operation, revision: change.Revision, values: values, guard: change.Guard,
	}
	stopGuard := func() bool { return false }
	if update.guard != nil {
		update.guard.used = true
		stopGuard = context.AfterFunc(update.guard.ctx, cancel)
	}
	scope.Run(func() {
		update.owner = scope.Child()
		update.owner.Run(func() {
			update.owner.Cleanup(func() {
				update.closed = true
				stopGuard()
				cancel()
				if update.binding.update == update {
					update.binding.update = nil
				}
			})
		})
	})
	update.binding.update = update
	return update, nil
}

// Context 是此次应用的生命周期，组合请求取消与可选预览屏障关闭。
// 平台等待必须监听它；仅对 BeginPreferenceUpdate 成功返回的对象调用。
func (update *PreferenceUpdate) Context() context.Context {
	return update.ctx
}

// Hotkey 返回候选要求的规范快捷键，包括缺失键对应的产品默认组合。
func (update *PreferenceUpdate) Hotkey() string {
	if update != nil {
		if key, valid := NormalizeHotkey(update.values[hotkeyStorageKey]); valid {
			return key
		}
	}
	return DefaultHotkey
}

// Commit 在宿主已确认平台资源后尝试一次整份文件提交；任何结果均消费候选。
// 普通应用释放屏障；借用 Guard 的应用只结束本次更新，仍保留预览编辑权。
// 晚到取消不否定已经确认的文件写入；替换结果不确定时仍沿用存储的禁止继续写入状态。
func (update *PreferenceUpdate) Commit(ctx context.Context) (PreferenceState, error) {
	if update == nil || update.owner == nil || update.binding == nil {
		return PreferenceState{}, ErrPreferenceConsumed
	}
	if update.closed || update.consumed || update.owner.Disposed() {
		return PreferenceState{}, ErrPreferenceConsumed
	}
	update.consumed = true
	defer update.Close()
	if err := update.ctx.Err(); err != nil {
		return PreferenceState{}, err
	}
	if err := ctx.Err(); err != nil {
		return PreferenceState{}, err
	}
	if update.binding.update != update || update.binding.state.GetUntracked().Revision != update.revision {
		return PreferenceState{}, ErrPreferenceConflict
	}
	if update.guard != nil {
		if err := update.guard.check(); err != nil {
			return PreferenceState{}, err
		}
	}
	commitContext, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(update.ctx, cancel)
	defer stop()
	state, err := update.binding.persist(commitContext, update.revision, update.values)
	if err == nil && update.guard != nil {
		update.guard.state = state.Clone()
	}
	return state, err
}

// Close 幂等结束本次更新，不改偏好文件、不撤销提交，也不释放调用方借出的 Guard。
func (update *PreferenceUpdate) Close() {
	if update != nil && update.owner != nil && !update.closed {
		update.owner.Dispose()
	}
}
