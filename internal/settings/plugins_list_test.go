package settings

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// listTestRecord 使用经过现有校验的静态 fixture，不访问安装根。
func listTestRecord(t *testing.T, id, name string) catalog.Record {
	t.Helper()
	record := detailTestRecord(t, true)
	record.Manifest.ID, record.Manifest.Name = id, name
	record.Manifest.Description = "可搜索的静态简介"
	record.Manifest.Category = "效率工具"
	record.Manifest.Icon = "assets/icon.png"
	record.Source.Name = "fixture.nspp"
	var err error
	record.Directory, err = catalog.VersionDirectory(id, record.Manifest.Version, record.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

type pluginListHarness struct {
	app      *nsgotest.App
	surface  *nsgotest.Surface
	plugins  *core.Signal[*installflow.State]
	market   *core.Signal[*MarketState]
	section  *core.Signal[string]
	search   *titlesearch.Search
	installs chan market.Entry
}

// startPluginListTest 使用完整设置正文与注入回调，图标和目录不触发外网。
func startPluginListTest(t *testing.T, records []catalog.Record, load InstallViewOptions) *pluginListHarness {
	t.Helper()
	h := &pluginListHarness{installs: make(chan market.Entry, 8)}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.plugins = core.NewSignal(cx, &installflow.State{Phase: installflow.Idle, Records: records})
		h.market = core.NewSignal(cx, &MarketState{FetchedAt: "2026-12-09T12:00:00Z"})
		h.section = core.NewSignal(cx, SectionPlugins)
		h.search = titlesearch.New(cx)
		load.State = func() installflow.State { return h.plugins.Get().Clone() }
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: h.section, TitleSearch: h.search, Plugins: load,
			Market: MarketViewOptions{
				State: func() MarketState { return h.market.Get().Clone() },
				Install: func(entry market.Entry) {
					h.installs <- entry.Clone()
				},
			},
		}))
	}, testDesktopEnvironment())
	h.surface = settingsTestSurface(t, h.app)
	return h
}

func (h *pluginListHarness) publish(state installflow.State, snapshot MarketState) {
	h.app.Post(func() {
		stateCopy, marketCopy := state.Clone(), snapshot.Clone()
		h.plugins.Set(&stateCopy)
		h.market.Set(&marketCopy)
	})
	h.app.Settle()
}

// pointInRow 将同一 Surface 的绝对 Bounds 转回普通行的局部点击坐标。
func pointInRow(row, target core.Bounds) core.Point {
	return core.Point{
		X: target.Origin.X - row.Origin.X + target.Size.Width/2,
		Y: target.Origin.Y - row.Origin.Y + target.Size.Height/2,
	}
}

func TestPluginSettingsUpdateActionDoesNotOpenDetails(t *testing.T) {
	first := listTestRecord(t, "dev.fixture.first", "第一个插件")
	second := listTestRecord(t, "dev.fixture.second", "第二个插件")
	h := startPluginListTest(t, []catalog.Record{first, second}, InstallViewOptions{})
	entries := []market.Entry{
		{ID: first.Manifest.ID, Name: first.Manifest.Name, Version: "2.0.0", Platforms: []string{"windows"}, Permissions: []string{"clipboard.read"}},
		{ID: second.Manifest.ID, Name: second.Manifest.Name, Version: "3.0.0", Platforms: []string{"windows"}, Permissions: []string{"clipboard.read"}},
	}
	h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{first, second}},
		MarketState{Entries: entries, FetchedAt: "2026-12-09T12:00:00Z"})
	for _, entry := range entries {
		row := h.surface.Find("id:plugin-record-row-" + entry.ID)
		detail := h.surface.Find("id:plugin-record-" + entry.ID)
		update := h.surface.Find("id:plugin-record-update-" + entry.ID)
		if detail.Parent.ID != row.ID || update.Parent.ID != row.ID || row.Events.Has(nsgotest.EventPress) {
			t.Fatal("详情和更新不是普通行中的独立平级点击目标")
		}
		if detail.Bounds().Origin.X+detail.Bounds().Size.Width > update.Bounds().Origin.X {
			t.Fatal("详情与更新的实际命中边界重叠")
		}
		// 由普通行坐标点按，而不是直接调用更新控件的回调。
		h.surface.PressAt("id:plugin-record-row-"+entry.ID, pointInRow(row.Bounds(), update.Bounds()))
		select {
		case got := <-h.installs:
			if !reflect.DeepEqual(got, entry) {
				t.Fatalf("更新请求不是精确目录条目：%+v", got)
			}
			got.Permissions[0] = "changed-by-test"
		default:
			t.Fatal("实际点击没有提交更新")
		}
		if h.surface.Exists("id:plugin-detail") || !h.surface.Exists("id:plugin-list") {
			t.Fatal("点击更新同时进入详情或关闭了列表")
		}
	}
	// 详情按钮仍然有效，且不提交额外更新。
	row := h.surface.Find("id:plugin-record-row-" + second.Manifest.ID)
	detail := h.surface.Find("id:plugin-record-" + second.Manifest.ID)
	h.surface.PressAt("id:plugin-record-row-"+second.Manifest.ID, pointInRow(row.Bounds(), detail.Bounds()))
	if got := h.surface.Find("id:plugin-detail-name").Text; got != second.Manifest.Name {
		t.Fatalf("实际详情命中打开了错误记录：%q", got)
	}
	if len(h.installs) != 0 {
		t.Fatal("详情动作提交了额外安装请求")
	}
}

// TestPluginSettingsUpdateButtonPermission 在控件仍挂载时验证完整市场许可与即时状态。
func TestPluginSettingsUpdateButtonPermission(t *testing.T) {
	record := listTestRecord(t, "dev.fixture.list", "列表测试")
	entry := market.Entry{ID: record.Manifest.ID, Name: record.Manifest.Name, Version: "2.0.0", Platforms: []string{"windows"}}
	var plugins *core.Signal[*installflow.State]
	var snapshot *core.Signal[*MarketState]
	var selected *core.Signal[*market.Entry]
	requests := make(chan market.Entry, 8)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		plugins = core.NewSignal(cx, &installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
		snapshot = core.NewSignal(cx, &MarketState{})
		selected = core.NewSignal(cx, &entry)
		options := Options{
			Plugins: InstallViewOptions{State: func() installflow.State { return plugins.Get().Clone() }},
			Market: MarketViewOptions{
				State: func() MarketState { return snapshot.Get().Clone() },
				Install: func(value market.Entry) {
					requests <- value.Clone()
					// 宿主同步预留下载状态，第二次点击不可再次提交。
					snapshot.Set(&MarketState{Installing: value.ID})
				},
			},
		}
		return core.Dynamic(func(*core.Scope) core.Node {
			return core.View{
				Style:    core.Style{Width: core.Pt(200), Height: core.Pt(70)},
				Children: []core.Node{pluginSettingsUpdateButton(options, settingsColorsFor(false), selected.Get().Clone(), record.Manifest.Name)},
			}
		})
	}, testDesktopEnvironment())
	cases := []struct {
		name   string
		state  installflow.State
		market MarketState
		entry  market.Entry
		want   bool
	}{
		{name: "idle", state: installflow.State{Phase: installflow.Idle}, want: true},
		{name: "opening", state: installflow.State{Phase: installflow.Opening}},
		{name: "preparing", state: installflow.State{Phase: installflow.Preparing}},
		{name: "committing", state: installflow.State{Phase: installflow.Committing}},
		{name: "changing enabled", state: installflow.State{Phase: installflow.ChangingEnabled}},
		{name: "removing", state: installflow.State{Phase: installflow.Removing}},
		{name: "cleaning", state: installflow.State{Phase: installflow.Cleaning}},
		{name: "preview", state: installflow.State{Phase: installflow.Previewing, Preview: &install.Preview{}}},
		{name: "recovery", state: installflow.State{Phase: installflow.Idle, RecoveryRequired: true}},
		{name: "cleanup failed", state: installflow.State{Phase: installflow.CleanupFailed}},
		{name: "unavailable", state: installflow.State{Phase: installflow.Unavailable}},
		{name: "closed", state: installflow.State{Phase: installflow.Closed}},
		{name: "loading", state: installflow.State{Phase: installflow.Idle}, market: MarketState{Loading: true}},
		{name: "discovering", state: installflow.State{Phase: installflow.Idle}, market: MarketState{ThirdPartyLoading: true}},
		{name: "same installing", state: installflow.State{Phase: installflow.Idle}, market: MarketState{Installing: entry.ID}},
		{name: "other installing", state: installflow.State{Phase: installflow.Idle}, market: MarketState{Installing: "dev.fixture.other"}},
		{name: "same version", state: installflow.State{Phase: installflow.Idle}, entry: market.Entry{ID: record.Manifest.ID, Version: record.Manifest.Version}},
		{name: "older version", state: installflow.State{Phase: installflow.Idle}, entry: market.Entry{ID: record.Manifest.ID, Version: "0.9.0"}},
		{name: "unsupported platform", state: installflow.State{Phase: installflow.Idle}, entry: market.Entry{ID: record.Manifest.ID, Version: "2.0.0", Platforms: []string{"macos"}}},
		{name: "valid cached update", state: installflow.State{Phase: installflow.Idle}, market: MarketState{Cached: true, Error: "离线缓存"}, want: true},
	}
	for _, tc := range cases {
		state := tc.state.Clone()
		state.Records = []catalog.Record{record}
		marketCopy := tc.market.Clone()
		chosen := entry.Clone()
		if tc.entry.ID != "" {
			chosen = tc.entry.Clone()
		}
		app.Post(func() {
			plugins.Set(&state)
			snapshot.Set(&marketCopy)
			selected.Set(&chosen)
		})
		app.Settle()
		button := app.Find("id:plugin-record-update-" + record.Manifest.ID)
		if button.Props.Disabled == tc.want {
			t.Fatalf("%s：禁用状态不符合市场许可", tc.name)
		}
		if tc.want {
			app.Press("id:plugin-record-update-" + record.Manifest.ID)
			if len(requests) == 0 || app.Enabled("id:plugin-record-update-"+record.Manifest.ID) {
				t.Fatalf("%s：更新未同步预留下载或仍能重复下载", tc.name)
			}
			<-requests
			continue
		}
		// 直接报告宿主事件也不能绕过回调内的即时许可检查。
		app.Report(nsgotest.Event{Kind: nsgotest.EventPress, ID: button.ID})
		if len(requests) != 0 {
			t.Fatalf("%s：禁用按钮仍提交了下载", tc.name)
		}
	}
}

func TestPluginSettingsUpdateEmptyStatusIsHonest(t *testing.T) {
	const fetchedAt = "2026-12-09T12:00:00Z"
	record := listTestRecord(t, "dev.fixture.list", "列表测试")
	h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{})
	h.surface.Press("id:plugin-filter-updates")
	for _, tc := range []struct {
		name  string
		state MarketState
		want  string
	}{
		{name: "not checked", want: "尚未检查更新。"},
		{name: "loading", state: MarketState{Loading: true}, want: "正在加载"},
		{name: "failed", state: MarketState{Error: "底层错误不可直接展示"}, want: "加载失败"},
		{name: "cached", state: MarketState{FetchedAt: "2026-12-09T12:00:00Z", Cached: true}, want: "来自缓存"},
		{name: "cached failure", state: MarketState{FetchedAt: "2026-12-09T12:00:00Z", Cached: true, Error: "failed"}, want: "加载失败"},
		{name: "failed after success", state: MarketState{FetchedAt: "2026-12-09T12:00:00Z", Error: "failed"}, want: "加载失败"},
		{name: "discovering", state: MarketState{FetchedAt: fetchedAt, ThirdPartyLoading: true}, want: "正在加载"},
		{name: "discovery failed", state: MarketState{FetchedAt: fetchedAt, ThirdPartyError: "底层错误"}, want: "加载失败"},
		{name: "cached discovery", state: MarketState{FetchedAt: fetchedAt, ThirdPartyCached: true, ThirdPartyFetchedAt: fetchedAt}, want: "来自缓存"},
		{name: "official only", state: MarketState{FetchedAt: fetchedAt}, want: "尚未完成"},
		{name: "community only", state: MarketState{ThirdPartyFetchedAt: fetchedAt}, want: "尚未完成"},
		{name: "fetched", state: MarketState{FetchedAt: fetchedAt, ThirdPartyFetchedAt: fetchedAt}, want: "未发现可用更新"},
	} {
		h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}, tc.state)
		got := h.surface.Find("id:plugin-list-empty").Text
		if !strings.Contains(got, tc.want) || strings.Contains(got, "底层错误") {
			t.Fatalf("%s：空态文案 %q", tc.name, got)
		}
	}
	if got := pluginSettingsEmptyMessage(Options{}, true, false); got != "尚未检查更新。" {
		t.Fatal("市场未接线却声称最新")
	}
	if got := pluginSettingsEmptyMessage(Options{}, true, true); got != "没有匹配的插件。" {
		t.Fatal("搜索为空应报告无匹配，而不是最新")
	}
}

func TestPluginSettingsSearchMatchesDescriptionAndCategory(t *testing.T) {
	first := listTestRecord(t, "dev.fixture.alpha", "Alpha 工具")
	second := listTestRecord(t, "dev.fixture.beta", "另一个工具")
	second.Manifest.Description, second.Manifest.Category = "不同简介", "系统工具"
	h := startPluginListTest(t, []catalog.Record{first, second}, InstallViewOptions{})
	for _, query := range []string{"ALPHA", first.Manifest.ID, "静态简介", "效率工具"} {
		var setErr error
		h.app.Post(func() { setErr = h.search.SetText(query) })
		h.app.Settle()
		if setErr != nil {
			t.Fatal(setErr)
		}
		if !h.surface.Exists("id:plugin-record-"+first.Manifest.ID) || h.surface.Exists("id:plugin-record-"+second.Manifest.ID) {
			t.Fatalf("查询 %q 没有匹配名称/ID/简介/分类", query)
		}
	}
	var setErr error
	h.app.Post(func() { setErr = h.search.SetText("fixture.nspp") })
	h.app.Settle()
	if setErr != nil {
		t.Fatal(setErr)
	}
	if h.surface.Exists("id:plugin-record-"+first.Manifest.ID) || h.surface.Find("id:plugin-list-empty").Text != "没有匹配的插件。" {
		t.Fatal("来源 Hint 被错误纳入可见搜索")
	}
}

func TestPluginSettingsListCompactAndAccessible(t *testing.T) {
	record := listTestRecord(t, "dev.fixture.list", strings.Repeat("很长的名称", 30))
	h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{})
	row := h.surface.Find("id:plugin-record-row-" + record.Manifest.ID)
	if row.Bounds().Size.Height != 70 {
		t.Fatalf("列表行高度 = %v，期望 70 points", row.Bounds().Size.Height)
	}
	for _, prefix := range []string{"name", "version", "publisher", "description"} {
		if got := h.surface.Find("id:plugin-record-" + prefix + "-" + record.Manifest.ID); got.MaxLines != 1 {
			t.Fatalf("%s 不是单行", prefix)
		}
	}
	if summary := h.surface.Find("id:plugin-record-description-" + record.Manifest.ID).Text; !strings.Contains(summary, "能力：clipboard.read") {
		t.Fatalf("列表摘要未展示声明能力：%q", summary)
	}
	hint := h.surface.Find("id:plugin-record-" + record.Manifest.ID).Props.Hint
	if !strings.Contains(hint, record.Manifest.ID) || !strings.Contains(hint, "声明能力：clipboard.read") {
		t.Fatalf("详情动作 Hint 缺少 ID 或声明能力：%q", hint)
	}
	visible := strings.Join(h.surface.Texts(), "\n")
	if strings.Contains(visible, record.Manifest.ID) || strings.Contains(visible, record.Source.Name) {
		t.Fatal("列表仍堆叠 ID 或来源行")
	}
	fallback := h.surface.Find("id:plugin-record-icon-fallback-" + record.Manifest.ID)
	if fallback.Bounds().Size != (core.Size{Width: 40, Height: 40}) || !fallback.Props.ElementsHidden {
		t.Fatal("分类图标不是 40 points 的装饰图标")
	}
}

func TestPluginSettingsPublisherFollowsInstalledSource(test *testing.T) {
	record := listTestRecord(test, "dev.fixture.publisher", "工具")
	harness := startPluginListTest(test, []catalog.Record{record}, InstallViewOptions{})
	for _, scenario := range []struct {
		kind, source, want string
	}{
		{catalog.SourceLocal, "author.nspp", "未知"},
		{catalog.SourceOfficial, "example-org/tool", "@example-org（仓库所有者，未验证）"},
		{catalog.SourceThirdParty, "AnotherOwner/tool", "@AnotherOwner（仓库所有者，未验证）"},
		{catalog.SourceThirdParty, "bad/path/tool", "未知"},
	} {
		record.Source = catalog.Source{Kind: scenario.kind, Name: scenario.source}
		harness.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}, MarketState{})
		label := "发布者：" + scenario.want
		if got := harness.surface.Find("id:plugin-record-publisher-" + record.Manifest.ID).Text; got != label {
			test.Fatalf("来源 %q 的列表发布者 = %q，期望 %q", scenario.source, got, label)
		}
		row := "id:plugin-record-" + record.Manifest.ID
		if !strings.Contains(harness.surface.Find(row).Props.Hint, label) {
			test.Fatalf("来源 %q 的辅助提示缺少发布者", scenario.source)
		}
		harness.surface.Press(row)
		if got := harness.surface.Find("id:plugin-detail-publisher").Text; got != scenario.want {
			test.Fatalf("来源 %q 的详情发布者 = %q，期望 %q", scenario.source, got, scenario.want)
		}
		harness.surface.Press("id:plugin-detail-back")
	}
}

func listTestPNG(t *testing.T) string {
	t.Helper()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())
}

func TestPluginSettingsInstalledIconLoadsDisabledAndNativeFallback(t *testing.T) {
	record := listTestRecord(t, "dev.fixture.list", "禁用插件图标")
	record.Enabled = false
	uri := listTestPNG(t)
	requests := make(chan catalog.Record, 2)
	h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{
		LoadIcon: func(ctx context.Context, expected catalog.Record, _ core.ResourceInfo) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			requests <- expected.Clone()
			return uri, nil
		},
	})
	h.surface.WaitFor("id:plugin-record-icon-"+record.Manifest.ID, time.Second)
	got := <-requests
	if !reflect.DeepEqual(got, record) || got.Enabled {
		t.Fatal("图标回调没有收到完整禁用记录")
	}
	icon := h.surface.Find("id:plugin-record-icon-" + record.Manifest.ID)
	if icon.Image.Source.URI != uri || icon.Bounds().Size != (core.Size{Width: 40, Height: 40}) {
		t.Fatal("图标没有使用 40 points 的规范 PNG URI")
	}
	h.surface.Report(nsgotest.Event{Kind: nsgotest.EventError, ID: icon.ID, Text: "native image refused"})
	h.surface.Find("id:plugin-record-icon-fallback-" + record.Manifest.ID)
	if h.surface.Exists("id:plugin-record-icon-" + record.Manifest.ID) {
		t.Fatal("原生解码失败后没有回退 Lucide")
	}
	if h.surface.Find("id:plugin-record-status-"+record.Manifest.ID).Text != "已禁用" {
		t.Fatal("静态图标展示改变了启用状态")
	}
}

func TestPluginSettingsInstalledIconRejectsRawSourcesAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, uri string
		err       error
	}{
		{name: "remote URL", uri: "https://blocked.invalid/icon.png"},
		{name: "local file", uri: "file:///C:/private/icon.png"},
		{name: "missing"},
		{name: "read error", err: errors.New("private path must not reach UI")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := listTestRecord(t, "dev.fixture.list", "图标回退")
			finished := make(chan struct{})
			h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{
				LoadIcon: func(context.Context, catalog.Record, core.ResourceInfo) (string, error) {
					close(finished)
					return tc.uri, tc.err
				},
			})
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("图标回调没有启动")
			}
			h.app.Settle()
			h.surface.Find("id:plugin-record-icon-fallback-" + record.Manifest.ID)
			if h.surface.Exists("id:plugin-record-icon-" + record.Manifest.ID) {
				t.Fatal("原生解码接收了 raw URL/file 或错误结果")
			}
			if strings.Contains(strings.Join(h.surface.Texts(), "\n"), "private path") {
				t.Fatal("图标错误泄漏到用户界面")
			}
		})
	}
}

// TestPluginSettingsInstalledIconCancelsOnTransactionChange 旧请求取消后晚到的结果不能覆盖新事务。
func TestPluginSettingsInstalledIconCancelsOnTransactionChange(t *testing.T) {
	record := listTestRecord(t, "dev.fixture.list", "固定事务图标")
	oldURI := listTestPNG(t)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	newURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())
	started, canceled, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{
		LoadIcon: func(ctx context.Context, expected catalog.Record, _ core.ResourceInfo) (string, error) {
			if expected.TransactionID == record.TransactionID {
				close(started)
				<-ctx.Done()
				close(canceled)
				<-release
				close(finished)
				return oldURI, nil // 故意忽略取消结果，验证 Resource 仍丢弃旧代次。
			}
			return newURI, nil
		},
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("旧事务图标请求没有启动")
	}
	updated := record.Clone()
	updated.TransactionID = strings.Repeat("B", 26)
	var err error
	updated.Directory, err = catalog.VersionDirectory(updated.Manifest.ID, updated.Manifest.Version, updated.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{updated}}, MarketState{})
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("事务替换没有取消旧图标请求")
	}
	h.surface.WaitFor("id:plugin-record-icon-"+record.Manifest.ID, time.Second)
	if got := h.surface.Find("id:plugin-record-icon-" + record.Manifest.ID).Image.Source.URI; got != newURI {
		t.Fatal("新事务没有独立图标结果")
	}
	unblock()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("旧资源读取没有结束")
	}
	h.app.Settle()
	if got := h.surface.Find("id:plugin-record-icon-" + record.Manifest.ID).Image.Source.URI; got != newURI {
		t.Fatal("旧事务晚到的图标覆盖了新事务")
	}
}

func TestPluginSettingsInstalledIconCancelsOnPageLeave(t *testing.T) {
	record := listTestRecord(t, "dev.fixture.list", "离页取消")
	started, canceled := make(chan struct{}), make(chan struct{})
	h := startPluginListTest(t, []catalog.Record{record}, InstallViewOptions{
		LoadIcon: func(ctx context.Context, _ catalog.Record, _ core.ResourceInfo) (string, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return "", ctx.Err()
		},
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("后台图标请求没有启动")
	}
	h.surface.Press("id:app-settings-nav-general")
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("离页后 Resource 没有取消图标请求")
	}
}
