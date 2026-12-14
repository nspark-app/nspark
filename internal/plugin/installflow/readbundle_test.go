package installflow

import (
	"errors"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// TestInstallerReadBundleFollowsStore 验证运行适配器只能读取已确认启用的固定版本。
// 读取不执行包内容；关闭后明确不可用，也不隐式重新打开安装根。
func TestInstallerReadBundleFollowsStore(t *testing.T) {
	installer, _, record := newEnabledInstaller(t)
	policy := install.BundlePolicy{
		ManifestBytes: 1 << 16, BundleBytes: 1 << 20, Host: testPolicy().Host,
	}

	// 新安装默认启用；先显式禁用，验证只读入口与安装状态一致地拒绝，不先返回源码。
	revision := installer.Snapshot().Revision
	if err := installer.SetEnabled(record, false); err != nil {
		t.Fatalf("SetEnabled(false) error = %v", err)
	}
	record.Enabled = false
	waitForState(t, installer, "读取前确认禁用", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.EnabledResult != nil
	})
	if _, err := installer.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy); !errors.Is(err, install.ErrPluginDisabled) {
		t.Fatalf("disabled ReadBundle() error = %v, want ErrPluginDisabled", err)
	}

	revision = installer.Snapshot().Revision
	if err := installer.SetEnabled(record, true); err != nil {
		t.Fatalf("SetEnabled(true) error = %v", err)
	}
	record.Enabled = true
	waitForState(t, installer, "读取前确认启用", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.EnabledResult != nil
	})

	bundle, err := installer.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy)
	if err != nil {
		t.Fatalf("ReadBundle() error = %v", err)
	}
	if bundle.Record.TransactionID != record.TransactionID || bundle.Record.Manifest.ID != record.Manifest.ID {
		t.Fatalf("ReadBundle() record = %+v, want fixed transaction of %+v", bundle.Record, record)
	}
	if bundle.Source != "console.log('1.0.0');" {
		t.Fatalf("ReadBundle() source = %q", bundle.Source)
	}

	// 读取绑定调用方确认过的事务；错误期望值不能静默滑到最新版本。
	if _, err := installer.ReadBundle(t.Context(), record.Manifest.ID, "AAAAAAAAAAAAAAAAAAAAAAAAAA", policy); !errors.Is(err, install.ErrTransactionConflict) {
		t.Fatalf("stale transaction ReadBundle() error = %v, want ErrTransactionConflict", err)
	}

	// 退出后 Store 已关闭；ReadBundle 不重启 worker 或重新打开安装根。
	if err := installer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if _, err := installer.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, policy); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed ReadBundle() error = %v, want ErrUnavailable", err)
	}
}

// TestInstallerReadBundleUnavailableWithoutStore 验证未配置或尚未打开安装根时明确不可用。
func TestInstallerReadBundleUnavailableWithoutStore(t *testing.T) {
	installer := New(t.Context(), t.TempDir(), Options{}, nil)
	if _, err := installer.ReadBundle(t.Context(), "dev.example.x", "AAAAAAAAAAAAAAAAAAAAAAAAAA",
		install.BundlePolicy{ManifestBytes: 1, BundleBytes: 1}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unconfigured ReadBundle() error = %v, want ErrUnavailable", err)
	}
}

func TestInstallerReadResourceFollowsStore(test *testing.T) {
	policy := install.ResourcePolicy{ManifestBytes: 1 << 16, ResourceBytes: 1 << 20, Host: testPolicy().Host}
	unopened := New(test.Context(), test.TempDir(), Options{}, nil)
	if _, err := unopened.ReadResource(test.Context(), "dev.example.x", "AAAAAAAAAAAAAAAAAAAAAAAAAA", "icon.png", policy); !errors.Is(err, ErrUnavailable) {
		test.Fatalf("unopened ReadResource() error = %v, want ErrUnavailable", err)
	}
	installer, _, record := newEnabledInstaller(test)
	read := func(transaction string) (install.Resource, error) {
		return installer.ReadResource(test.Context(), record.Manifest.ID, transaction, record.Manifest.Entry, policy)
	}
	resource, err := read(record.TransactionID)
	if err != nil || resource.Record.TransactionID != record.TransactionID || string(resource.Data) != "console.log('1.0.0');" {
		test.Fatalf("ReadResource() = %+v, %v", resource, err)
	}
	if _, err := read("AAAAAAAAAAAAAAAAAAAAAAAAAA"); !errors.Is(err, install.ErrTransactionConflict) {
		test.Fatalf("stale ReadResource() error = %v, want ErrTransactionConflict", err)
	}
	if err := installer.Close(); err != nil {
		test.Fatal(err)
	}
	if _, err := read(record.TransactionID); !errors.Is(err, ErrUnavailable) {
		test.Fatalf("closed ReadResource() error = %v, want ErrUnavailable", err)
	}
}
