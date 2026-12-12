package app

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncprofile"
)

type credentialVault interface {
	Get(string) ([]byte, error)
	Set(string, []byte) error
	Delete(string) error
}

// syncTargetHost 在图线程串行接受动作；后台只处理文件与凭据，不等待图线程回调。
// profile 只由唯一 worker 访问，Close 取消并等待 worker 后释放；页面销毁不销毁长期 profile。
type syncTargetHost struct {
	owner       *core.Scope
	ctx         context.Context
	cancel      context.CancelFunc
	dataDir     string
	credentials credentialVault
	state       *core.Signal[settingsview.SyncTargetState]
	workers     sync.WaitGroup
	profile     *syncprofile.Profile
	busy        bool
	closed      bool
}

func newSyncTargetHost(owner *core.Scope, credentials credentialVault) *syncTargetHost {
	ctx, cancel := context.WithCancel(owner.Context())
	if credentials == nil {
		credentials = synccredential.New()
	}
	host := &syncTargetHost{
		owner: owner, ctx: ctx, cancel: cancel, dataDir: owner.DataDir(), credentials: credentials,
		state: core.NewSignal(owner, settingsview.SyncTargetState{}),
	}
	owner.Cleanup(host.Close)
	host.run(ctx, host.load, nil)
	return host
}

func (host *syncTargetHost) options() settingsview.SyncTargetOptions {
	return settingsview.SyncTargetOptions{
		State: host.state.Get, Configure: host.configure, RemoveCredential: host.removeCredential,
	}
}

func (host *syncTargetHost) load(ctx context.Context) (settingsview.SyncTargetState, error) {
	directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
	if err != nil {
		return settingsview.SyncTargetState{Unavailable: true}, err
	}
	profile, err := syncprofile.Open(host.ctx, directory)
	if errors.Is(err, syncprofile.ErrNotConfigured) {
		return settingsview.SyncTargetState{}, nil
	}
	if err != nil {
		return settingsview.SyncTargetState{Unavailable: true}, err
	}
	host.profile = profile
	state := settingsview.SyncTargetState{Target: profile.Target(), Configured: true}
	secret, err := host.credentials.Get(profile.ID())
	defer clear(secret)
	state.CredentialReady = err == nil && validAccessSecret(secret)
	if errors.Is(err, synccredential.ErrNotFound) {
		return state, nil
	}
	if !state.CredentialReady {
		return state, syncprofile.ErrCredential
	}
	return state, nil
}

// configure 同步复制输入，调用方可在返回后清理原始字节；完成回调只在应用图线程交付。
func (host *syncTargetHost) configure(ctx context.Context, target syncprofile.Target, secret []byte, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	if err := target.Validate(); err != nil {
		done(err)
		return
	}
	if !validAccessSecret(secret) {
		done(synccredential.ErrInvalidInput)
		return
	}
	previous := host.state.GetUntracked()
	if previous.Unavailable {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	copy := bytes.Clone(secret)
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		defer clear(copy)
		return host.save(operation, target, copy, previous)
	}, done)
}

func (host *syncTargetHost) save(
	ctx context.Context,
	target syncprofile.Target,
	secret []byte,
	previous settingsview.SyncTargetState,
) (settingsview.SyncTargetState, error) {
	if err := ctx.Err(); err != nil {
		return previous, err
	}
	if host.profile == nil {
		directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
		if err != nil {
			previous.Unavailable = true
			return previous, err
		}
		if err := ctx.Err(); err != nil {
			return previous, err
		}
		// profile 的所有权来自应用根，不能绑定到单次保存任务或短命页面。
		profile, err := syncprofile.Open(host.ctx, directory)
		if errors.Is(err, syncprofile.ErrNotConfigured) {
			profile, err = syncprofile.Create(host.ctx, directory, target)
		}
		if err != nil {
			previous.Unavailable = true
			return previous, err
		}
		host.profile = profile
	}
	state := settingsview.SyncTargetState{
		Target: host.profile.Target(), Configured: true, CredentialReady: previous.CredentialReady,
	}
	if err := host.profile.Check(ctx); err != nil {
		state.Unavailable = !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
		return state, err
	}
	if state.Target != target {
		return state, syncprofile.ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return state, err
	}
	if err := host.ctx.Err(); err != nil {
		return state, err
	}
	writeErr := host.credentials.Set(host.profile.ID(), secret)
	// 系统调用不可中断；写入后即使取消也核对实际结果，不把成功报告成未保存。
	saved, readErr := host.credentials.Get(host.profile.ID())
	defer clear(saved)
	state.CredentialReady = readErr == nil && validAccessSecret(saved)
	if writeErr != nil || !state.CredentialReady || !bytes.Equal(saved, secret) {
		return state, syncprofile.ErrCredential
	}
	return state, nil
}

// removeCredential 复查固定身份后只删除该 ID；即使系统调用报错也读回实际状态。
func (host *syncTargetHost) removeCredential(ctx context.Context, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	previous := host.state.GetUntracked()
	if previous.Unavailable {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	if !previous.Configured {
		done(syncprofile.ErrNotConfigured)
		return
	}
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		state := previous
		state.Problem = ""
		if host.profile == nil {
			state.Unavailable = true
			return state, syncprofile.ErrInvalidProfile
		}
		if err := host.profile.Check(operation); err != nil {
			state.Unavailable = !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
			return state, err
		}
		if err := operation.Err(); err != nil {
			return state, err
		}
		if err := host.ctx.Err(); err != nil {
			return state, err
		}
		deleteErr := host.credentials.Delete(host.profile.ID())
		secret, readErr := host.credentials.Get(host.profile.ID())
		defer clear(secret)
		state.CredentialReady = readErr == nil && validAccessSecret(secret)
		if deleteErr != nil || !errors.Is(readErr, synccredential.ErrNotFound) {
			return state, syncprofile.ErrCredential
		}
		return state, nil
	}, done)
}

func (host *syncTargetHost) run(
	ctx context.Context,
	work func(context.Context) (settingsview.SyncTargetState, error),
	done func(error),
) {
	host.busy = true
	state := host.state.GetUntracked()
	state.Busy = true
	host.state.Set(state)
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(host.ctx, cancel)
	host.workers.Go(func() {
		defer cancel()
		defer stop()
		state, err := work(operation)
		state.Busy = false
		if err != nil {
			state.Problem = syncTargetProblem(err)
		}
		host.owner.Post(func() {
			if host.closed {
				return
			}
			host.busy = false
			host.state.Set(state)
			if done != nil {
				done(err)
			}
		})
	})
}

// Close 只由图线程调用，不等待任何 UI 回调，也不删除已有凭据或恢复证据。
func (host *syncTargetHost) Close() {
	if host == nil || host.closed {
		return
	}
	host.closed = true
	host.cancel()
	host.workers.Wait()
	if host.profile != nil {
		_ = host.profile.Close()
		host.profile = nil
	}
}

func validAccessSecret(secret []byte) bool {
	return len(secret) > 0 && len(secret) <= synccredential.MaxSecretBytes && utf8.Valid(secret)
}

func syncTargetProblem(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "操作已取消；已有目标和凭据未被删除"
	case errors.Is(err, syncprofile.ErrCredential):
		return "无法确认本机凭据状态，请重试；目标和恢复记录仍保留"
	case errors.Is(err, syncprofile.ErrChanged):
		return "目标已变化，不能复用旧身份；请重启后核对"
	case errors.Is(err, syncprofile.ErrUnsupportedPlatform):
		return "当前平台暂不支持同步目标"
	default:
		return "同步目标不可用，已停止修改；请重启后核对"
	}
}
