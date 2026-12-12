package app

import (
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const (
	launcherKeyTimeout        = 3 * time.Second
	launcherKeyInvalidMessage = "不支持此快捷键，请使用修饰键组合或功能键"
	launcherKeyTakenMessage   = "快捷键已被占用，未更改设置"
	launcherKeyFailedMessage  = "无法注册快捷键，未更改设置"
	launcherKeyTimeoutMessage = "快捷键注册超时，未更改设置"
	launcherKeySaveMessage    = "快捷键设置保存失败，未更改设置"
	launcherKeyRestoreMessage = "原快捷键未能恢复，请通过托盘打开 NSpark 并重新设置"
)

// launcherKeyBinding 为一次全局注册提供独立 owner；销毁只移除这次绑定。
// NSGo 会重新注册剩余整组快捷键，调用方必须等待新的平台状态，不能当成原子替换。
type launcherKeyBinding struct {
	scope *core.Scope
	state func() core.HotKeyState
}

// registerLauncherKey 显式在应用 owner 下登记，避免被设置按钮或主题重绘的短命 Scope 清理。
func registerLauncherKey(owner *core.Scope, key string, trigger func()) *launcherKeyBinding {
	binding := &launcherKeyBinding{}
	owner.Run(func() {
		binding.scope = owner.Child()
		binding.scope.Run(func() {
			handle := desktop.RegisterHotKey(binding.scope, key, trigger)
			binding.state = handle.State
		})
	})
	return binding
}

// dispose 释放当前绑定；重复释放沿用 Scope.Dispose 的幂等合同。
func (b *launcherKeyBinding) dispose() {
	if b != nil {
		b.scope.Dispose()
	}
}

// launcherHotkey 只在图线程访问，拥有唤起绑定、录入暂停和有界的变更事务。
// 单独绑定的注册成功才交给存储；恢复旧键也等待平台确认，不承诺无间隙的原子替换。
type launcherHotkey struct {
	owner         *core.Scope
	trigger       func()
	register      func(*core.Scope, string, func()) *launcherKeyBinding
	save          func(string) error
	value         *core.Signal[string]
	status        *core.Signal[core.HotKeyState]
	notice        *core.Signal[string]
	bindingNotice *core.Signal[string]
	busy          *core.Signal[bool]
	recording     *core.Signal[bool]
	active        *launcherKeyBinding
	pending       string
	stopWait      func()
	stopTimer     func() bool
}

// newLauncherHotkey 从应用私有设置恢复唯一绑定，不让窗口重挂改变其 owner。
func newLauncherHotkey(owner *core.Scope, trigger func()) *launcherHotkey {
	return startLauncherHotkey(owner, settingsview.ReadSavedHotkey(owner), trigger, registerLauncherKey,
		func(key string) error { return settingsview.SaveHotkey(owner, key) })
}

// startLauncherHotkey 保留注册与写入的小边界，测试可注入延迟、失败与回退冲突。
func startLauncherHotkey(
	owner *core.Scope,
	key string,
	trigger func(),
	register func(*core.Scope, string, func()) *launcherKeyBinding,
	save func(string) error,
) *launcherHotkey {
	h := &launcherHotkey{
		owner: owner, trigger: trigger, register: register, save: save,
		value: core.NewSignal(owner, key), status: core.NewSignal(owner, desktop.HotKeyPending),
		notice: core.NewSignal(owner, ""), busy: core.NewSignal(owner, false),
		recording: core.NewSignal(owner, false), bindingNotice: core.NewSignal(owner, ""),
	}
	owner.Cleanup(h.cancelWait)
	binding := h.replace(key)
	h.await(binding, func(state core.HotKeyState) {
		if state == desktop.HotKeyPending {
			h.bindingNotice.Set("快捷键注册超时，请通过托盘打开 NSpark 并重新设置")
		}
	})
	return h
}

// options 只交付响应式展示值与动作；设置正文不持有全局注册句柄。
func (h *launcherHotkey) options() settingsview.HotkeyOptions {
	return settingsview.HotkeyOptions{
		Value: h.value.Get, Status: h.status.Get, Notice: h.noticeText, Busy: h.busy.Get,
		Change: h.change, BeginRecording: h.beginRecording,
	}
}

// noticeText 分开保存历史事务失败与当前绑定告警，当前绑定恢复不能抹掉候选失败原因。
func (h *launcherHotkey) noticeText() string {
	message, binding := h.notice.Get(), h.bindingNotice.Get()
	if message == "" {
		return binding
	}
	if binding != "" {
		return message + "；" + binding
	}
	return message
}

// listen 将新 handle 的每一次状态发布到稳定信号，订阅不能拥有或重建该注册。
func (h *launcherHotkey) listen(binding *launcherKeyBinding) {
	binding.scope.Run(func() {
		binding.scope.Effect(func() {
			if h.active == binding {
				state := binding.state()
				h.status.Set(state)
				if state == desktop.HotKeyRegistered {
					h.bindingNotice.Set("")
				}
			}
		})
	})
}

// replace 先释放旧 owner 再登记唯一新绑定；监听的是替换后的最终集合。
// NSGo 可能把多次 Mount 合并，调用方仍必须等待此 handle 的平台回答。
func (h *launcherHotkey) replace(key string) *launcherKeyBinding {
	h.active.dispose()
	h.bindingNotice.Set("")
	h.status.Set(desktop.HotKeyPending)
	binding := h.register(h.owner, key, func() {
		if !h.busy.GetUntracked() && !h.recording.GetUntracked() && h.trigger != nil {
			h.trigger()
		}
	})
	h.active = binding
	h.listen(binding)
	return binding
}

// change 忽略未完成事务的重复请求；相同且已注册的配置不重复占用或写入。
func (h *launcherHotkey) change(next string) {
	if h.owner.Disposed() || h.busy.GetUntracked() || h.recording.GetUntracked() {
		return
	}
	key, valid := settingsview.NormalizeHotkey(next)
	if !valid {
		h.notice.Set(launcherKeyInvalidMessage)
		return
	}
	if key == h.value.GetUntracked() && h.status.GetUntracked() == desktop.HotKeyRegistered {
		h.notice.Set("")
		return
	}

	h.cancelWait()
	h.notice.Set("")
	h.busy.Set(true)
	h.pending = key
	binding := h.replace(key)
	h.await(binding, func(state core.HotKeyState) {
		if state != desktop.HotKeyRegistered {
			h.fail(launcherKeyFailure(state))
			return
		}
		if err := h.save(key); err != nil {
			h.fail(preferenceSaveMessage(err))
			return
		}
		h.value.Set(key)
		h.pending = ""
		h.busy.Set(false)
		h.notice.Set("")
	})
}

// launcherKeyFailure 仅输出固定原因，不泄露系统错误或用户输入。
func launcherKeyFailure(state core.HotKeyState) string {
	switch state {
	case desktop.HotKeyTaken:
		return launcherKeyTakenMessage
	case desktop.HotKeyPending:
		return launcherKeyTimeoutMessage
	default:
		return launcherKeyFailedMessage
	}
}

// fail 回退到未更改的保存值；回退本身也有超时和冲突提示。
func (h *launcherHotkey) fail(message string) {
	h.pending = ""
	h.notice.Set(message)
	h.restore()
}

// restore 录入取消或事务失败后恢复保存的绑定；不阻挡录入释放后同帧提交新组合。
// 失败事务保持 Busy，录入取消不设置 Busy；两者都以 Pending 等待真实恢复状态。
func (h *launcherHotkey) restore() {
	h.cancelWait()
	binding := h.replace(h.value.GetUntracked())
	h.await(binding, func(state core.HotKeyState) {
		if state != desktop.HotKeyRegistered {
			h.bindingNotice.Set(launcherKeyRestoreMessage)
		}
		h.busy.Set(false)
	})
}

// beginRecording 暂停本应用唯一呼出键，让原组合能到达当前聚焦的原生录入控件。
// 恢复回调只执行一次；父应用退出时不重新创建 Scope 或注册。
func (h *launcherHotkey) beginRecording() func() {
	if h.owner.Disposed() || h.busy.GetUntracked() || h.recording.GetUntracked() {
		return nil
	}
	h.cancelWait()
	h.notice.Set("")
	h.bindingNotice.Set("")
	h.recording.Set(true)
	h.status.Set(desktop.HotKeyPending)
	h.active.dispose()
	h.active = nil
	released := false
	return func() {
		if released {
			return
		}
		released = true
		if h.owner.Disposed() {
			return
		}
		h.recording.Set(false)
		// 延后恢复，父应用销毁时 Post 会被丢弃；同帧 Change 已建新绑定时也不能覆盖它。
		h.owner.Post(func() {
			if h.active == nil && !h.busy.GetUntracked() && !h.recording.GetUntracked() {
				h.restore()
			}
		})
	}
}

// await 只等待当前 handle 的平台确认，回调通过应用 Post 退出响应式 Effect。
// 状态和超时可竞争，但 finish 的幂等门只让一个结果提交，过期任务不得写入存储。
func (h *launcherHotkey) await(binding *launcherKeyBinding, done func(core.HotKeyState)) {
	finished := false
	finish := func(state core.HotKeyState) {
		if finished || h.active != binding {
			return
		}
		finished = true
		h.cancelWait()
		done(state)
	}
	h.owner.Run(func() {
		h.stopTimer = h.owner.AfterFunc(launcherKeyTimeout, func() { finish(desktop.HotKeyPending) })
		h.stopWait = h.owner.Effect(func() {
			if binding.state() != desktop.HotKeyPending {
				h.owner.Post(func() {
					// 同组重注册可能让已排队的成功回答过期，提交前再读当前 handle。
					if state := binding.state(); state != desktop.HotKeyPending {
						finish(state)
					}
				})
			}
		})
	})
}

// cancelWait 停止上一轮订阅和定时器；注册 owner 独立于等待 Effect 的重跑。
func (h *launcherHotkey) cancelWait() {
	if h.stopWait != nil {
		h.stopWait()
		h.stopWait = nil
	}
	if h.stopTimer != nil {
		h.stopTimer()
		h.stopTimer = nil
	}
}

// trayStatus 在无法使用的状态保留可发现的托盘备用入口，文案使用当前配置而非固定默认键。
func (h *launcherHotkey) trayStatus() string {
	if h.recording.Get() {
		return "正在录入呼出快捷键"
	}
	key := h.value.Get()
	if h.busy.Get() && h.pending != "" {
		key = h.pending
	}
	label := core.KeyLabel(key, core.OSWindows, false)
	switch h.status.Get() {
	case desktop.HotKeyTaken:
		return label + " 已被占用"
	case desktop.HotKeyUnsupported:
		return "无法注册 " + label
	case desktop.HotKeyPending:
		return label + " 等待注册"
	default:
		return ""
	}
}
