package app

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

func TestPluginClearDataChecksInstallationBeforeClearingBothStores(test *testing.T) {
	for _, scenario := range []string{"stale detail", "changed current", "confirmed"} {
		test.Run(scenario, func(test *testing.T) {
			harness := startHostInstallHarness(test)
			record := pluginSearchRecord(test, hostTestPluginID, true)
			writeSearchInstallation(test, harness.root, record)
			harness.app.Post(func() {
				part := harness.scope.Child()
				part.Run(func() {
					part.ProvideStorage(hostTestPluginID, 0)
					if err := part.Storage().SetItem("legacy", "retained"); err != nil {
						test.Error(err)
					}
				})
				part.Dispose()
				harness.startup()
			})
			harness.app.Settle()
			store := harness.store(test)
			harness.app.WaitUntil(3*time.Second, func() bool { return len(harness.state(test).Records) == 1 })
			data, err := store.PluginStorage(hostTestPluginID)
			if err != nil {
				test.Fatal(err)
			}
			if err := data.SetItem(test.Context(), "current", "retained"); err != nil {
				test.Fatal(err)
			}
			switch scenario {
			case "stale detail":
				record.Enabled = false
			case "changed current":
				changed := record.Clone()
				changed.Enabled = false
				writeSearchInstallation(test, harness.root, changed)
			}
			revision := harness.state(test).Revision
			harness.app.Post(func() { harness.settings.Plugins.ClearData(record) })
			harness.app.WaitUntil(3*time.Second, func() bool {
				state := harness.state(test)
				return state.Revision > revision && state.Phase == installflow.Idle
			})
			state := harness.state(test)
			wantValue, wantMessage := "retained", installflow.MessageDataClearConflict
			if scenario == "confirmed" {
				wantValue, wantMessage = "", installflow.MessageDataCleared
			}
			if state.Message != wantMessage || state.Error != (scenario != "confirmed") || len(state.Records) != 1 {
				test.Errorf("清除结果异常：%+v", state)
			}
			if legacy := readPartition(test, harness.app, harness.scope, hostTestPluginID, "legacy"); legacy != wantValue {
				test.Errorf("旧版分区值 = %q，期望 %q", legacy, wantValue)
			}
			if value, found, err := data.GetItem(test.Context(), "current"); err != nil || found != (wantValue != "") || value != wantValue {
				test.Errorf("当前数据 = (%q, %v, %v)，期望 %q", value, found, err, wantValue)
			}
		})
	}
}

// readPartition 在应用图线程读取指定插件分区的一个键。
func readPartition(t *testing.T, app *nsgotest.App, cx *core.Scope, id, key string) string {
	t.Helper()
	var value string
	app.Post(func() {
		part := cx.Child()
		part.Run(func() {
			part.ProvideStorage(id, 0)
			value, _ = part.Storage().GetItem(key)
		})
		part.Dispose()
	})
	app.Settle()

	return value
}

// TestClearPluginStorageOnlyClearsTargetPartition 验证按插件 ID 清除存储分区
// 不会影响其他插件的数据。
func TestClearPluginStorageOnlyClearsTargetPartition(t *testing.T) {
	var cx *core.Scope
	app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, testDesktopEnvironment())

	app.Post(func() {
		for _, fixture := range []struct{ id, key, value string }{
			{id: "dev.example.one", key: "k", value: "1"},
			{id: "dev.example.two", key: "k", value: "2"},
		} {
			part := cx.Child()
			part.Run(func() {
				part.ProvideStorage(fixture.id, 0)
				if err := part.Storage().SetItem(fixture.key, fixture.value); err != nil {
					t.Errorf("SetItem(%q) error = %v", fixture.id, err)
				}
			})
			part.Dispose()
		}
	})
	app.Settle()

	var clearErr error
	app.Post(func() { clearErr = clearPluginStorage(cx, "dev.example.one") })
	app.Settle()
	if clearErr != nil {
		t.Fatalf("clearPluginStorage() error = %v", clearErr)
	}
	if got := readPartition(t, app, cx, "dev.example.one", "k"); got != "" {
		t.Fatalf("目标分区未清空：%q", got)
	}
	if got := readPartition(t, app, cx, "dev.example.two", "k"); got != "2" {
		t.Fatalf("其他插件分区被误删：%q", got)
	}
}
