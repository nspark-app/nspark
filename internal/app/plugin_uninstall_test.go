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
	h.deliver(hostPluginPackage(t, "uninstall.nspark", "1.0.0", nil))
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
