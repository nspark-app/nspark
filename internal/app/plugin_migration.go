package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

var (
	errPluginMigrationActive   = errors.New("app: plugin data migration is active")
	errPluginMigrationComplete = errors.New("app: migration entry did not complete")
)

// pluginMigrationActive 只在图线程查询迁移屏障。
func (h *launcherHost) pluginMigrationActive(id string) bool {
	_, active := h.migrating[id]

	return active
}

// runDataMigration 关闭并等待旧会话后，在隐藏窗口运行候选包的受限迁移入口。
func (h *launcherHost) runDataMigration(ctx context.Context, session *install.Session) (
	*pluginstorage.DataMigration, func(), error,
) {
	if h == nil || h.cx == nil || h.app == nil || session == nil {
		return nil, nil, install.ErrDataMigrationUnavailable
	}
	preview := session.Preview()
	if preview.Current == nil {
		return nil, nil, install.ErrDataMigrationUnavailable
	}
	id := preview.Manifest.ID
	done, release, err := h.beginPluginMigration(ctx, id)
	if err != nil {
		return nil, release, err
	}
	for _, closed := range done {
		select {
		case <-closed:
		case <-ctx.Done():
			return nil, release, ctx.Err()
		case <-h.cx.Context().Done():
			return nil, release, h.cx.Context().Err()
		}
	}

	migration, err := session.PrepareDataMigration(ctx)
	if err != nil {
		return migration, release, err
	}
	storage, err := migration.Plugin()
	if err != nil {
		return migration, release, err
	}
	running, err := pluginruntime.NewMigration(ctx, session, id, storage, pluginruntime.MigrationOptions{
		ManifestBytes: h.app.pluginInstall.Policy.ManifestBytes,
		BundleBytes:   h.app.pluginInstall.Policy.Limits.FileBytes,
	})
	if err != nil {
		return migration, release, err
	}
	if err := h.executeMigration(ctx, running); err != nil {
		return migration, release, err
	}

	return migration, release, nil
}

// beginPluginMigration 在图线程安装迁移屏障并同步结束当前插件会话。
func (h *launcherHost) beginPluginMigration(ctx context.Context, id string) ([]<-chan struct{}, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if h.cx.Disposed() {
		return nil, nil, context.Canceled
	}
	type beginResult struct {
		done []<-chan struct{}
		err  error
	}
	result := make(chan beginResult, 1)
	h.cx.Post(func() {
		if err := ctx.Err(); err != nil {
			result <- beginResult{err: err}
			return
		}
		if h.cx.Disposed() {
			result <- beginResult{err: context.Canceled}
			return
		}
		if h.migrating == nil {
			h.migrating = make(map[string]struct{})
		}
		if _, exists := h.migrating[id]; exists {
			result <- beginResult{err: errPluginMigrationActive}
			return
		}
		h.migrating[id] = struct{}{}
		result <- beginResult{done: h.closePluginSessions(id)}
	})

	var started beginResult
	select {
	case started = <-result:
	case <-ctx.Done():
		select {
		case started = <-result:
			if started.err != nil {
				return nil, nil, started.err
			}
			release := h.migrationRelease(id, started.done)
			return started.done, release, ctx.Err()
		case <-h.cx.Context().Done():
			return nil, nil, h.cx.Context().Err()
		}
	case <-h.cx.Context().Done():
		return nil, nil, h.cx.Context().Err()
	}
	if started.err != nil {
		return nil, nil, started.err
	}

	return started.done, h.migrationRelease(id, started.done), nil
}

// migrationRelease 返回只在全部旧会话回收后解除屏障的幂等函数。
func (h *launcherHost) migrationRelease(id string, sessions []<-chan struct{}) func() {
	var once sync.Once
	release := func() {
		once.Do(func() {
			for _, closed := range sessions {
				if closed == nil {
					continue
				}
				select {
				case <-closed:
				case <-h.cx.Context().Done():
					return
				}
			}
			h.endPluginMigration(id)
		})
	}

	return release
}

// endPluginMigration 只在已关闭旧会话或应用退出后移除图线程迁移屏障。
func (h *launcherHost) endPluginMigration(id string) {
	if h.cx.Disposed() {
		return
	}
	done := make(chan struct{})
	h.cx.Post(func() {
		delete(h.migrating, id)
		close(done)
	})
	select {
	case <-done:
	case <-h.cx.Context().Done():
	}
}

// executeMigration 挂载隐藏原生窗口，等待迁移入口显式完成并确认会话已回收。
func (h *launcherHost) executeMigration(ctx context.Context, session *pluginruntime.Session) error {
	completed := session.EntryCompleted()
	if completed == nil {
		return errPluginMigrationComplete
	}
	window, err := h.mountMigrationSession(ctx, session)
	if err != nil {
		session.Close()
		return errors.Join(err, h.waitMigrationDone(session))
	}

	var runErr error
	select {
	case <-completed:
	case <-session.Done():
		if stateErr := session.State().Err; stateErr != nil {
			runErr = fmt.Errorf("app: migration session ended before completion: %w", stateErr)
		} else {
			runErr = errPluginMigrationComplete
		}
	case <-ctx.Done():
		runErr = ctx.Err()
	case <-h.cx.Context().Done():
		runErr = h.cx.Context().Err()
	}

	session.Close()
	h.closeMigrationWindow(window)
	if err := h.waitMigrationDone(session); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if stateErr := session.State().Err; stateErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("app: migration session failed: %w", stateErr))
	}

	return runErr
}

// mountMigrationSession 将一次性迁移会话挂到不显示、不占任务栏的原生窗口。
func (h *launcherHost) mountMigrationSession(ctx context.Context, session *pluginruntime.Session) (*core.Window, error) {
	type mountResult struct {
		window *core.Window
		err    error
	}
	result := make(chan mountResult, 1)
	h.cx.Post(func() {
		if err := ctx.Err(); err != nil {
			result <- mountResult{err: err}
			return
		}
		var mountErr error
		window := desktop.OpenWindow(h.cx, core.WindowOptions{
			Title: appName, Width: 1, Height: 1, Hidden: true, SkipTaskbar: true,
		}, func(view *core.Scope) core.Node {
			node, err := session.Mount(view)
			if err != nil {
				mountErr = err
			}
			return node
		})
		if window == nil && mountErr == nil {
			mountErr = errors.New("app: hidden migration window is unavailable")
		}
		result <- mountResult{window: window, err: mountErr}
	})

	select {
	case mounted := <-result:
		return mounted.window, mounted.err
	case <-ctx.Done():
		select {
		case mounted := <-result:
			h.closeMigrationWindow(mounted.window)
			return nil, ctx.Err()
		case <-h.cx.Context().Done():
			return nil, h.cx.Context().Err()
		}
	case <-h.cx.Context().Done():
		return nil, h.cx.Context().Err()
	}
}

// closeMigrationWindow 把原生窗口关闭操作投递到图线程并等待确认。
func (h *launcherHost) closeMigrationWindow(window *core.Window) {
	if window == nil || h.cx.Disposed() {
		return
	}
	done := make(chan struct{})
	h.cx.Post(func() {
		window.Close()
		close(done)
	})
	select {
	case <-done:
	case <-h.cx.Context().Done():
	}
}

// waitMigrationDone 确认 runtime 已完成图线程 Dispose，而不把 Close 返回误当作释放完成。
func (h *launcherHost) waitMigrationDone(session *pluginruntime.Session) error {
	select {
	case <-session.Done():
		return nil
	case <-h.cx.Context().Done():
		return h.cx.Context().Err()
	}
}
