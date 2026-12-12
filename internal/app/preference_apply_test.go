//go:build windows

package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

func TestPreferenceApplyCommitsAfterPlatformConfirmation(test *testing.T) {
	const original = "ctrl+alt+shift+f21"
	const next = "ctrl+alt+shift+f22"
	var controller *launcherHotkey
	var before settingsview.PreferenceState
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		if err := settingsview.BindLocalPreferences(scope); err != nil {
			test.Fatal(err)
		}
		if err := settingsview.SaveHotkey(scope, original); err != nil {
			test.Fatal(err)
		}
		if err := settingsview.SavePluginRecovery(scope, time.Minute); err != nil {
			test.Fatal(err)
		}
		var err error
		before, err = settingsview.ReadPreferenceState(scope)
		if err != nil {
			test.Fatal(err)
		}
		controller = newLauncherHotkey(scope, nil)
		desktop.OpenWindow(scope, desktop.WindowOptions{Title: "Preference application test", Width: 300, Height: 100}, func(*core.Scope) core.Node {
			return core.Text{TestID: "applied-hotkey", ContentFunc: controller.value.Get}
		})
	}, testDesktopEnvironment())
	waitLauncherKeyState(test, app, controller.active, desktop.HotKeyRegistered)
	values := map[string]string{
		"appearance": "dark", "launcher.hotkey": next, "appearance.material": "mica",
		"clipboard.autopaste": "5", "plugin.update-check": "0",
	}
	replies := 0
	var applyErr error
	var guard *settingsview.PreferenceGuard
	app.Post(func() {
		var err error
		guard, err = settingsview.BeginPreferenceGuard(test.Context(), controller.owner)
		if err != nil {
			test.Error(err)
			return
		}
		controller.applyPreferences(test.Context(), settingsview.PreferenceChange{
			Revision: before.Revision, Values: values, Guard: guard,
		}, func(err error) {
			replies++
			applyErr = err
		})
	})
	app.WaitUntil(4*time.Second, func() bool {
		result := make(chan bool, 1)
		app.Post(func() { result <- replies != 0 })
		app.Settle()
		return <-result
	})
	postHotkey(test, app, func() {
		if replies != 1 || applyErr != nil || controller.value.Get() != next || controller.status.Get() != desktop.HotKeyRegistered || controller.busy.Get() {
			test.Fatalf("application did not finish exactly once with confirmed registration: replies=%d error=%v", replies, applyErr)
		}
		current, err := guard.State()
		if err != nil || !maps.Equal(current.Values, values) || current.Revision == before.Revision {
			test.Fatal("successful application did not persist the whole candidate")
		}
		if settingsview.ReadSavedPluginRecovery(controller.owner) != settingsview.DefaultPluginRecovery {
			test.Fatal("omitted preference retained the previous value")
		}
		if err := settingsview.SavePluginUpdateCheck(controller.owner, true); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("confirmed platform application released guard before caller finalization")
		}
		guard.Close()
		if _, err := settingsview.ReadPreferenceState(controller.owner); err != nil {
			test.Fatal("caller finalization did not release guard")
		}
	})
	if appAppearance(test, app, controller.owner) != core.AppearanceDark {
		test.Fatal("successful application did not publish appearance")
	}
}

type preferenceApplyHarness struct {
	app        *nsgotest.App
	controller *launcherHotkey
	before     settingsview.PreferenceState
	states     []*core.Signal[core.HotKeyState]
	keys       []string
	replies    []error
}

func startPreferenceApplyHarness(test *testing.T, statuses ...core.HotKeyState) *preferenceApplyHarness {
	test.Helper()
	if nsgotest.Target() != "" {
		test.Skip("可控平台注册与故障注入仅在无头模式运行")
	}
	harness := &preferenceApplyHarness{}
	harness.app = nsgotest.StartApp(test, func(root *core.Scope) {
		owner := root.Child()
		owner.Run(func() {
			if err := settingsview.BindLocalPreferences(owner); err != nil {
				test.Fatal(err)
			}
			register := func(scope *core.Scope, key string, _ func()) *launcherKeyBinding {
				state := desktop.HotKeyRegistered
				if len(harness.keys) < len(statuses) {
					state = statuses[len(harness.keys)]
				}
				harness.keys = append(harness.keys, key)
				binding := fakeLauncherKey(scope, state)
				signal := core.NewSignal(owner, state)
				harness.states = append(harness.states, signal)
				binding.state = signal.Get
				return binding
			}
			harness.controller = startLauncherHotkey(owner, settingsview.DefaultHotkey, nil, register,
				func(key string) error { return settingsview.SaveHotkey(owner, key) })
			var err error
			harness.before, err = settingsview.ReadPreferenceState(owner)
			if err != nil {
				test.Fatal(err)
			}
		})
	}, testDesktopEnvironment())
	return harness
}

func (harness *preferenceApplyHarness) apply(ctx context.Context, values map[string]string) {
	harness.controller.applyPreferences(ctx, settingsview.PreferenceChange{
		Revision: harness.before.Revision, Values: values,
	}, func(err error) { harness.replies = append(harness.replies, err) })
}

func TestPreferenceApplyWaitsAndPreventsInterleavedWrites(test *testing.T) {
	harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, desktop.HotKeyPending)
	values := map[string]string{"launcher.hotkey": "ctrl+alt+k", "appearance": "dark"}
	postHotkey(test, harness.app, func() {
		harness.apply(test.Context(), values)
		values["appearance"] = "light"
		if !harness.controller.busy.Get() || len(harness.replies) != 0 {
			test.Fatal("pending platform registration was reported as complete")
		}
		if err := settingsview.SaveWindowMaterial(harness.controller.owner, desktop.WindowMaterialMica); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("ordinary settings write bypassed application barrier")
		}
		if settingsview.ReadSavedHotkey(harness.controller.owner) != settingsview.DefaultHotkey {
			test.Fatal("candidate hotkey was saved before platform confirmation")
		}
		harness.controller.change("ctrl+alt+l")
		if len(harness.keys) != 2 {
			test.Fatal("ordinary key change bypassed busy controller")
		}
		harness.states[1].Set(desktop.HotKeyRegistered)
	})
	postHotkey(test, harness.app, func() {
		state, err := settingsview.ReadPreferenceState(harness.controller.owner)
		if err != nil || state.Values["appearance"] != "dark" || len(harness.replies) != 1 || harness.replies[0] != nil {
			test.Fatal("confirmation did not commit the frozen candidate")
		}
	})
}

func TestPreferenceApplyFailureRestoresBindingWithoutWriting(test *testing.T) {
	for _, testCase := range []struct {
		name      string
		candidate core.HotKeyState
		restore   core.HotKeyState
		want      error
	}{
		{name: "taken", candidate: desktop.HotKeyTaken, restore: desktop.HotKeyRegistered, want: settingsview.ErrPreferenceKeyTaken},
		{name: "unavailable", candidate: desktop.HotKeyUnsupported, restore: desktop.HotKeyRegistered, want: settingsview.ErrPreferenceKeyUnavailable},
		{name: "timeout", candidate: desktop.HotKeyPending, restore: desktop.HotKeyRegistered, want: settingsview.ErrPreferenceKeyTimeout},
		{name: "restore failure", candidate: desktop.HotKeyTaken, restore: desktop.HotKeyUnsupported, want: settingsview.ErrPreferenceKeyRestore},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, testCase.candidate, testCase.restore)
			postHotkey(test, harness.app, func() {
				harness.apply(test.Context(), map[string]string{"launcher.hotkey": "ctrl+alt+k", "appearance": "dark"})
			})
			if testCase.candidate == desktop.HotKeyPending {
				harness.app.Advance(launcherKeyTimeout)
			}
			postHotkey(test, harness.app, func() {
				if len(harness.replies) != 1 || !errors.Is(harness.replies[0], testCase.want) {
					test.Fatalf("failed application = %v, want %v", harness.replies, testCase.want)
				}
				state, err := settingsview.ReadPreferenceState(harness.controller.owner)
				if err != nil || state.Revision != harness.before.Revision || !maps.Equal(state.Values, harness.before.Values) {
					test.Fatal("platform failure modified saved preferences")
				}
				if harness.controller.busy.Get() || harness.controller.value.Get() != settingsview.DefaultHotkey || len(harness.keys) != 3 {
					test.Fatal("failed candidate did not finish restoring prior binding")
				}
				harness.states[1].Set(desktop.HotKeyRegistered)
			})
			postHotkey(test, harness.app, func() {
				if len(harness.replies) != 1 || harness.controller.value.Get() != settingsview.DefaultHotkey {
					test.Fatal("late registration accepted an already failed candidate")
				}
			})
		})
	}
}

func TestPreferenceApplyCancellationAndShutdown(test *testing.T) {
	for _, shutdown := range []bool{false, true} {
		name := "cancel"
		if shutdown {
			name = "shutdown"
		}
		test.Run(name, func(test *testing.T) {
			harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, desktop.HotKeyPending)
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			postHotkey(test, harness.app, func() {
				harness.apply(ctx, map[string]string{"launcher.hotkey": "ctrl+alt+k"})
				if shutdown {
					harness.controller.owner.Dispose()
				}
				cancel()
			})
			if shutdown {
				postHotkey(test, harness.app, func() {
					if len(harness.keys) != 2 || len(harness.replies) != 0 {
						test.Fatal("shutdown registered another key or delivered an application callback")
					}
				})
				return
			}
			harness.app.WaitUntil(time.Second, func() bool {
				result := make(chan bool, 1)
				harness.app.Post(func() { result <- len(harness.replies) != 0 })
				harness.app.Settle()
				return <-result
			})
			postHotkey(test, harness.app, func() {
				if len(harness.replies) != 1 || !errors.Is(harness.replies[0], context.Canceled) || len(harness.keys) != 3 {
					test.Fatal("canceled candidate did not restore prior key exactly once")
				}
				state, err := settingsview.ReadPreferenceState(harness.controller.owner)
				if err != nil || state.Revision != harness.before.Revision {
					test.Fatal("cancellation changed preferences or retained the edit barrier")
				}
			})
		})
	}
}

func TestPreferenceApplyRejectsStaleRevisionBeforeRegistration(test *testing.T) {
	harness := startPreferenceApplyHarness(test)
	postHotkey(test, harness.app, func() {
		if err := settingsview.SaveAutoPaste(harness.controller.owner, 5*time.Second); err != nil {
			test.Fatal(err)
		}
		harness.apply(test.Context(), map[string]string{"launcher.hotkey": "ctrl+alt+k"})
		if len(harness.replies) != 1 || !errors.Is(harness.replies[0], settingsview.ErrPreferenceConflict) || len(harness.keys) != 1 {
			test.Fatal("stale candidate changed system registration")
		}
	})
}

func TestPreferenceApplySameKeyAndStorageUncertainty(test *testing.T) {
	harness := startPreferenceApplyHarness(test)
	postHotkey(test, harness.app, func() {
		harness.apply(test.Context(), map[string]string{"appearance": "dark"})
		if len(harness.replies) != 1 || harness.replies[0] != nil || len(harness.keys) != 1 {
			test.Fatal("unchanged confirmed key was unnecessarily registered again")
		}
		var err error
		harness.before, err = settingsview.ReadPreferenceState(harness.controller.owner)
		if err != nil {
			test.Fatal(err)
		}
		path := filepath.Join(harness.controller.owner.DataDir(), "preferences", "preferences.json")
		if err := os.WriteFile(path, []byte("externally changed"), 0o600); err != nil {
			test.Fatal(err)
		}
		harness.apply(test.Context(), map[string]string{"launcher.hotkey": "ctrl+alt+k", "appearance": "light"})
	})
	postHotkey(test, harness.app, func() {
		if len(harness.replies) != 2 || !errors.Is(harness.replies[1], settingsview.ErrPreferenceUncertain) {
			test.Fatal("unconfirmed file state was reported as successful application")
		}
		if !strings.Contains(harness.controller.noticeText(), "不确定") || strings.Contains(harness.controller.noticeText(), "未更改设置") {
			test.Fatal("uncertain persistence misleadingly promises unchanged disk state")
		}
		if _, err := settingsview.ReadPreferenceState(harness.controller.owner); !errors.Is(err, settingsview.ErrPreferenceUncertain) {
			test.Fatal("uncertain preferences accepted for another application")
		}
	})
}

func TestPreferenceApplySameKeyFailureKeepsConfirmedBinding(test *testing.T) {
	harness := startPreferenceApplyHarness(test)
	postHotkey(test, harness.app, func() {
		path := filepath.Join(harness.controller.owner.DataDir(), "preferences", "preferences.json")
		if err := os.WriteFile(path, []byte("externally changed"), 0o600); err != nil {
			test.Fatal(err)
		}
		harness.apply(test.Context(), map[string]string{"appearance": "dark"})
		if len(harness.replies) != 1 || !errors.Is(harness.replies[0], settingsview.ErrPreferenceUncertain) {
			test.Fatal("uncertain file state was accepted")
		}
		if len(harness.keys) != 1 || harness.controller.status.Get() != desktop.HotKeyRegistered || harness.controller.busy.Get() {
			test.Fatal("unchanged registered key was unnecessarily released after file failure")
		}
	})
}

func TestPreferenceApplyCompletionDoesNotInheritTemporaryOwner(test *testing.T) {
	harness := startPreferenceApplyHarness(test)
	postHotkey(test, harness.app, func() {
		transient := harness.controller.owner.Child()
		var callbackContext context.Context
		transient.Run(func() {
			harness.controller.applyPreferences(test.Context(), settingsview.PreferenceChange{
				Revision: harness.before.Revision, Values: map[string]string{"appearance": "dark"},
			}, func(err error) {
				if err != nil {
					test.Fatal(err)
				}
				callbackContext = harness.controller.owner.Context()
			})
		})
		transient.Dispose()
		if callbackContext == nil || callbackContext.Err() != nil {
			test.Fatal("application completion inherited a temporary or disposed owner")
		}
	})
}

func TestPreferenceApplyRetainsPreviewGuardThroughFinalization(test *testing.T) {
	harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, desktop.HotKeyPending)
	var guard *settingsview.PreferenceGuard
	values := map[string]string{"launcher.hotkey": "ctrl+alt+k", "appearance": "dark"}
	postHotkey(test, harness.app, func() {
		var err error
		guard, err = settingsview.BeginPreferenceGuard(test.Context(), harness.controller.owner)
		if err != nil {
			test.Fatal(err)
		}
		harness.controller.applyPreferences(test.Context(), settingsview.PreferenceChange{
			Revision: harness.before.Revision, Values: values, Guard: guard,
		}, func(err error) { harness.replies = append(harness.replies, err) })
		if _, err := guard.State(); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("preview exposed state before platform confirmation")
		}
		harness.states[1].Set(desktop.HotKeyRegistered)
	})
	postHotkey(test, harness.app, func() {
		if len(harness.replies) != 1 || harness.replies[0] != nil || harness.controller.value.Get() != values["launcher.hotkey"] {
			test.Fatal("guarded application did not confirm registration and persistence")
		}
		state, err := guard.State()
		if err != nil || !maps.Equal(state.Values, values) || state.Revision == harness.before.Revision {
			test.Fatal("guarded application did not publish confirmed revision")
		}
		if err := settingsview.SavePluginUpdateCheck(harness.controller.owner, false); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("application released preview barrier before finalization")
		}
		if _, err := settingsview.ReadPreferenceState(harness.controller.owner); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("unowned capture bypassed finalization barrier")
		}
		guard.Close()
		if _, err := settingsview.ReadPreferenceState(harness.controller.owner); err != nil {
			test.Fatal("finalization did not release preview barrier")
		}
	})
}

func TestPreferenceApplyGuardCloseCancelsPendingRegistration(test *testing.T) {
	harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, desktop.HotKeyPending)
	postHotkey(test, harness.app, func() {
		guard, err := settingsview.BeginPreferenceGuard(test.Context(), harness.controller.owner)
		if err != nil {
			test.Fatal(err)
		}
		harness.controller.applyPreferences(test.Context(), settingsview.PreferenceChange{
			Revision: harness.before.Revision, Values: map[string]string{"launcher.hotkey": "ctrl+alt+k"}, Guard: guard,
		}, func(err error) { harness.replies = append(harness.replies, err) })
		guard.Close()
		if err := settingsview.SavePluginUpdateCheck(harness.controller.owner, false); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("closing preview allowed edits before canceled application was observed")
		}
	})
	harness.app.WaitUntil(time.Second, func() bool {
		result := make(chan bool, 1)
		harness.app.Post(func() { result <- len(harness.replies) != 0 })
		harness.app.Settle()
		return <-result
	})
	postHotkey(test, harness.app, func() {
		if len(harness.replies) != 1 || !errors.Is(harness.replies[0], context.Canceled) || len(harness.keys) != 3 {
			test.Fatal("closing preview did not promptly cancel and restore prior key")
		}
		state, err := settingsview.ReadPreferenceState(harness.controller.owner)
		if err != nil || !reflect.DeepEqual(state, harness.before) {
			test.Fatal("preview cancellation wrote a candidate or retained barrier")
		}
	})
}

func TestPreferenceApplyFailureDoesNotReleaseBorrowedGuard(test *testing.T) {
	harness := startPreferenceApplyHarness(test, desktop.HotKeyRegistered, desktop.HotKeyTaken, desktop.HotKeyPending)
	var guard *settingsview.PreferenceGuard
	postHotkey(test, harness.app, func() {
		var err error
		guard, err = settingsview.BeginPreferenceGuard(test.Context(), harness.controller.owner)
		if err != nil {
			test.Fatal(err)
		}
		harness.controller.applyPreferences(test.Context(), settingsview.PreferenceChange{
			Revision: harness.before.Revision, Values: map[string]string{"launcher.hotkey": "ctrl+alt+k"}, Guard: guard,
		}, func(err error) { harness.replies = append(harness.replies, err) })
	})
	postHotkey(test, harness.app, func() {
		if len(harness.keys) != 3 || len(harness.replies) != 0 {
			test.Fatal("platform rollback was not pending")
		}
		if err := settingsview.SavePluginUpdateCheck(harness.controller.owner, false); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("rollback released borrowed guard")
		}
		harness.states[2].Set(desktop.HotKeyRegistered)
	})
	postHotkey(test, harness.app, func() {
		if len(harness.replies) != 1 || !errors.Is(harness.replies[0], settingsview.ErrPreferenceKeyTaken) {
			test.Fatal("rollback did not report original registration failure")
		}
		state, err := guard.State()
		if err != nil || !reflect.DeepEqual(state, harness.before) {
			test.Fatal("failed platform application changed guarded state")
		}
		if err := settingsview.SavePluginUpdateCheck(harness.controller.owner, false); !errors.Is(err, settingsview.ErrPreferenceBusy) {
			test.Fatal("failed application consumed caller's preview ownership")
		}
		guard.Close()
	})
}
