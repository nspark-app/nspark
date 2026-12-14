package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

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
