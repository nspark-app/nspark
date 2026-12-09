package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// listTestMarketIcon 自产蓝色小图标，只供原生 PNG 显示验证，不复制参考品牌。
func listTestMarketIcon(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 40))
	for y := range 40 {
		for x := range 40 {
			shade := color.RGBA{R: 20, G: 124, B: 230, A: 255}
			if x > 10 && x < 30 && y > 10 && y < 30 {
				shade = color.RGBA{R: 240, G: 248, B: 255, A: 255}
			}
			img.SetRGBA(x, y, shade)
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())
}

// TestSettingsMarketNavigationAndSearch 使用生产设置外壳与本地自制目录，
// 覆盖独立菜单、页内搜索/返回、安装预览及跨窗口输入保持；不请求真实市场网络。
func TestSettingsMarketNavigationAndSearch(t *testing.T) {
	entries := make([]market.Entry, 0, 4)
	for i, value := range []struct {
		name, category, summary string
	}{
		{name: "时间助手", category: "效率工具", summary: "管理计时与工作提醒"},
		{name: "JSON 格式化", category: "开发工具", summary: "格式化并检查 JSON 文本"},
		{name: "色彩助手", category: "图像媒体", summary: "整理常用配色"},
		{name: "文本片段", category: "文本处理", summary: "快速整理与复用文本"},
	} {
		entries = append(entries, market.Entry{
			ID: fmt.Sprintf("dev.fixture.market%d", i), Name: value.name, Category: value.category,
			Description: value.summary, Version: "2.0.0", Platforms: []string{"windows"},
			UpdatedAt: "2026-12-10T09:00:00Z", IconURL: "https://icons.invalid/fixture.png",
		})
	}
	// 测试自产 PNG，避免截图和 Resource 触发真实外网或用户安装目录读取。
	icon := listTestMarketIcon(t)
	installed := pluginSearchRecord(t, entries[0].ID, true)
	installed.Manifest.Name, installed.Manifest.Category = entries[0].Name, entries[0].Category
	installed.Manifest.Description = entries[0].Description
	installed.Manifest.Icon = "assets/icon.png"
	var state *core.Signal[*installflow.State]
	var refreshes int
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		host.settings.Section = core.NewSignal(cx, settingsview.SectionMarket)
		state = core.NewSignal(cx, &installflow.State{Phase: installflow.Idle, Records: []catalog.Record{installed}})
		host.settings.Plugins.State = func() installflow.State { return state.Get().Clone() }
		host.settings.Plugins.Import = func(*core.Scope, func()) {}
		host.settings.Plugins.LoadIcon = func(context.Context, catalog.Record, core.ResourceInfo) (string, error) { return icon, nil }
		host.settings.Plugins.Cancel = func() {
			state.Set(&installflow.State{Phase: installflow.Idle, Records: []catalog.Record{installed}})
		}
		host.settings.Market.State = func() settingsview.MarketState {
			return settingsview.MarketState{Entries: entries, FetchedAt: "2026-12-10T09:00:00Z"}
		}
		host.settings.Market.Refresh = func() { refreshes++ }
		host.settings.Market.LoadIcon = func(context.Context, string, core.ResourceInfo) (string, error) { return icon, nil }
		host.settings.Market.Install = func(entry market.Entry) {
			preview := install.Preview{Manifest: installed.Manifest, Source: catalog.Source{Kind: catalog.SourceLocal, Name: "fixture.nspp"}}
			preview.Manifest.ID, preview.Manifest.Name, preview.Manifest.Version = entry.ID, entry.Name, entry.Version
			state.Set(&installflow.State{Phase: installflow.Previewing, Preview: &preview, Records: []catalog.Record{installed}})
		}
		host.settings.About.Version = func() string { return Version }
		host.settings.About.Icon = host.brand
	})
	panel := windowSurfaces(h.app)[0]
	panel.Press("id:launcher-brand")
	panel.WaitFor("id:plugin-market", time.Second)
	panel.WaitFor("id:plugin-market-icon-explore-"+entries[0].ID, time.Second)
	if !panel.Exists("id:app-settings-nav-market") || !panel.Exists("id:app-settings-nav-plugins") {
		t.Fatal("插件市场与已安装插件应是平级菜单")
	}
	if nsgotest.Target() != "" {
		panel.Screenshot("market/embedded-home")
		// Scroll 使用原生滚轮；ScrollTo 只报告模型偏移，不能用于原生验收。
		panel.Scroll("id:app-settings-content", 240)
		panel.Screenshot("market/discover")
		panel.Scroll("id:app-settings-content", 240)
		panel.Screenshot("market/latest")
		panel.Scroll("id:app-settings-content", -2000)
	}
	panel.Type("id:settings-title-search", "json")
	panel.WaitFor("id:plugin-market-entry-category-"+entries[1].ID, time.Second)
	if panel.Exists("id:plugin-market-entry-category-" + entries[0].ID) {
		t.Fatal("标题栏市场搜索没有筛选目录")
	}
	if nsgotest.Target() != "" {
		panel.Screenshot("market/embedded-search")
	}
	panel.Key("Escape")
	panel.WaitFor("id:plugin-market-categories", time.Second)
	panel.Press("id:plugin-market-category-效率工具")
	panel.Type("id:settings-title-search", "时间")
	// 即使 Query 的发布帧尚未到达，Esc 也必须先清空实际输入，而不是退出分类。
	panel.Key("Escape")
	if panel.Find("id:settings-title-search").Text != "" || !panel.Exists("id:plugin-market-entry-category-"+entries[0].ID) {
		t.Fatal("Esc 应先清查询，保留当前市场分类")
	}
	panel.Key("Escape")
	panel.WaitFor("id:plugin-market-categories", time.Second)
	panel.Type("id:settings-title-search", "json")
	panel.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitFor("id:settings-title-search", time.Second)
	if window.Find("id:settings-title-search").Text != "json" || !window.Exists("id:plugin-market-entry-category-"+entries[1].ID) {
		t.Fatal("市场分离后查询与结果丢失")
	}
	if nsgotest.Target() != "" {
		window.Screenshot("market/detached-search")
	}
	window.Press("id:plugin-market-category-clear")
	window.Press("id:app-settings-nav-plugins")
	window.WaitFor("id:plugin-record-"+installed.Manifest.ID, time.Second)
	window.WaitFor("id:plugin-record-icon-"+installed.Manifest.ID, time.Second)
	if nsgotest.Target() != "" {
		window.Screenshot("market/installed-updates")
	}
	window.Press("id:plugin-import-more")
	if window.Exists("id:plugin-market-open") {
		t.Fatal("更多菜单不应残留市场子页面入口")
	}
	window.Key("Escape")
	window.Press("id:app-settings-nav-market")
	window.WaitFor("id:plugin-market-categories", time.Second)
	if refreshes != 1 {
		t.Fatalf("显式市场导航刷新次数 = %d，期望 1", refreshes)
	}
	window.Press("id:plugin-market-category-开发工具")
	window.Press("id:plugin-market-install-category-" + entries[1].ID)
	window.WaitFor("id:plugin-preview", time.Second)
	if window.Exists("id:settings-title-search") {
		t.Fatal("安装预览不应显示无作用的列表搜索")
	}
	window.Press("id:app-settings-nav-about")
	window.WaitFor("id:app-settings-about", time.Second)
	if window.Exists("id:settings-title-search") {
		t.Fatal("关于页不应显示标题栏搜索")
	}
	if nsgotest.Target() != "" {
		window.Screenshot("market/about")
	}
	if !window.Close() || h.app.Quits != 0 {
		t.Fatal("关闭独立设置错误退出了宿主")
	}
}
