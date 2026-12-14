package settings

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// marketTestHarness 用静态快照验证市场页展示与动作提交，不访问网络或磁盘。
type marketTestHarness struct {
	app         *nsgotest.App
	surface     *nsgotest.Surface
	pluginState *core.Signal[*installflow.State]
	marketState *core.Signal[*MarketState]
	section     *core.Signal[string]
	refresh     chan struct{}
	installs    chan market.Entry
	openedURLs  chan string
}

func startMarketTest(t *testing.T) *marketTestHarness {
	t.Helper()
	h := &marketTestHarness{
		refresh:    make(chan struct{}, 4),
		installs:   make(chan market.Entry, 4),
		openedURLs: make(chan string, 4),
	}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.pluginState = core.NewSignal(cx, &installflow.State{Phase: installflow.Idle})
		h.marketState = core.NewSignal(cx, &MarketState{})
		h.section = core.NewSignal(cx, SectionPlugins)
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: h.section,
			Plugins: InstallViewOptions{
				// 市场通过独立侧栏入口打开；这里仅保留可发现的本地导入桩。
				Import: func(*core.Scope, func()) {},
				State:  func() installflow.State { return h.pluginState.Get().Clone() },
			},
			Market: MarketViewOptions{
				State:   func() MarketState { return h.marketState.Get().Clone() },
				Refresh: func() { h.refresh <- struct{}{} },
				Install: func(entry market.Entry) { h.installs <- entry },
				OpenURL: func(url string) { h.openedURLs <- url },
			},
		}))
	}, testDesktopEnvironment())
	h.surface = settingsTestSurface(t, h.app)

	return h
}

func (h *marketTestHarness) openMarket(t *testing.T) {
	t.Helper()
	h.surface.Press("id:app-settings-nav-market")
	h.surface.WaitFor("id:plugin-market", time.Second)
}

func (h *marketTestHarness) publish(t *testing.T, state MarketState) {
	t.Helper()
	h.app.Post(func() { h.marketState.Set(&state) })
	h.app.Settle()
}

func marketTestEntry() market.Entry {
	return market.Entry{
		ID:          "dev.example.nspark-playground",
		Source:      market.SourceOfficial,
		Name:        "NSpark 插件测试台",
		Description: "用于验证市场列表",
		Category:    "效率工具",
		Repository:  "nspark-app/plugins",
		Release:     market.Release{Tag: "v0.1.3", Asset: "nspark-plugin-example.nspp"},
		Version:     "0.1.3",
		Platforms:   []string{"windows"},
		Permissions: []string{"clipboard.read"},
		UpdatedAt:   "2026-12-09T12:01:31Z",
	}
}

// TestPluginMarketListAndInstall 验证市场页展示来源、缓存时间、能力摘要并提交所选条目。
func TestPluginMarketBannerShowsEntryAndCanRotate(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	first := marketTestEntry()
	second := marketTestEntry()
	second.ID = "dev.example.second"
	second.Name = "第二款插件"
	h.publish(t, MarketState{Entries: []market.Entry{first, second}})
	initial := h.surface.Find("id:plugin-market-banner").Props.Label
	h.surface.Press("id:plugin-market-banner-next")
	rotated := h.surface.Find("id:plugin-market-banner").Props.Label
	if initial == rotated || !strings.Contains(rotated, "第二款插件") {
		t.Fatalf("banner rotation: before=%q after=%q", initial, rotated)
	}
	h.surface.Press("id:plugin-market-banner")
	h.surface.WaitFor("id:plugin-market-detail", time.Second)
}

func TestPluginMarketBannerRotatesAutomatically(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	first := marketTestEntry()
	second := marketTestEntry()
	second.ID = "dev.example.automatic-banner"
	second.Name = "自动轮播插件"
	h.publish(t, MarketState{Entries: []market.Entry{first, second}})
	if !strings.Contains(h.surface.Find("id:plugin-market-banner").Props.Label, first.Name) {
		t.Fatalf("initial banner = %+v", h.surface.Find("id:plugin-market-banner").Props)
	}
	h.app.Advance(6 * time.Second)
	h.surface.WaitUntil(time.Second, func() bool {
		return strings.Contains(h.surface.Find("id:plugin-market-banner").Props.Label, second.Name)
	})
	h.surface.Press("id:app-settings-nav-plugins")
	h.surface.WaitFor("id:plugin-list", time.Second)
	h.app.Advance(12 * time.Second)
	h.surface.Find("id:plugin-list")
}

func TestPluginMarketShowsThirdPartyCacheFreshness(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	entry := marketTestEntry()
	entry.Source = market.SourceThirdParty
	h.publish(t, MarketState{Entries: []market.Entry{entry}, ThirdPartyFetchedAt: "2026-12-09T12:00:00Z", ThirdPartyCached: true})
	if timestamp := h.surface.Find("id:plugin-market-timestamp").Text; !strings.Contains(timestamp, "第三方发现于") || !strings.Contains(timestamp, "可能不是最新") {
		t.Fatalf("third-party timestamp = %q", timestamp)
	}
}

func TestPluginMarketEntryOpensDetailAndReturnsToList(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	entry := marketTestEntry()
	h.publish(t, MarketState{Entries: []market.Entry{entry}, FetchedAt: "2026-12-09T12:00:00Z"})
	card := h.surface.Find("id:plugin-market-entry-latest-" + entry.ID)
	if !strings.Contains(card.Props.Label, entry.Name) || !strings.Contains(card.Props.Hint, entry.Version) {
		t.Fatalf("市场卡片缺少可访问名称或版本说明：%+v", card.Props)
	}
	h.surface.Press("id:plugin-market-entry-latest-" + entry.ID)
	h.surface.WaitFor("id:plugin-market-detail", time.Second)
	visible := strings.Join(h.surface.Texts(), "\n")
	for _, want := range []string{entry.Name, "官方目录", entry.Release.Asset, "插件 ID", "声明能力"} {
		if !strings.Contains(visible, want) {
			t.Fatalf("market detail missing %q: %q", want, visible)
		}
	}
	h.surface.Press("id:plugin-market-detail-repository-link")
	select {
	case got := <-h.openedURLs:
		if got != "https://github.com/"+entry.Repository {
			t.Fatalf("仓库链接 = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("仓库链接没有打开")
	}
	h.surface.Press("id:plugin-market-detail-tab-updates")
	h.surface.Find("id:plugin-market-detail-updates")
	h.surface.Press("id:plugin-market-detail-back")
	h.surface.WaitFor("id:plugin-market-grid-latest", time.Second)
}

func TestPluginMarketListDistinguishesThirdPartySource(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	entry := marketTestEntry()
	entry.ID = "dev.example.third-party"
	entry.Repository = "community/example"
	entry.Source = market.SourceThirdParty
	h.publish(t, MarketState{Entries: []market.Entry{entry}, FetchedAt: "2026-12-09T12:00:00Z"})
	if got := h.surface.Find("id:plugin-market-source-latest-" + entry.ID).Text; !strings.Contains(got, "第三方") || !strings.Contains(got, "未验证") {
		t.Fatalf("third-party source label = %q", got)
	}
}

func TestPluginMarketDetailScopesDownloadFailure(test *testing.T) {
	harness := startMarketTest(test)
	harness.openMarket(test)
	first, second := marketTestEntry(), marketTestEntry()
	second.ID = "dev.example.another"
	const message = "下载请求已达频率上限"
	harness.publish(test, MarketState{Entries: []market.Entry{first, second}, DownloadErrorID: first.ID, DownloadError: message})
	for _, entry := range []market.Entry{first, second} {
		if !harness.surface.Exists("text:" + message) {
			test.Fatal("市场列表未展示下载错误")
		}
		harness.surface.Press("id:plugin-market-entry-latest-" + entry.ID)
		if harness.surface.Exists("text:"+message) != (entry.ID == first.ID) {
			test.Fatalf("下载错误未按插件区分：%s", entry.ID)
		}
		harness.surface.Press("id:plugin-market-detail-back")
	}
}

func TestPluginMarketUnknownSourceIsUnverified(test *testing.T) {
	harness := startMarketTest(test)
	harness.openMarket(test)
	entry := marketTestEntry()
	entry.Source = ""
	harness.publish(test, MarketState{Entries: []market.Entry{entry}})
	check := func() {
		test.Helper()
		visible := strings.Join(harness.surface.Texts(), "\n")
		if strings.Contains(visible, "官方") || !strings.Contains(visible, "第三方 · 未验证") {
			test.Fatalf("缺少来源的条目未标记为未验证：%q", visible)
		}
	}
	check()
	harness.surface.Press("id:plugin-market-banner")
	harness.surface.WaitFor("id:plugin-market-detail", time.Second)
	check()
}

func TestPluginMarketListAndInstall(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	select {
	case <-h.refresh:
	default:
		t.Fatal("打开市场页未请求刷新目录")
	}
	entry := marketTestEntry()
	h.publish(t, MarketState{
		Entries:   []market.Entry{entry},
		FetchedAt: "2026-12-09T12:00:00Z",
		Cached:    true,
	})
	if !h.surface.Exists("id:plugin-market-entry-latest-" + entry.ID) {
		t.Fatal("市场页缺少目录条目")
	}
	visible := strings.Join(h.surface.Texts(), "\n")
	for _, want := range []string{"官方", "v0.1.3", "来自缓存"} {
		if !strings.Contains(visible, want) {
			t.Fatalf("市场页缺少 %q；可见文本：%q", want, visible)
		}
	}
	if !h.surface.Enabled("id:plugin-market-install-latest-" + entry.ID) {
		t.Fatal("空闲状态下的安装按钮不可用")
	}
	if hint := h.surface.Find("id:plugin-market-install-latest-" + entry.ID).Props.Hint; hint != "能力：clipboard.read" {
		t.Fatalf("安装动作缺少能力说明：%q", hint)
	}
	h.surface.Press("id:plugin-market-install-latest-" + entry.ID)
	select {
	case got := <-h.installs:
		if got.ID != entry.ID || got.Version != entry.Version {
			t.Fatalf("安装请求 = %+v，期望 %+v", got, entry)
		}
	case <-time.After(time.Second):
		t.Fatal("市场页未提交安装请求")
	}

	h.surface.Press("id:app-settings-nav-plugins")
	h.surface.WaitFor("id:plugin-list", time.Second)
	if h.surface.Exists("id:plugin-market") {
		t.Fatal("返回插件列表后市场页仍存在")
	}
}

// TestPluginMarketInstalledAndErrors 验证同版条目不可重复安装，错误使用固定文案。
func TestPluginMarketInstalledAndErrors(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	entry := marketTestEntry()
	h.publish(t, MarketState{Entries: []market.Entry{entry}, FetchedAt: "2026-12-09T12:00:00Z"})

	record := catalog.Record{Manifest: manifest.Manifest{ID: entry.ID, Name: entry.Name, Version: entry.Version}}
	h.app.Post(func() {
		h.pluginState.Set(&installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
	})
	h.app.Settle()
	if h.surface.Enabled("id:plugin-market-install-latest-" + entry.ID) {
		t.Fatal("已安装同版条目仍可重复安装")
	}
	if label := h.surface.Find("id:plugin-market-install-latest-" + entry.ID).Props.Label; !strings.Contains(label, "已安装") {
		t.Fatalf("已安装条目的动作标签 = %q", label)
	}

	h.publish(t, MarketState{
		Entries:   []market.Entry{entry},
		FetchedAt: "2026-12-09T12:00:00Z",
		Cached:    true,
		Error:     "无法连接插件目录，已显示上次缓存",
	})
	if !h.surface.Exists("text:/无法连接插件目录，已显示上次缓存/") {
		t.Fatal("市场页缺少离线缓存提示")
	}
	if !h.surface.Exists("text:/来自缓存，可能不是最新/") {
		t.Fatal("市场页缺少缓存时间说明")
	}
}

// TestPluginMarketUpdateCount 验证只有已安装且市场版本更高时计入可更新数量。
func TestPluginMarketUpdateCount(t *testing.T) {
	installed := func(id, version string) catalog.Record {
		return catalog.Record{Manifest: manifest.Manifest{ID: id, Version: version}}
	}
	entry := func(id, version string) market.Entry {
		return market.Entry{ID: id, Version: version}
	}
	for _, tc := range []struct {
		name    string
		records []catalog.Record
		entries []market.Entry
		want    int
	}{
		{name: "无安装记录", entries: []market.Entry{entry("a.b", "1.0.0")}},
		{name: "同版", records: []catalog.Record{installed("a.b", "1.0.0")}, entries: []market.Entry{entry("a.b", "1.0.0")}},
		{name: "市场更高", records: []catalog.Record{installed("a.b", "1.0.0")}, entries: []market.Entry{entry("a.b", "1.0.1")}, want: 1},
		{name: "不支持 Windows", records: []catalog.Record{installed("a.b", "1.0.0")},
			entries: []market.Entry{{ID: "a.b", Version: "2.0.0", Platforms: []string{"macos"}}}},
		{name: "多平台支持 Windows", records: []catalog.Record{installed("a.b", "1.0.0")},
			entries: []market.Entry{{ID: "a.b", Version: "2.0.0", Platforms: []string{"macos", "windows"}}}, want: 1},
		{name: "本地更高", records: []catalog.Record{installed("a.b", "2.0.0")}, entries: []market.Entry{entry("a.b", "1.0.0")}},
		{name: "多个插件", records: []catalog.Record{installed("a.b", "1.0.0"), installed("c.d", "1.0.0")},
			entries: []market.Entry{entry("a.b", "1.1.0"), entry("c.d", "1.0.0"), entry("e.f", "9.0.0")}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pluginMarketUpdateCount(tc.records, tc.entries); got != tc.want {
				t.Fatalf("pluginMarketUpdateCount() = %d，期望 %d", got, tc.want)
			}
		})
	}
}

// TestPluginMarketUpdatesBanner 验证有可用更新时列表上方提示并进入市场页。
func TestPluginMarketUpdatesBanner(t *testing.T) {
	h := startMarketTest(t)
	entry := marketTestEntry()
	entry.Version = "0.2.0"
	h.publish(t, MarketState{Entries: []market.Entry{entry}, FetchedAt: "2026-12-09T12:00:00Z"})
	record := catalog.Record{Manifest: manifest.Manifest{ID: entry.ID, Name: entry.Name, Version: "0.1.0"}}
	h.app.Post(func() {
		h.pluginState.Set(&installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
	})
	h.app.Settle()
	if !h.surface.Exists("id:plugin-market-updates") {
		t.Fatal("缺少可更新提示")
	}
	if visible := strings.Join(h.surface.Texts(), "\n"); !strings.Contains(visible, "发现 1 个插件可更新") {
		t.Fatalf("可更新提示文案 = %q", visible)
	}
	h.surface.Press("id:plugin-market-updates-open")
	h.surface.WaitFor("id:plugin-market", time.Second)
	select {
	case <-h.refresh:
	default:
		t.Fatal("从更新提示进入市场页未刷新目录")
	}
}

// TestPluginSettingsUpdateFilterAndShortcut 验证已安装列表的更新筛选与快捷更新。
func TestPluginSettingsUpdateFilterAndShortcut(t *testing.T) {
	h := startMarketTest(t)
	entry := marketTestEntry()
	entry.Version = "0.2.0"
	h.publish(t, MarketState{Entries: []market.Entry{entry}, FetchedAt: "2026-12-09T12:00:00Z"})
	record := catalog.Record{
		Manifest: manifest.Manifest{ID: entry.ID, Name: entry.Name, Version: "0.1.0"},
		Enabled:  true,
	}
	h.app.Post(func() {
		h.pluginState.Set(&installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
	})
	h.app.Settle()

	if !h.surface.Exists("id:plugin-record-update-dot-" + entry.ID) {
		t.Fatal("可更新插件缺少红点")
	}
	if !h.surface.Exists("id:plugin-record-update-" + entry.ID) {
		t.Fatal("可更新插件缺少快捷更新入口")
	}
	if visible := strings.Join(h.surface.Texts(), "\n"); !strings.Contains(visible, "更新 1") {
		t.Fatalf("更新筛选缺少数量：%q", visible)
	}
	h.surface.Press("id:plugin-filter-updates")
	h.surface.WaitFor("id:plugin-record-"+entry.ID, time.Second)
	if h.surface.Exists("id:plugin-detail") {
		t.Fatal("切换更新筛选不应打开插件详情")
	}
	h.surface.Press("id:plugin-record-update-" + entry.ID)
	select {
	case got := <-h.installs:
		if got.ID != entry.ID || got.Version != entry.Version {
			t.Fatalf("快捷更新请求 = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("快捷更新未提交安装请求")
	}
}

// TestPluginMarketCategoryFilter 验证分类卡片筛选与返回全部。
func TestPluginMarketCategoryFilter(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	entry := marketTestEntry()
	uncategorized := market.Entry{ID: "dev.example.uncategorized", Name: "未分类插件", Repository: "community/uncategorized", Release: market.Release{Tag: "v1.0.0", Asset: "uncategorized.nspp"}, Version: "1.0.0", UpdatedAt: "2026-12-09T12:00:00Z"}
	h.publish(t, MarketState{Entries: []market.Entry{entry, uncategorized}, FetchedAt: "2026-12-09T12:00:00Z"})
	if !h.surface.Exists("id:plugin-market-entry-latest-" + entry.ID) {
		t.Fatal("全部分类下缺少最新发布条目")
	}
	if h.surface.Exists("id:plugin-market-category-未分类") {
		t.Fatal("分类首页不应单列未分类")
	}
	if !h.surface.Exists("id:plugin-market-category-其他工具") {
		t.Fatal("未分类条目应合并到其他工具分类")
	}
	h.surface.Press("id:plugin-market-category-其他工具")
	h.surface.WaitFor("id:plugin-market-entry-category-"+uncategorized.ID, time.Second)
	if h.surface.Exists("id:plugin-market-entry-category-" + entry.ID) {
		t.Fatal("其他工具筛选不应包含已分类的效率工具")
	}
	// 其他工具也保留已有本类条目与未分类条目。
	h.surface.Press("id:plugin-market-category-clear")
	h.surface.WaitFor("id:plugin-market-grid-latest", time.Second)
	h.surface.Press("id:plugin-market-category-效率工具")
	h.surface.WaitFor("id:plugin-market-entry-category-"+entry.ID, time.Second)
	if h.surface.Exists("id:plugin-market-entry-latest-" + entry.ID) {
		t.Fatal("分类筛选后仍显示全部分区")
	}
	if !h.surface.Exists("text:/分类：效率工具/") {
		t.Fatal("分类筛选后缺少当前分类标题")
	}
	h.surface.Press("id:plugin-market-category-clear")
	h.surface.WaitFor("id:plugin-market-entry-latest-"+entry.ID, time.Second)
}

// TestPluginMarketRefreshDisabledWhileLoading 验证刷新期间按钮不可重复提交。
func TestPluginMarketRefreshDisabledWhileLoading(t *testing.T) {
	h := startMarketTest(t)
	h.openMarket(t)
	h.publish(t, MarketState{Loading: true})
	if h.surface.Enabled("id:plugin-market-refresh") {
		t.Fatal("加载中仍可重复刷新")
	}
	if !h.surface.Exists("text:/正在加载插件市场/") {
		t.Fatal("加载中缺少进度提示")
	}
}
