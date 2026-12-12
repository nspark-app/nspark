package settings

import (
	"context"

	"github.com/nsgo-dev/nsgo/core"
)

// PreferenceGuard 在图线程保留六项偏好的编辑权，覆盖捕获、预览、应用和日志收尾。
// 不持有磁盘互斥锁，不冻结插件清单或系统资源；只允许一次候选应用。
// 取消使后续操作失效，但不会提前解除屏障；宿主等待后台任务结束后必须 Close。
type PreferenceGuard struct {
	owner   *core.Scope
	binding *preferenceBinding
	ctx     context.Context
	cancel  context.CancelFunc
	state   PreferenceState
	used    bool
	closed  bool
}

// BeginPreferenceGuard 原子读取受检快照并阻止其他写入，不写文件、不开始网络任务。
// 必须在绑定偏好的应用图线程调用；Scope 销毁也会释放屏障。
func BeginPreferenceGuard(ctx context.Context, scope *core.Scope) (*PreferenceGuard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state, err := ReadPreferenceState(scope)
	if err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	guard := &PreferenceGuard{
		binding: preferenceOwner.Use(scope), ctx: lifetime, cancel: cancel, state: state,
	}
	scope.Run(func() {
		guard.owner = scope.Child()
		guard.owner.Run(func() {
			guard.owner.Cleanup(func() {
				guard.closed = true
				guard.cancel()
				if guard.binding.guard == guard {
					guard.binding.guard = nil
				}
			})
		})
	})
	guard.binding.guard = guard
	return guard, nil
}

// State 返回屏障内的独立快照；成功提交后返回新修订，等待平台注册期间拒绝读取。
// 状态不证明系统资源或同步日志成功，不能只据此推进同步基线。
func (guard *PreferenceGuard) State() (PreferenceState, error) {
	if err := guard.check(); err != nil {
		return PreferenceState{}, err
	}
	if guard.binding.update != nil {
		return PreferenceState{}, ErrPreferenceBusy
	}
	return guard.state.Clone(), nil
}

func (guard *PreferenceGuard) check() error {
	if guard == nil || guard.owner == nil || guard.binding == nil || guard.closed || guard.owner.Disposed() {
		return ErrPreferenceConsumed
	}
	if err := guard.ctx.Err(); err != nil {
		return err
	}
	if guard.binding.failure != nil {
		return guard.binding.failure
	}
	if guard.binding.guard != guard || guard.binding.state.GetUntracked().Revision != guard.state.Revision {
		return ErrPreferenceConflict
	}
	return nil
}

// Close 取消屏障内的应用请求并释放预览所有权；在途 PreferenceUpdate 仍阻止其他写入，
// 直到其提交尝试或清理结束。不删除文件，也不撤销已确认的提交。
func (guard *PreferenceGuard) Close() {
	if guard != nil && guard.owner != nil && !guard.closed {
		guard.owner.Dispose()
	}
}
