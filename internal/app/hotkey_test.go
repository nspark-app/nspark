package app

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestLauncherKeyBindingOwnerRelease 检查公开状态：释放第一项后，同组合的第二项能注册。
// 无头覆盖应用的 owner 合同；原生模式另核 Windows RegisterHotKey 的实际占用和释放。
func TestLauncherKeyBindingOwnerRelease(t *testing.T) {
	const key = "ctrl+alt+shift+f19"
	var owner *core.Scope
	var first, second *launcherKeyBinding
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		owner = cx
		panel := desktop.OpenPanel(cx, desktop.PanelOptions{Width: 260, Height: 80},
			func(*core.Scope) core.Node { return core.Text{Content: "快捷键注册与释放测试"} })
		panel.Show()
		first = registerLauncherKey(cx, key, nil)
	}, testDesktopEnvironment())
	waitLauncherKeyState(t, app, first, desktop.HotKeyRegistered)

	// 第二次登记同组合应发生真实冲突，不能凭“创建了 handle”判定成功。
	app.Post(func() { second = registerLauncherKey(owner, key, nil) })
	app.Settle()
	waitLauncherKeyState(t, app, second, desktop.HotKeyTaken)
	waitLauncherKeyState(t, app, first, desktop.HotKeyRegistered)

	// 只销毁第一个 owner，NSGo 重注册剩余集合，第二项应从 Taken 变为 Registered。
	app.Post(first.dispose)
	waitLauncherKeyState(t, app, second, desktop.HotKeyRegistered)
	app.Post(second.dispose)
	app.Post(second.dispose)
	app.Post(func() { first = registerLauncherKey(owner, key, nil) })
	app.Settle()
	waitLauncherKeyState(t, app, first, desktop.HotKeyRegistered)
}

// TestLauncherHotkeyChangesAfterRegistration 确认候选独占注册并成功写入后才发布配置。
func TestLauncherHotkeyChangesAfterRegistration(t *testing.T) {
	const next = "ctrl+alt+k"
	var controller *launcherHotkey
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		controller = startRegisteredTestLauncherHotkey(cx)
	}, testDesktopEnvironment())
	postHotkey(t, app, func() { controller.change(next) })
	postHotkey(t, app, func() {
		if controller.value.Get() != next || controller.status.Get() != desktop.HotKeyRegistered || controller.busy.Get() {
			t.Fatalf("成功替换未发布已注册的新配置：value=%q state=%v busy=%v",
				controller.value.Get(), controller.status.Get(), controller.busy.Get())
		}
		if controller.noticeText() != "" || settingsview.ReadSavedHotkey(controller.owner) != next {
			t.Fatal("成功替换应清除错误并持久化新组合")
		}
	})
	postHotkey(t, app, func() { controller.change(settingsview.DefaultHotkey) })
	postHotkey(t, app, func() {
		if controller.value.Get() != settingsview.DefaultHotkey || settingsview.ReadSavedHotkey(controller.owner) != settingsview.DefaultHotkey {
			t.Fatalf("恢复默认未经过同一注册与保存路径：value=%q saved=%q state=%v busy=%v notice=%q",
				controller.value.Get(), settingsview.ReadSavedHotkey(controller.owner), controller.status.Get(),
				controller.busy.Get(), controller.noticeText())
		}
	})
}

// TestLauncherHotkeyFailuresKeepSavedValue 区分平台冲突、不支持、写入失败与非法输入。
func TestLauncherHotkeyFailuresKeepSavedValue(t *testing.T) {
	for _, tc := range []struct {
		name    string
		next    string
		options []nsgotest.Option
		message string
	}{
		{name: "候选被占用", next: "ctrl+alt+k", options: []nsgotest.Option{nsgotest.HotKeyTaken("ctrl+alt+k")}, message: launcherKeyTakenMessage},
		{name: "平台不支持", next: "ctrl+alt+k", options: []nsgotest.Option{nsgotest.HotKeyUnsupported("ctrl+alt+k")}, message: launcherKeyFailedMessage},
		{name: "存储配额拒绝", next: "ctrl+alt+k", options: []nsgotest.Option{nsgotest.Storage(map[string]string{"bloat": strings.Repeat("x", core.StorageQuota+1)})}, message: launcherKeySaveMessage},
		{name: "无效组合", next: "ctrl+ctrl+k", options: []nsgotest.Option{}, message: launcherKeyInvalidMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if nsgotest.Target() != "" {
				t.Skip("仅无头模式注入平台拒绝与存储配额")
			}
			var controller *launcherHotkey
			app := nsgotest.StartApp(t, func(cx *core.Scope) {
				controller = newLauncherHotkey(cx, nil)
			}, append(tc.options, testDesktopEnvironment())...)
			postHotkey(t, app, func() { controller.change(tc.next) })
			postHotkey(t, app, func() {
				if controller.value.Get() != settingsview.DefaultHotkey || settingsview.ReadSavedHotkey(controller.owner) != settingsview.DefaultHotkey {
					t.Fatal("失败更新改变了原配置")
				}
				if controller.noticeText() != tc.message || controller.busy.Get() || controller.status.Get() != desktop.HotKeyRegistered {
					t.Fatalf("失败未恢复原绑定或真实原因：notice=%q busy=%v status=%v",
						controller.noticeText(), controller.busy.Get(), controller.status.Get())
				}
			})
		})
	}
}

// TestLauncherHotkeyStartupStateRetainsConfiguredValue 启动时已保存但被占用的键不静默替换为默认。
func TestLauncherHotkeyStartupStateRetainsConfiguredValue(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("仅无头模式注入已保存配置的占用状态")
	}
	const saved = "ctrl+alt+k"
	var controller *launcherHotkey
	app := nsgotest.StartApp(t, func(cx *core.Scope) { controller = newLauncherHotkey(cx, nil) },
		testDesktopEnvironment(), nsgotest.Storage(map[string]string{"launcher.hotkey": saved}), nsgotest.HotKeyTaken(saved))
	postHotkey(t, app, func() {
		if controller.value.Get() != saved || controller.status.Get() != desktop.HotKeyTaken {
			t.Fatal("保存配置被占用后未保留配置和平台状态")
		}
		if controller.trayStatus() != "Ctrl+Alt+K 已被占用" || controller.noticeText() != "" {
			t.Fatalf("启动冲突误用默认文案或误说回退失败：%q / %q", controller.trayStatus(), controller.noticeText())
		}
	})
}

// TestLauncherHotkeyRecordingReleaseAndChange 验证幂等取消与同帧 release → Change 不互相覆盖。
func TestLauncherHotkeyRecordingReleaseAndChange(t *testing.T) {
	var controller *launcherHotkey
	var release func()
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		controller = startRegisteredTestLauncherHotkey(cx)
	}, testDesktopEnvironment())
	postHotkey(t, app, func() {
		release = controller.beginRecording()
		if release == nil || controller.active != nil || !controller.recording.Get() {
			t.Fatal("开始录入未暂停唯一呼出绑定")
		}
		if controller.beginRecording() != nil {
			t.Fatal("重复录入不应再次取得恢复责任")
		}
		controller.change("ctrl+alt+k")
		if controller.value.Get() != settingsview.DefaultHotkey {
			t.Fatal("录入未结束时改变了配置")
		}
	})
	postHotkey(t, app, func() { release(); release() })
	postHotkey(t, app, func() {
		if controller.status.Get() != desktop.HotKeyRegistered || controller.recording.Get() {
			t.Fatalf("重复释放未恢复原绑定并结束录入：state=%v recording=%v busy=%v active=%v",
				controller.status.Get(), controller.recording.Get(), controller.busy.Get(), controller.active != nil)
		}
		release = controller.beginRecording()
		release()
		controller.change("ctrl+alt+k")
	})
	postHotkey(t, app, func() {
		if controller.value.Get() != "ctrl+alt+k" || controller.status.Get() != desktop.HotKeyRegistered {
			t.Fatal("排队恢复覆盖了同帧提交的新组合")
		}
	})
}

// startRegisteredTestLauncherHotkey 固定平台注册成功，只测试事务和持久化逻辑。
func startRegisteredTestLauncherHotkey(owner *core.Scope) *launcherHotkey {
	return startLauncherHotkey(owner, settingsview.DefaultHotkey, nil,
		func(scope *core.Scope, _ string, _ func()) *launcherKeyBinding {
			return fakeLauncherKey(scope, desktop.HotKeyRegistered)
		}, func(key string) error {
			return settingsview.SaveHotkey(owner, key)
		})
}

// TestLauncherHotkeyPendingAndRollbackFailure 使用可控注册边界覆盖超时、过期回复和回退冲突。
func TestLauncherHotkeyPendingAndRollbackFailure(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例控制平台回答时序，仅在无头模式运行")
	}
	var controller *launcherHotkey
	var candidate *core.Signal[core.HotKeyState]
	registered := []string{}
	writes := []string{}
	calls := 0
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		register := func(owner *core.Scope, key string, _ func()) *launcherKeyBinding {
			registered = append(registered, key)
			calls++
			state := desktop.HotKeyRegistered
			if calls == 2 {
				state = desktop.HotKeyPending
			}
			if calls == 3 {
				state = desktop.HotKeyTaken
			}
			binding := fakeLauncherKey(owner, state)
			if calls == 2 {
				candidate = core.NewSignal(owner, state)
				binding.state = candidate.Get
			}
			return binding
		}
		controller = startLauncherHotkey(cx, settingsview.DefaultHotkey, nil, register, func(key string) error {
			writes = append(writes, key)
			return nil
		})
	}, testDesktopEnvironment())
	postHotkey(t, app, func() { controller.change("ctrl+alt+k"); controller.change("ctrl+alt+j") })
	postHotkey(t, app, func() {
		if !controller.busy.Get() || controller.value.Get() != settingsview.DefaultHotkey || len(writes) != 0 {
			t.Fatal("Pending 阶段不应保存、发布新配置或接受第二个候选")
		}
	})
	app.Advance(launcherKeyTimeout)
	postHotkey(t, app, func() { candidate.Set(desktop.HotKeyRegistered) })
	postHotkey(t, app, func() {
		if controller.busy.Get() || controller.status.Get() != desktop.HotKeyTaken || len(writes) != 0 {
			t.Fatal("超时后迟到成功覆盖了回退失败或写入了新配置")
		}
		if !strings.Contains(controller.noticeText(), launcherKeyTimeoutMessage) || !strings.Contains(controller.noticeText(), launcherKeyRestoreMessage) {
			t.Fatalf("未同时说明超时和回退失败：%q", controller.noticeText())
		}
		if !slices.Equal(registered, []string{settingsview.DefaultHotkey, "ctrl+alt+k", settingsview.DefaultHotkey}) {
			t.Fatalf("重复请求或迟到响应创建了意外注册：%q", registered)
		}
		if controller.trayStatus() != "Alt+Space 已被占用" {
			t.Fatal("回退失败后托盘未报告原配置冲突")
		}
	})
}

// TestLauncherHotkeySaveFailureRollbackMayFail 不把候选注册成功当作保存成功，也不假定回退成功。
func TestLauncherHotkeySaveFailureRollbackMayFail(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例注入存储错误和回退平台拒绝")
	}
	var controller *launcherHotkey
	calls := 0
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		register := func(owner *core.Scope, _ string, _ func()) *launcherKeyBinding {
			calls++
			state := desktop.HotKeyRegistered
			if calls == 3 {
				state = desktop.HotKeyUnsupported
			}
			return fakeLauncherKey(owner, state)
		}
		controller = startLauncherHotkey(cx, settingsview.DefaultHotkey, nil, register,
			func(string) error { return errors.New("private path must not reach UI") })
	}, testDesktopEnvironment())
	postHotkey(t, app, func() { controller.change("ctrl+alt+k") })
	postHotkey(t, app, func() {
		want := launcherKeySaveMessage + "；" + launcherKeyRestoreMessage
		if controller.noticeText() != want || controller.value.Get() != settingsview.DefaultHotkey || controller.busy.Get() {
			t.Fatalf("保存/回退失败状态 = %q / %q / %v", controller.noticeText(), controller.value.Get(), controller.busy.Get())
		}
		if controller.trayStatus() != "无法注册 Alt+Space" {
			t.Fatal("回退失败未在托盘提供真实注册状态")
		}
	})
}

// TestLauncherHotkeyLateRegistrationClearsCurrentFailure 保留候选失败，只清除当前绑定已过期的告警。
func TestLauncherHotkeyLateRegistrationClearsCurrentFailure(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例控制注册超时及迟到平台回复，仅在无头模式运行")
	}
	for _, tc := range []struct {
		name string
		fail bool
	}{
		{name: "启动超时后成功"},
		{name: "候选失败后恢复迟到成功", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var controller *launcherHotkey
			var current *core.Signal[core.HotKeyState]
			var stale *core.Signal[core.HotKeyState]
			calls, writes := 0, 0
			app := nsgotest.StartApp(t, func(cx *core.Scope) {
				controller = startLauncherHotkey(cx, settingsview.DefaultHotkey, nil,
					func(owner *core.Scope, _ string, _ func()) *launcherKeyBinding {
						calls++
						state := desktop.HotKeyPending
						if tc.fail && calls == 1 {
							state = desktop.HotKeyRegistered
						}
						binding := fakeLauncherKey(owner, state)
						current = core.NewSignal(owner, state)
						binding.state = current.Get
						if tc.fail && calls == 2 {
							stale = current
						}
						return binding
					}, func(string) error { writes++; return nil })
			}, testDesktopEnvironment())
			if tc.fail {
				postHotkey(t, app, func() { controller.change("ctrl+alt+k") })
				app.Advance(launcherKeyTimeout) // 候选超时后恢复原键，恢复也先 Pending。
			}
			app.Advance(launcherKeyTimeout)
			postHotkey(t, app, func() {
				if controller.options().Notice() == "" {
					t.Fatal("当前绑定超时未显示失败说明")
				}
				if stale != nil {
					stale.Set(desktop.HotKeyRegistered)
				}
				current.Set(desktop.HotKeyRegistered)
			})
			postHotkey(t, app, func() {
				want := ""
				if tc.fail {
					want = launcherKeyTimeoutMessage
				}
				if got := controller.options().Notice(); got != want {
					t.Fatalf("当前绑定迟到成功后的说明 = %q，期望 %q", got, want)
				}
				if controller.value.Get() != settingsview.DefaultHotkey || writes != 0 || controller.busy.Get() || controller.status.Get() != desktop.HotKeyRegistered {
					t.Fatalf("迟到回复改变保存值或事务状态：value=%q writes=%d busy=%v state=%v", controller.value.Get(), writes, controller.busy.Get(), controller.status.Get())
				}
			})
		})
	}
}

// TestLauncherHotkeyReleaseDuringShutdown 不在父 owner 清理中重新登记绑定或保留排队恢复。
func TestLauncherHotkeyReleaseDuringShutdown(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("无头模式检查父 Scope 清理，不关闭真实原生 App")
	}
	var owner *core.Scope
	calls := 0
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		owner = cx.Child()
		owner.Run(func() {
			controller := startLauncherHotkey(owner, settingsview.DefaultHotkey, nil,
				func(scope *core.Scope, _ string, _ func()) *launcherKeyBinding {
					calls++
					return fakeLauncherKey(scope, desktop.HotKeyRegistered)
				}, func(string) error { return nil })
			owner.Cleanup(controller.beginRecording())
		})
	}, testDesktopEnvironment())
	postHotkey(t, app, owner.Dispose)
	if calls != 1 {
		t.Fatalf("父 Scope 清理重新登记了 %d 次", calls-1)
	}
}

// TestLauncherHotkeyTrayConflictHasChangeEntry 确认冲突时托盘可直接进入通用设置，备用唤起仍可用。
func TestLauncherHotkeyTrayConflictHasChangeEntry(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("托盘点击与冲突注入仅在无头模式可用")
	}
	app := startTestApp(t, t.Context(), nil, noApplications, nsgotest.HotKeyTaken(settingsview.DefaultHotkey))
	panel := launcherPanel(t, app)
	panel.Close()
	app.ClickTrayTitle("NSpark", core.MouseButtonRight)
	app.ChoosePopup("修改呼出快捷键")
	panel.Find("id:app-settings-hotkey")
	if text := panel.Find("id:app-settings-hotkey-status").Text; !strings.Contains(text, "已被占用") {
		t.Fatalf("设置未显示真实快捷键冲突：%q", text)
	}
	panel.Press("id:app-settings-hotkey-quick")
	panel.Press("id:app-settings-hotkey-ctrl-space")
	waitHotkeyText(t, panel, "当前快捷键：Ctrl+Space")
	app.ClickTrayTitle("NSpark", core.MouseButtonRight)
	if slices.ContainsFunc(app.PopupMenu, func(item nsgotest.MenuItem) bool { return strings.Contains(item.Label, "已被占用") }) {
		t.Fatal("修复冲突后托盘仍显示旧默认键已被占用")
	}
	app.ChoosePopup("打开 NSpark")
	if app.Quits != 0 {
		t.Fatal("托盘备用打开不能退出宿主")
	}
}

// TestLauncherHotkeyDetachedSettingsKeepsApplicationOwner 分离、主题与结束设置不释放应用级唤起注册。
func TestLauncherHotkeyDetachedSettingsKeepsApplicationOwner(t *testing.T) {
	const next = "ctrl+alt+k"
	var main *mainPanel
	var showSettings func()
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
		mode := core.NewSignal(cx, panelModeLauncher)
		key := newLauncherHotkey(cx, func() {
			if main != nil {
				main.Toggle()
			}
		})
		options := settingsview.Options{
			Section: core.NewSignal(cx, settingsview.SectionGeneral), Hotkey: key.options(),
		}
		showSettings = func() { showPanelMode(main, mode, panelModeSettings) }
		showLauncher := func() { showPanelMode(main, mode, panelModeLauncher) }
		index := search.NewIndex(nil)
		// 使用生产组合组件并持有明确的 panel；OpenPanel 不自动成为 desktop.MainWindow。
		main = openLauncherPanel(cx, New(nil, noApplications, nil, nil, nil).panelContent(
			func() *search.Index { return index }, core.MustParseSVG(brandSVG), mode,
			options, nil, showSettings, showLauncher, func() *mainPanel { return main }, nil,
		))
		main.OnClosing(cx, func(e *desktop.WindowClosing) {
			e.Cancel()
			main.Hide()
		})
		main.Focus()
	}, testDesktopEnvironment())
	panel := launcherPanel(t, app)
	panel.Press("id:launcher-brand")
	panel.Press("id:app-settings-nav-general")
	panel.Press("id:app-settings-hotkey")
	panel.Focus("id:app-settings-hotkey")
	panel.Key(next)
	waitHotkeyText(t, panel, "当前快捷键：Ctrl+Alt+K")
	if value, ok := app.Storage().GetItem("launcher.hotkey"); !ok || value != next {
		t.Fatalf("录入未保存新组合：%q（存在 %v）", value, ok)
	}
	panel.Key("ctrl+d")
	window := app.Surface("id:settings-detached")
	window.Find("id:app-settings-hotkey")
	waitHotkeyText(t, window, "当前快捷键：Ctrl+Alt+K")
	// 独立窗取得焦点后主面板可因失焦隐藏；隐藏时搜索 Input 按既有合同卸载。
	if panel.Exists("id:app-settings-hotkey") || !panel.Exists("id:launcher-query-region") {
		t.Fatalf("设置分离后的主面板正文不符合预期：\n%s", panel.Dump())
	}
	window.Press("id:panel-content-actions")
	window.Press("id:panel-action-appearance")
	window.Focus("id:app-settings-theme")
	window.Key("down")
	window.Key("down")
	window.Key("enter")
	window.Press("id:app-settings-nav-general")
	waitHotkeyText(t, window, "当前快捷键：Ctrl+Alt+K")

	// 重复入口只切换、聚焦现有独立窗；不能产生新的设置正文或暂停宿主快捷键。
	postHotkey(t, app, showSettings)
	if panel.Exists("id:app-settings") || len(settingsWindows(t, app)) != 1 {
		t.Fatal("重复快捷键设置入口创建了第二份内置设置")
	}
	window.Key("ctrl+q")
	postHotkey(t, app, main.Focus)
	panel.WaitFor("id:launcher-query", time.Second)
	panel.Press("id:launcher-brand")
	panel.Press("id:app-settings-nav-general")
	waitHotkeyText(t, panel, "当前快捷键：Ctrl+Alt+K")
	if value, ok := app.Storage().GetItem("launcher.hotkey"); !ok || value != next {
		t.Fatal("结束内置设置改变了应用级快捷键配置")
	}
}

// waitHotkeyText 在同一个 Text 节点读取状态，不把注册状态误认为嵌套的 Text。
func waitHotkeyText(t *testing.T, surface *nsgotest.Surface, want string) {
	t.Helper()
	surface.WaitUntil(3*time.Second, func() bool {
		return surface.Find("id:app-settings-hotkey-status").Text == want
	})
}

// fakeLauncherKey 保留与生产相同的 Scope 取消合同，只替换平台状态来源。
func fakeLauncherKey(owner *core.Scope, state core.HotKeyState) *launcherKeyBinding {
	binding := &launcherKeyBinding{}
	owner.Run(func() {
		binding.scope = owner.Child()
		signal := core.NewSignal(owner, state)
		binding.state = signal.Get
	})
	return binding
}

// postHotkey 执行动作并交付排队平台回复，调用时序与实际图线程一致。
func postHotkey(t *testing.T, app *nsgotest.App, action func()) {
	t.Helper()
	app.Post(action)
	app.Settle()
}

// waitLauncherKeyState 在图线程读取公开状态，不从测试 goroutine 直接读响应式信号。
func waitLauncherKeyState(t *testing.T, app *nsgotest.App, binding *launcherKeyBinding, want core.HotKeyState) {
	t.Helper()
	app.WaitUntil(3*time.Second, func() bool {
		result := make(chan core.HotKeyState, 1)
		app.Post(func() { result <- binding.state() })
		app.Settle()
		return <-result == want
	})
}
