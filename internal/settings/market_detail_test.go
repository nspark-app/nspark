package settings

import (
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

func TestMarketCapabilityChanges(t *testing.T) {
	current := &catalog.Record{Manifest: manifest.Manifest{Capabilities: []string{"network", " clipboard.read", "network"}}}
	cases := []struct {
		name        string
		record      *catalog.Record
		permissions []string
		wantAdded   []string
		wantRemoved []string
		wantSame    []string
	}{
		{name: "首次安装", permissions: []string{"network", "clipboard.read"}, wantAdded: []string{"clipboard.read", "network"}},
		{name: "无变化", record: current, permissions: []string{"clipboard.read", "network"}, wantSame: []string{"clipboard.read", "network"}},
		{name: "新增普通权限", record: current, permissions: []string{"clipboard.read", "network", "plugin.storage"}, wantAdded: []string{"plugin.storage"}, wantSame: []string{"clipboard.read", "network"}},
		{name: "新增敏感权限", record: current, permissions: []string{"clipboard.read", "network", "filesystem.write"}, wantAdded: []string{"filesystem.write"}, wantSame: []string{"clipboard.read", "network"}},
		{name: "权限减少", record: current, permissions: []string{"clipboard.read"}, wantRemoved: []string{"network"}, wantSame: []string{"clipboard.read"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := marketCapabilityChanges(tc.record, market.Entry{Permissions: tc.permissions})
			if !slices.Equal(got.Added, tc.wantAdded) || !slices.Equal(got.Removed, tc.wantRemoved) || !slices.Equal(got.Unchanged, tc.wantSame) {
				t.Fatalf("marketCapabilityChanges() = %+v", got)
			}
		})
	}
}

func TestMarketDetailUpdatesShowsInstalledVersionAndPermissionChanges(t *testing.T) {
	state := installflow.State{Records: []catalog.Record{{Manifest: manifest.Manifest{
		ID: "dev.example.market", Version: "1.0.0", Capabilities: []string{"clipboard.read"},
	}}}}
	entry := market.Entry{ID: "dev.example.market", Version: "2.0.0", Permissions: []string{"clipboard.read", "filesystem.write"}, UpdatedAt: "2026-12-14T10:00:00Z"}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return marketDetailUpdates(state, entry, settingsColorsFor(false))
	}, testDesktopEnvironment())

	if got := app.Find("id:plugin-market-detail-installed-version").Text; got != "1.0.0" {
		t.Fatalf("已安装版本 = %q", got)
	}
	if got := app.Find("id:plugin-market-detail-update-version").Text; got != "市场版本 v2.0.0" {
		t.Fatalf("市场版本 = %q", got)
	}
	if got := app.Find("id:plugin-market-detail-added-permissions").Text; got != "写入文件" {
		t.Fatalf("新增权限 = %q", got)
	}
	if notice := app.Find("id:plugin-market-detail-reauthorize-notice").Text; !strings.Contains(notice, "更新确认") || !strings.Contains(notice, "敏感权限") {
		t.Fatalf("重新授权提示 = %q", notice)
	}
}

func TestMarketDetailUpdatesFirstInstallAndNoAddedPermission(t *testing.T) {
	cases := []struct {
		name   string
		state  installflow.State
		entry  market.Entry
		want   string
		forbid string
	}{
		{name: "首次安装", entry: market.Entry{ID: "dev.example.market", Version: "1.0.0", Permissions: []string{"clipboard.read"}}, want: "首次安装，当前没有已安装版本。", forbid: "新增权限"},
		{name: "无新增权限", state: installflow.State{Records: []catalog.Record{{Manifest: manifest.Manifest{ID: "dev.example.market", Version: "1.0.0", Capabilities: []string{"clipboard.read"}}}}}, entry: market.Entry{ID: "dev.example.market", Version: "1.1.0", Permissions: []string{"clipboard.read"}}, want: "未发现新增权限", forbid: "新增权限："},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
				return marketDetailUpdates(tc.state, tc.entry, settingsColorsFor(false))
			}, testDesktopEnvironment())
			visible := strings.Join(app.Texts(), "\n")
			if !strings.Contains(visible, tc.want) || strings.Contains(visible, tc.forbid) {
				t.Fatalf("市场更新详情 = %q", visible)
			}
		})
	}
}

func TestMarketDetailUpdatesShowsUnsupportedPlatformPermissions(t *testing.T) {
	entry := market.Entry{ID: "dev.example.market", Version: "2.0.0", Platforms: []string{"macos"}, Permissions: []string{"network"}}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return marketDetailUpdates(installflow.State{}, entry, settingsColorsFor(false))
	}, testDesktopEnvironment())

	if !app.Exists("id:plugin-market-detail-requested-permissions") || app.Find("id:plugin-market-detail-requested-permissions").Text != "访问网络" {
		t.Fatal("不支持当前平台的目录条目仍应如实展示目录权限，安装按钮由上层禁用")
	}
}

func TestMarketDetailUpdatesFollowsInstallStatus(test *testing.T) {
	harness := startMarketTest(test)
	entry := marketTestEntry()
	entry.Permissions = []string{"network", "plugin.storage"}
	installed := catalog.Record{Manifest: manifest.Manifest{ID: entry.ID, Version: "1.0.0", Capabilities: []string{"network"}}}
	harness.app.Post(func() {
		harness.pluginState.Set(&installflow.State{Phase: installflow.Idle, Records: []catalog.Record{installed}})
	})
	harness.openMarket(test)
	harness.publish(test, MarketState{Entries: []market.Entry{entry}})
	harness.surface.Press("id:plugin-market-entry-latest-" + entry.ID)
	harness.surface.Press("id:plugin-market-detail-tab-updates")
	for _, fixture := range []struct {
		version, platform, label, message string
	}{
		{"0.9.0", "windows", "已安装较新版本", "本地版本比市场版本更新"},
		{"1.0.0+build", "windows", "已安装", "已安装相同版本"},
		{"2.0.0", "macos", "暂不支持", "暂不支持 Windows"},
		{"2.0.0", "windows", "更新", ""},
	} {
		entry.Version, entry.Platforms = fixture.version, []string{fixture.platform}
		harness.publish(test, MarketState{Entries: []market.Entry{entry}})
		button := "id:plugin-market-detail-install"
		canUpdate := fixture.message == ""
		if harness.surface.Find(button).Props.Label != fixture.label || harness.surface.Enabled(button) != canUpdate ||
			harness.surface.Exists("id:plugin-market-detail-reauthorize-notice") != canUpdate ||
			harness.surface.Exists("id:plugin-market-detail-added-permissions") != canUpdate {
			test.Fatalf("版本 %s 平台 %s 的权限提示与安装状态不一致", fixture.version, fixture.platform)
		}
		if !canUpdate && !strings.Contains(harness.surface.Find("id:plugin-market-detail-update-state").Text, fixture.message) {
			test.Fatalf("缺少状态说明 %q", fixture.message)
		}
	}
	if strings.Contains(harness.surface.Find("id:plugin-market-detail-reauthorize-notice").Text, "敏感权限") {
		test.Fatal("基础能力被误报为敏感权限")
	}
	harness.surface.Press("id:plugin-market-detail-tab-details")
	if harness.surface.Exists("id:plugin-market-detail-reauthorize-notice") {
		test.Fatal("切回详情后仍显示更新提示")
	}
}
