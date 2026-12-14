package installflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

func TestInstallerLoadInstalledThumbnail(test *testing.T) {
	installer, dataDir, record := newEnabledInstaller(test)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 512, 256))); err != nil {
		test.Fatal(err)
	}
	path := filepath.Join(dataDir, storeDirname, filepath.FromSlash(record.Directory), filepath.FromSlash(record.Manifest.Icon))
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		test.Fatal(err)
	}
	for _, size := range []int{128, 512} {
		load := installer.LoadInstalledThumbnail
		if size == 512 {
			load = installer.LoadInstalledIcon
		}
		uri, err := load(test.Context(), record)
		if err != nil {
			test.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
		if err != nil {
			test.Fatal(err)
		}
		config, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width != size || config.Height != size/2 {
			test.Fatalf("期望宽度 %d，图标配置 %v，错误 %v", size, config, err)
		}
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if uri, err := installer.LoadInstalledThumbnail(ctx, record); uri != "" || !errors.Is(err, context.Canceled) {
		test.Fatalf("取消后仍返回缩略图或错误不符，长度 %d，错误 %v", len(uri), err)
	}
	record.Enabled = false
	if uri, err := installer.LoadInstalledThumbnail(test.Context(), record); uri != "" || !errors.Is(err, install.ErrTransactionConflict) {
		test.Fatalf("不匹配记录应被拒绝，长度 %d，错误 %v", len(uri), err)
	}
}

// TestInstallerLoadInstalledIconAllowsDisabledAndRejectsStaleRecords 走真实 Store，图标不改变运行许可。
func TestInstallerLoadInstalledIconAllowsDisabledAndRejectsStaleRecords(t *testing.T) {
	installer, dataDir, record := newEnabledInstaller(t)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	version := filepath.Join(dataDir, storeDirname, filepath.FromSlash(record.Directory))
	iconPath := filepath.Join(version, filepath.FromSlash(record.Manifest.Icon))
	if err := os.WriteFile(iconPath, encoded.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	before := installer.Snapshot()
	uri, err := installer.LoadInstalledIcon(t.Context(), record)
	if err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("已启用记录的图标读取失败：URI 长度 %d，%v", len(uri), err)
	}
	if !reflect.DeepEqual(before, installer.Snapshot()) {
		t.Fatal("静态图标读取改变了安装工作流状态")
	}

	revision := installer.Snapshot().Revision
	if err := installer.SetEnabled(record, false); err != nil {
		t.Fatal(err)
	}
	disabled := record.Clone()
	disabled.Enabled = false
	waitForState(t, installer, "图标读取前确认禁用", func(state State) bool {
		return state.Revision > revision && state.Phase == Idle && state.EnabledResult != nil
	})
	// 不检查入口或放宽能力；已打开 Store 后损坏入口也可展示静态图标。
	if err := os.WriteFile(filepath.Join(version, record.Manifest.Entry), []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	uri, err = installer.LoadInstalledIcon(t.Context(), disabled)
	if err != nil || !strings.HasPrefix(uri, "data:image/png;base64,") {
		t.Fatalf("禁用记录的图标读取失败：URI 长度 %d，%v", len(uri), err)
	}
	if _, err := installer.ReadBundle(t.Context(), disabled.Manifest.ID, disabled.TransactionID, install.BundlePolicy{
		ManifestBytes: 1 << 16, BundleBytes: 1 << 20, Host: testPolicy().Host,
	}); !errors.Is(err, install.ErrPluginDisabled) {
		t.Fatalf("展示图标放宽了入口权限：%v", err)
	}

	stale := disabled.Clone()
	stale.TransactionID = strings.Repeat("C", 26)
	stale.Directory, err = catalog.VersionDirectory(stale.Manifest.ID, stale.Manifest.Version, stale.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	if uri, err := installer.LoadInstalledIcon(t.Context(), stale); uri != "" || !errors.Is(err, install.ErrTransactionConflict) {
		t.Fatalf("旧事务读取 = %q, %v；期望空 URI 与事务冲突", uri, err)
	}
	if err := os.WriteFile(iconPath, []byte("broken PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	if uri, err := installer.LoadInstalledIcon(t.Context(), disabled); uri != "" || err == nil {
		t.Fatal("损坏图标没有返回可回退的错误")
	}
	if err := installer.Close(); err != nil {
		t.Fatal(err)
	}
	if uri, err := installer.LoadInstalledIcon(t.Context(), disabled); uri != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatal("关闭后图标读取重新打开了 Store")
	}
}

func TestInstallerLoadInstalledIconDoesNotOpenStore(t *testing.T) {
	opened := 0
	installer, _ := newTestInstaller(t, t.Context(), t.TempDir(), Options{
		OpenStore: func(context.Context, string) (*install.Store, error) {
			opened++
			return nil, errors.New("图标读取不得调用 OpenStore")
		},
	})
	if uri, err := installer.LoadInstalledIcon(t.Context(), catalog.Record{}); uri != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("尚未刷新读取 = %q, %v", uri, err)
	}
	if opened != 0 {
		t.Fatal("图标回调隐式打开了安装根")
	}
}

func TestInstallerLoadInstalledIconUnavailableAndPreCanceled(t *testing.T) {
	installer, _ := newTestInstaller(t, t.Context(), t.TempDir(), Options{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if uri, err := installer.LoadInstalledIcon(ctx, catalog.Record{}); uri != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("预取消读取 = %q, %v", uri, err)
	}
	if uri, err := installer.LoadInstalledIcon(t.Context(), catalog.Record{}); uri != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("未配置读取 = %q, %v", uri, err)
	}
	var absent *Installer
	if uri, err := absent.LoadInstalledIcon(t.Context(), catalog.Record{}); uri != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("空安装器读取 = %q, %v", uri, err)
	}
}

func TestInstallerLoadInstalledIconRecoveryAndCanceledOwner(t *testing.T) {
	installer, _, record := newEnabledInstaller(t)
	for _, tc := range []struct {
		name     string
		blocked  bool
		recovery bool
	}{
		{name: "blocked", blocked: true},
		{name: "recovery", recovery: true},
	} {
		installer.mu.Lock()
		installer.blocked, installer.state.RecoveryRequired = tc.blocked, tc.recovery
		installer.mu.Unlock()
		if uri, err := installer.LoadInstalledIcon(t.Context(), record); uri != "" || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s 读取 = %q, %v", tc.name, uri, err)
		}
	}
	installer.mu.Lock()
	installer.blocked, installer.state.RecoveryRequired = false, false
	installer.mu.Unlock()
	installer.cancel()
	if uri, err := installer.LoadInstalledIcon(t.Context(), record); uri != "" || err == nil {
		t.Fatal("宿主取消后仍返回图标")
	}
}
