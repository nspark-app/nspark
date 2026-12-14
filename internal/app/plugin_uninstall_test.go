package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

func TestPluginUninstallMissingResourcesFromSettings(test *testing.T) {
	harness := startHostInstallHarness(test)
	first := pluginSearchRecord(test, "dev.fixture.first", true)
	second := pluginSearchRecord(test, "dev.fixture.second", true)
	other := pluginSearchRecord(test, "dev.fixture.working", true)
	second.TransactionID = "CCCCCCCCCCCCCCCCCCCCCCCCCC"
	var err error
	second.Directory, err = catalog.VersionDirectory(second.Manifest.ID, second.Manifest.Version, second.TransactionID)
	if err != nil {
		test.Fatal(err)
	}
	for _, record := range []catalog.Record{first, second, other} {
		writeSearchInstallation(test, harness.root, record)
		if record.Manifest.ID == other.Manifest.ID {
			continue
		}
		entry := filepath.Join(harness.root, filepath.FromSlash(record.Directory), record.Manifest.Entry)
		if err := os.Remove(entry); err != nil {
			test.Fatal(err)
		}
		data := filepath.Join(harness.root, "plugin-data", record.Manifest.ID)
		if err := os.MkdirAll(data, 0o700); err != nil {
			test.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "data.txt"), []byte("保留"), 0o600); err != nil {
			test.Fatal(err)
		}
	}
	harness.deliver(hostPluginPackage(test, "incoming.nspp", "1.0.0", nil))
	harness.surface.WaitFor("id:plugin-missing-resource", 3*time.Second)
	harness.surface.Find("id:plugin-missing-resource >> text:" + first.Manifest.ID)
	if !harness.surface.Find("id:plugin-import-more").Props.Disabled || harness.surface.Exists("id:plugin-preview") {
		test.Fatal("恢复期间不应导入插件")
	}
	harness.surface.Press("id:plugin-missing-uninstall")
	harness.surface.Press("id:plugin-uninstall-delete-data")
	harness.surface.Press("id:plugin-uninstall-cancel")
	harness.surface.Press("id:plugin-missing-uninstall")
	if harness.surface.Find("id:plugin-uninstall-delete-data").Props.Checked {
		test.Fatal("取消后仍勾选删除数据")
	}
	harness.surface.Press("id:plugin-uninstall-confirm")
	harness.surface.WaitFor("id:plugin-missing-resource >> text:"+second.Manifest.ID, 3*time.Second)
	state := harness.state(test)
	if state.Phase != installflow.Unavailable || state.RecoveryRequired || len(state.Records) != 0 || state.Message != installflow.MessageUninstallMoreMissing {
		test.Fatalf("还有缺失资源时发布了错误状态：%+v", state)
	}
	harness.surface.Press("id:plugin-missing-uninstall")
	harness.surface.Press("id:plugin-uninstall-delete-data")
	harness.surface.Press("id:plugin-uninstall-confirm")
	harness.surface.WaitFor("id:plugin-record-"+other.Manifest.ID, 3*time.Second)
	store := harness.store(test)
	if pending, err := store.PendingUninstallCleanups(test.Context()); err != nil || len(pending) != 0 {
		test.Fatalf("恢复后仍有未完成的清理：%+v, %v", pending, err)
	}
	if matches := pluginSearchMatches(test, harness, "timestamp"); len(matches) != 1 || matches[0].ID != "plugin:"+other.Manifest.ID {
		test.Fatalf("恢复后的搜索条目异常：%+v", matches)
	}
	if data, err := os.ReadFile(filepath.Join(harness.root, "plugin-data", first.Manifest.ID, "data.txt")); err != nil || string(data) != "保留" {
		test.Fatalf("第一个插件数据未保留：%q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(harness.root, "plugin-data", second.Manifest.ID)); !errors.Is(err, fs.ErrNotExist) {
		test.Fatalf("第二个插件数据未删除：%v", err)
	}
}

func TestPluginUninstallHostStorageAndGrants(test *testing.T) {
	for _, scenario := range []struct {
		name       string
		deleteData bool
		wantValue  string
	}{
		{name: "keep legacy storage", wantValue: "retained"},
		{name: "delete legacy storage", deleteData: true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			harness := startHostInstallHarness(test)
			record := pluginSearchRecord(test, hostTestPluginID, true)
			record.Manifest.Capabilities = []string{"plugin.storage"}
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
				if err := settingsview.SavePluginGrants(harness.scope, hostTestPluginID, record.Manifest.Capabilities, nil); err != nil {
					test.Error(err)
				}
				harness.startup()
			})
			harness.app.Settle()
			store := harness.store(test)
			harness.app.WaitUntil(3*time.Second, func() bool { return len(harness.state(test).Records) == 1 })
			harness.app.Post(func() {
				if grants := harness.settings.Plugins.CapabilityGrants(record).Granted; len(grants) != 0 {
					test.Errorf("卸载前的撤销记录无效：%v", grants)
				}
				harness.settings.Plugins.Uninstall(record, scenario.deleteData)
			})
			harness.app.WaitUntil(3*time.Second, func() bool { return harness.state(test).ConfirmedUninstallSnapshot() })
			if state := harness.state(test); state.Error || len(state.Records) != 0 {
				test.Fatalf("卸载状态异常：%+v", state)
			}
			if value := readPartition(test, harness.app, harness.scope, hostTestPluginID, "legacy"); value != scenario.wantValue {
				test.Fatalf("旧分区值 = %q，期望 %q", value, scenario.wantValue)
			}
			harness.app.Post(func() {
				if grants := harness.settings.Plugins.CapabilityGrants(record).Granted; !slices.Equal(grants, record.Manifest.Capabilities) {
					test.Errorf("卸载未重置授权记录：%v", grants)
				}
			})
			harness.app.Settle()
			if pending, err := store.PendingUninstallCleanups(test.Context()); err != nil || len(pending) != 0 {
				test.Fatalf("宿主清理完成后仍有记录：%+v, %v", pending, err)
			}
		})
	}
}

// 令图线程先等待操作取消，再处理已排队的清理请求，模拟退出时的交错。
func TestPluginUninstallCanceledPostSkipsCleanup(test *testing.T) {
	var scope *core.Scope
	app := nsgotest.StartApp(test, func(owner *core.Scope) { scope = owner }, testDesktopEnvironment())
	app.Post(func() {
		ctx, cancel := context.WithTimeout(test.Context(), 30*time.Millisecond)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			result <- postPluginCleanup(ctx, scope, func() error {
				test.Error("已取消的图线程回调仍执行了清理")
				return nil
			})
		}()
		select {
		case err := <-result:
			if !errors.Is(err, context.DeadlineExceeded) {
				test.Errorf("等待超时返回 %v", err)
			}
		case <-time.After(time.Second):
			test.Error("图线程等待清理时无法取消")
		}
	})
	app.Settle()
}

// TestPluginUninstallFromDetailRemovesInstallation 走真实安装器、设置详情和二次确认，
// 验证卸载完成快照、磁盘目录与列表状态，不执行夹具入口。
func TestPluginUninstallFromDetailRemovesInstallation(t *testing.T) {
	requireWindowsStore(t)
	h := startHostInstallHarness(t)
	h.deliver(hostPluginPackage(t, "uninstall.nspp", "1.0.0", nil))
	store := h.store(t)

	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-confirm")
	h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
	h.surface.Press("id:plugin-install-done")
	h.surface.WaitFor("id:plugin-list", 3*time.Second)

	h.surface.Press("id:plugin-record-" + hostTestPluginID)
	h.surface.WaitFor("id:plugin-detail", time.Second)
	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	if nsgotest.Target() == "windows" {
		h.surface.Screenshot("plugin-uninstall/dialog")
	}
	h.surface.Press("id:plugin-uninstall-confirm")
	h.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)

	h.surface.WaitFor("id:plugin-list", 3*time.Second)
	h.surface.Find("id:plugin-status >> text:" + installflow.MessageUninstalled)
	if h.surface.Exists("id:plugin-detail") {
		t.Fatal("卸载完成后仍停留在已移除插件的详情")
	}
	if got := store.Snapshot(); len(got) != 0 {
		t.Fatalf("卸载后的 Store 快照 = %+v, want empty", got)
	}
	if _, err := os.Lstat(filepath.Join(h.root, hostTestPluginID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("卸载后插件目录仍存在或检查失败：%v", err)
	}
}

// 卸载已提交时，即使临时目录无法清理，启动器也应采用最新安装清单。
func TestPluginUninstallCleanupFailureUpdatesSearch(test *testing.T) {
	harness := startHostInstallHarness(test)
	target := pluginSearchRecord(test, hostTestPluginID, true)
	other := pluginSearchRecord(test, "dev.fixture.other", true)
	writeSearchInstallation(test, harness.root, target)
	writeSearchInstallation(test, harness.root, other)
	harness.app.Post(harness.startup)
	harness.app.Settle()
	harness.store(test)
	harness.app.WaitUntil(3*time.Second, func() bool {
		return len(pluginSearchMatches(test, harness, "timestamp")) == 2
	})

	tempRoot := filepath.Join(harness.root, "plugin-temp")
	if err := os.MkdirAll(tempRoot, 0o700); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempRoot, hostTestPluginID), []byte("保留"), 0o600); err != nil {
		test.Fatal(err)
	}
	harness.app.Post(func() { harness.settings.Plugins.Uninstall(target, false) })
	harness.app.WaitUntil(3*time.Second, func() bool {
		return harness.state(test).Message == installflow.MessageUninstallTempFailed
	})
	state := harness.state(test)
	if !state.Error || len(state.Records) != 1 || state.Records[0].Manifest.ID != other.Manifest.ID {
		test.Fatalf("清理失败后的安装状态异常：%+v", state)
	}
	if matches := pluginSearchMatches(test, harness, target.Manifest.ID); len(matches) != 0 {
		test.Fatalf("清理失败后仍能搜索到已卸载插件：state=%+v matches=%+v", state, matches)
	}
	if matches := pluginSearchMatches(test, harness, other.Manifest.ID); len(matches) != 1 || matches[0].ID != "plugin:"+other.Manifest.ID {
		test.Fatalf("清理失败后其他插件搜索结果异常：%+v", matches)
	}
}
