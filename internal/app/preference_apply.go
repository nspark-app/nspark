package app

import (
	"context"
	"errors"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// applyPreferences 只在应用图线程接受整份候选；先核对修订号，再确认唯一唤起键，最后提交文件。
// 不写同步日志、不应用插件安装意图。调用方只有收到 nil 结果后才能考虑推进对应同步基线。
// 请求取消会恢复原注册；应用根销毁只清理资源，不再注册或交付 UI 回调。
func (controller *launcherHotkey) applyPreferences(
	ctx context.Context,
	change settingsview.PreferenceChange,
	done func(error),
) {
	if done == nil || controller.owner.Disposed() {
		return
	}
	deliver := func(err error) { controller.owner.Run(func() { done(err) }) }
	if err := ctx.Err(); err != nil {
		deliver(err)
		return
	}
	if controller.busy.GetUntracked() || controller.recording.GetUntracked() {
		deliver(settingsview.ErrPreferenceBusy)
		return
	}
	var owner *core.Scope
	controller.owner.Run(func() { owner = controller.owner.Child() })
	update, err := settingsview.BeginPreferenceUpdate(ctx, owner, change)
	if err != nil {
		owner.Dispose()
		deliver(err)
		return
	}
	ctx = update.Context()
	key := update.Hotkey()
	finished, restoring := false, false
	var stopCancel func() bool
	stopCancellation := func() {
		if stopCancel != nil {
			stopCancel()
			stopCancel = nil
		}
	}
	owner.Run(func() {
		owner.Cleanup(func() {
			if finished {
				return
			}
			finished = true
			stopCancellation()
			controller.cancelWait()
			update.Close()
		})
	})
	finish := func(err error) {
		if finished {
			return
		}
		finished = true
		stopCancellation()
		update.Close()
		owner.Dispose()
		if !controller.owner.Disposed() {
			deliver(err)
		}
	}
	restore := func(err error, message string) {
		if finished || restoring {
			return
		}
		restoring = true
		stopCancellation()
		update.Close()
		controller.cancelWait()
		controller.pending = ""
		controller.notice.Set(message)
		if key == controller.value.GetUntracked() && controller.active != nil && controller.active.state() == desktop.HotKeyRegistered {
			controller.busy.Set(false)
			finish(err)
			return
		}
		binding := controller.replace(controller.value.GetUntracked())
		controller.await(binding, func(state core.HotKeyState) {
			if state != desktop.HotKeyRegistered {
				controller.bindingNotice.Set(launcherKeyRestoreMessage)
				err = errors.Join(err, settingsview.ErrPreferenceKeyRestore)
			}
			controller.busy.Set(false)
			finish(err)
		})
	}
	commit := func(state core.HotKeyState) {
		if finished || restoring {
			return
		}
		if err := ctx.Err(); err != nil {
			restore(err, "设置应用已取消，未更改设置")
			return
		}
		if state != desktop.HotKeyRegistered {
			restore(preferenceKeyError(state), launcherKeyFailure(state))
			return
		}
		if _, err := update.Commit(ctx); err != nil {
			restore(err, preferenceSaveMessage(err))
			return
		}
		controller.value.Set(key)
		controller.pending = ""
		controller.notice.Set("")
		controller.busy.Set(false)
		settingsview.ApplySavedAppearance(controller.owner)
		finish(nil)
	}
	controller.cancelWait()
	controller.notice.Set("")
	controller.pending = key
	controller.busy.Set(true)
	stopCancel = context.AfterFunc(ctx, func() {
		owner.Post(func() { restore(ctx.Err(), "设置应用已取消，未更改设置") })
	})
	if controller.active != nil && key == controller.value.GetUntracked() && controller.active.state() == desktop.HotKeyRegistered {
		commit(desktop.HotKeyRegistered)
		return
	}
	controller.await(controller.replace(key), commit)
}

func preferenceKeyError(state core.HotKeyState) error {
	switch state {
	case desktop.HotKeyTaken:
		return settingsview.ErrPreferenceKeyTaken
	case desktop.HotKeyPending:
		return settingsview.ErrPreferenceKeyTimeout
	default:
		return settingsview.ErrPreferenceKeyUnavailable
	}
}

func preferenceSaveMessage(err error) string {
	if errors.Is(err, settingsview.ErrPreferenceUncertain) {
		return "设置文件提交结果不确定，已停止写入；请重启后核对"
	}
	return launcherKeySaveMessage
}
