package app

import (
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const (
	loginItemTimeout = 3 * time.Second

	loginItemBlockedMessage = "系统未启用开机启动，请检查“启动应用”或系统策略"
	loginItemDisableMessage = "未能关闭开机启动，请检查系统启动项"
	loginItemTimeoutMessage = "无法确认开机启动状态，请稍后重试"
)

// loginItem 拥有“开机启动”系统设置的查询与切换事务。
// 系统写入没有同步结果，每次变更必须重新查询实际状态，不能按请求值乐观发布。
type loginItem struct {
	owner *core.Scope
	query func(*core.Scope, func(bool))
	set   func(*core.Scope, bool)

	value   *core.Signal[bool]
	known   *core.Signal[bool]
	busy    *core.Signal[bool]
	problem *core.Signal[string]

	generation uint64
	stopTimer  func() bool
}

// newLoginItem 使用 NSGo 的系统登录启动设置；Windows 下对应用户的 Run 项。
// 构造时先读取系统状态，不写真实启动项。
func newLoginItem(owner *core.Scope) *loginItem {
	return startLoginItem(owner, desktop.LaunchAtLogin, desktop.SetLaunchAtLogin)
}

// startLoginItem 注入系统查询与写入边界，测试不修改真实启动项。
func startLoginItem(owner *core.Scope, query func(*core.Scope, func(bool)), set func(*core.Scope, bool)) *loginItem {
	l := &loginItem{
		owner: owner, query: query, set: set,
		value: core.NewSignal(owner, false), known: core.NewSignal(owner, false),
		busy: core.NewSignal(owner, false), problem: core.NewSignal(owner, ""),
	}
	owner.Cleanup(l.cancel)
	l.refresh()
	return l
}

// options 只向设置页交付响应式状态和动作，系统资源仍归应用所有。
func (l *loginItem) options() settingsview.LaunchAtLoginOptions {
	return settingsview.LaunchAtLoginOptions{
		Value: l.value.Get, Known: l.known.Get, Busy: l.busy.Get, Problem: l.problem.Get,
		Change: l.change, Refresh: l.refresh,
	}
}

// refresh 重新读取系统状态；变更事务进行中不插入额外查询，避免覆盖目标结果。
func (l *loginItem) refresh() {
	if l.owner.Disposed() || l.busy.GetUntracked() {
		return
	}
	l.observe(nil)
}

// change 请求系统写入后立即查询实际状态；忙碌期间拒绝重复切换。
// 开关显示值始终等待查询确认，系统拒绝或超时都不按请求值发布。
func (l *loginItem) change(next bool) {
	if l.owner.Disposed() || l.busy.GetUntracked() {
		return
	}
	l.busy.Set(true)
	l.problem.Set("")
	l.set(l.owner, next)
	l.observe(&next)
}

// observe 发出一次带代次的查询；只有最新代次的答复可以发布。
// 超时释放忙碌状态并让迟到答复失效，避免旧结果覆盖后续操作。
func (l *loginItem) observe(target *bool) {
	l.generation++
	generation := l.generation
	l.cancelTimer()
	l.owner.Run(func() {
		l.stopTimer = l.owner.AfterFunc(loginItemTimeout, func() {
			if l.owner.Disposed() || generation != l.generation {
				return
			}
			l.generation++
			l.stopTimer = nil
			if target != nil {
				l.busy.Set(false)
			}
			l.problem.Set(loginItemTimeoutMessage)
		})
	})
	l.query(l.owner, func(on bool) {
		if l.owner.Disposed() || generation != l.generation {
			return
		}
		l.generation++
		l.cancelTimer()
		l.value.Set(on)
		l.known.Set(true)
		if target == nil {
			// 普通刷新以系统实际状态为准，清除上一次切换遗留的说明。
			l.problem.Set("")
			return
		}

		l.busy.Set(false)
		switch {
		case on == *target:
			l.problem.Set("")
		case *target:
			l.problem.Set(loginItemBlockedMessage)
		default:
			l.problem.Set(loginItemDisableMessage)
		}
	})
}

// cancelTimer 停止上一轮超时；查询答复或新查询会替换它。
func (l *loginItem) cancelTimer() {
	if l.stopTimer != nil {
		l.stopTimer()
		l.stopTimer = nil
	}
}

// cancel 在应用作用域销毁时让已排队的查询答复失效并停止超时。
func (l *loginItem) cancel() {
	l.generation++
	l.cancelTimer()
}
