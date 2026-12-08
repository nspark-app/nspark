package app

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// loginHarness 记录注入的系统查询与写入，测试不触碰真实启动项。
type loginHarness struct {
	answers []func(bool)
	sets    []bool
}

func (h *loginHarness) query(_ *core.Scope, done func(bool)) { h.answers = append(h.answers, done) }

func (h *loginHarness) set(_ *core.Scope, on bool) { h.sets = append(h.sets, on) }

// answer 在图线程回答最近一次系统查询，模拟系统读回实际状态。
func (h *loginHarness) answer(t *testing.T, app *nsgotest.App, on bool) {
	t.Helper()
	app.Post(func() {
		if len(h.answers) == 0 {
			t.Fatal("没有等待回答的系统查询")
		}
		h.answers[len(h.answers)-1](on)
	})
	app.Settle()
}

// startLoginHarness 每个顶层用例只创建一个 App，避免 Windows 绘制设备重复初始化。
func startLoginHarness(t *testing.T) (*nsgotest.App, *loginHarness, *loginItem) {
	t.Helper()
	if nsgotest.Target() != "" {
		t.Skip("注入系统查询边界，仅在无头模式运行")
	}
	h := &loginHarness{}
	var controller *loginItem
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		controller = startLoginItem(cx, h.query, h.set)
	}, testDesktopEnvironment())
	return app, h, controller
}

// TestLoginItemConfirmsSystemState 验证构造时读取状态，切换只按系统确认结果发布。
func TestLoginItemConfirmsSystemState(t *testing.T) {
	app, h, controller := startLoginHarness(t)
	if len(h.answers) != 1 {
		t.Fatalf("启动查询次数 = %d，期望 1", len(h.answers))
	}
	h.answer(t, app, true)
	postHotkey(t, app, func() {
		if !controller.value.Get() || !controller.known.Get() || controller.busy.Get() || controller.problem.Get() != "" {
			t.Fatalf("首次查询未发布系统状态：value=%v known=%v busy=%v problem=%q",
				controller.value.Get(), controller.known.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})

	// 写入后等待系统确认；确认前保持旧显示与忙碌状态。
	postHotkey(t, app, func() { controller.change(false) })
	postHotkey(t, app, func() {
		if len(h.sets) != 1 || h.sets[0] || !controller.busy.Get() || !controller.value.Get() {
			t.Fatalf("切换请求 = %v，value=%v busy=%v", h.sets, controller.value.Get(), controller.busy.Get())
		}
	})
	if len(h.answers) != 2 {
		t.Fatalf("切换后查询次数 = %d，期望 2", len(h.answers))
	}
	h.answer(t, app, false)
	postHotkey(t, app, func() {
		if controller.value.Get() || controller.busy.Get() || controller.problem.Get() != "" {
			t.Fatalf("系统确认关闭后：value=%v busy=%v problem=%q",
				controller.value.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})
}

// TestLoginItemReportsSystemRefusal 区分启用被系统拒绝与关闭失败，不把请求值当结果。
func TestLoginItemReportsSystemRefusal(t *testing.T) {
	app, h, controller := startLoginHarness(t)
	h.answer(t, app, true)

	// 关闭请求后系统仍报告开启：必须报告关闭失败并保留真实状态。
	postHotkey(t, app, func() { controller.change(false) })
	h.answer(t, app, true)
	postHotkey(t, app, func() {
		if !controller.value.Get() || controller.busy.Get() || controller.problem.Get() != loginItemDisableMessage {
			t.Fatalf("关闭失败状态：value=%v busy=%v problem=%q",
				controller.value.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})

	// 启用请求后系统仍报告关闭：报告系统未启用，不发布请求值。
	postHotkey(t, app, func() { controller.change(true) })
	h.answer(t, app, false)
	postHotkey(t, app, func() {
		if controller.value.Get() || controller.busy.Get() || controller.problem.Get() != loginItemBlockedMessage {
			t.Fatalf("启用被拒状态：value=%v busy=%v problem=%q",
				controller.value.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})
}

// TestLoginItemIgnoresRequestsWhileBusy 忙碌期间拒绝重复切换和普通刷新。
func TestLoginItemIgnoresRequestsWhileBusy(t *testing.T) {
	app, h, controller := startLoginHarness(t)
	h.answer(t, app, false)
	postHotkey(t, app, func() {
		controller.change(true)
		controller.change(false)
		controller.refresh()
	})
	if len(h.sets) != 1 || len(h.answers) != 2 {
		t.Fatalf("忙碌期间接受了额外请求：sets=%v queries=%d", h.sets, len(h.answers))
	}
	h.answer(t, app, true)
	postHotkey(t, app, func() {
		if !controller.value.Get() || controller.busy.Get() || controller.problem.Get() != "" {
			t.Fatalf("确认开启后：value=%v busy=%v problem=%q",
				controller.value.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})
}

// TestLoginItemTimeoutReleasesBusyAndDropsLateAnswer 超时释放忙碌并让迟到答复失效。
func TestLoginItemTimeoutReleasesBusyAndDropsLateAnswer(t *testing.T) {
	app, h, controller := startLoginHarness(t)
	h.answer(t, app, false)
	postHotkey(t, app, func() { controller.change(true) })
	app.Advance(loginItemTimeout)
	postHotkey(t, app, func() {
		if controller.busy.Get() || controller.value.Get() || controller.problem.Get() != loginItemTimeoutMessage {
			t.Fatalf("超时状态：value=%v busy=%v problem=%q",
				controller.value.Get(), controller.busy.Get(), controller.problem.Get())
		}
	})

	// 超时后的迟到答复不得改写显示或清除说明。
	h.answer(t, app, true)
	postHotkey(t, app, func() {
		if controller.value.Get() || controller.problem.Get() != loginItemTimeoutMessage {
			t.Fatalf("迟到答复改写了状态：value=%v problem=%q",
				controller.value.Get(), controller.problem.Get())
		}
	})
}

// TestLoginItemIgnoresAnswerAfterDispose 父 Scope 销毁后的迟到答复不接触已销毁信号。
func TestLoginItemIgnoresAnswerAfterDispose(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("注入系统查询边界，仅在无头模式运行")
	}
	h := &loginHarness{}
	var owner *core.Scope
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		owner = cx.Child()
		owner.Run(func() { startLoginItem(owner, h.query, h.set) })
	}, testDesktopEnvironment())
	if len(h.answers) != 1 {
		t.Fatalf("启动查询次数 = %d，期望 1", len(h.answers))
	}
	postHotkey(t, app, owner.Dispose)
	h.answer(t, app, true)
}
