package app

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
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
	"github.com/nspark-dev/nspark/internal/search"
)

// TestPluginEnabledInstallDetailAndPersistence 走真实安装及设置接线，不执行 throw 入口。
// 子测试结束释放安装器及 Store；父测试再打开同一隔离根，验证真正关闭后的持久化。
func TestPluginEnabledInstallDetailAndPersistence(t *testing.T) {
	requireWindowsStore(t)
	root := t.TempDir()
	var persisted catalog.Record
	if !t.Run("安装后从详情启用再禁用", func(t *testing.T) {
		h := startHostInstallHarness(t)
		// 根由父测试保留，避免子测试清理夹具后无法复核重新打开的 Store。
		h.root = root
		h.deliver(hostPluginPackage(t, "enabled-detail.nspark", "1.0.0", nil))
		store := h.store(t)
		h.surface.WaitFor("id:plugin-preview", 3*time.Second)
		h.surface.Press("id:plugin-risk-open")
		h.surface.Press("id:plugin-risk-confirm")
		h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
		installed := store.Snapshot()
		if len(installed) != 1 || installed[0].Enabled {
			t.Fatalf("新安装未保持默认禁用：%+v", installed)
		}
		disabled := installed[0].Clone()
		assertPluginEnabledRecords(t, h, store, installed)
		if len(pluginSearchMatches(t, h, hostTestPluginID)) != 0 {
			t.Fatal("新安装未经启用就进入搜索")
		}

		h.surface.Press("id:plugin-install-done")
		h.surface.WaitFor("id:plugin-list", 3*time.Second)
		if got := h.surface.Find("id:plugin-record-status-" + hostTestPluginID).Text; got != "已禁用" {
			t.Fatalf("新安装列表状态 = %q", got)
		}
		panelID := h.surface.Config().ID
		checkPanel := pluginEnabledPanelCheck(t, h)
		h.surface.Press("id:plugin-record-" + hostTestPluginID)
		assertPluginEnabledDetail(t, h, disabled)
		checkPanel("进入详情")
		openPluginEnabledSettings(t, h, false)
		checkPanel("打开设置菜单")
		before := h.state(t).Revision
		h.surface.Press("id:plugin-detail-enabled")
		enabled := disabled.Clone()
		enabled.Enabled = true
		waitPluginEnabledResult(t, h, before, enabled)
		assertPluginEnabledRecords(t, h, store, []catalog.Record{enabled})
		assertPluginEnabledDetail(t, h, enabled)
		checkPanel("后台确认启用")
		matches := pluginSearchMatches(t, h, hostTestPluginID)
		if len(matches) != 1 || matches[0].ID != "plugin:"+hostTestPluginID ||
			matches[0].Kind != search.Plugin || matches[0].Title != enabled.Manifest.Name ||
			matches[0].Target != "" || matches[0].IconDataURI != "" {
			t.Fatalf("已确认启用没有发布纯静态搜索条目：%+v", matches)
		}

		// 只在原生运行生成本轮稳定状态的两张截图；不读取历史自动化产物。
		if nsgotest.Target() == "windows" {
			h.surface.Screenshot("plugin-enabled/detail-enabled")
		}
		openPluginEnabledSettings(t, h, true)
		checkPanel("已启用开关菜单")
		if nsgotest.Target() == "windows" {
			h.surface.Screenshot("plugin-enabled/settings-enabled")
		}
		h.surface.Key("Escape")
		h.surface.WaitForGone("id:plugin-detail-settings-popup", time.Second)
		assertPluginEnabledDetail(t, h, enabled)

		// 宿主返回只卸下 Holder 的放置点，重进设置仍应选择同一详情。
		stable := h.state(t)
		h.surface.Press("id:panel-content-back")
		h.surface.WaitFor("id:launcher-query", time.Second)
		h.surface.Type("id:launcher-query", hostTestPluginID)
		h.surface.WaitFor("id:launcher-results >> role:option "+enabled.Manifest.Name, time.Second)
		h.surface.Press("id:launcher-results >> role:option " + enabled.Manifest.Name)
		// 正式运行入口执行隔离夹具中的 throw 入口，只显示固定错误提示。
		h.surface.WaitFor("id:plugin-runtime-error", 3*time.Second)
		checkPluginEnabledPanelIdentity(t, h, panelID)
		assertPluginEnabledRecords(t, h, store, []catalog.Record{enabled})
		h.surface.Key("Escape")
		h.surface.WaitFor("id:launcher-query", time.Second)
		h.surface.Press("id:launcher-brand")
		assertPluginEnabledDetail(t, h, enabled)
		if !reflect.DeepEqual(h.state(t), stable) {
			t.Fatal("返回搜索或拒绝运行意外改变了安装状态")
		}

		// 详情工具栏的“打开”复用同一运行入口：切换到内嵌面板，失败后 Esc 回搜索，
		// 再经品牌入口返回时设置详情仍保留。
		h.surface.Press("id:plugin-detail-open")
		h.surface.WaitFor("id:plugin-runtime-error", 3*time.Second)
		checkPluginEnabledPanelIdentity(t, h, panelID)
		h.surface.Key("Escape")
		h.surface.WaitFor("id:launcher-query", time.Second)
		h.surface.Press("id:launcher-brand")
		assertPluginEnabledDetail(t, h, enabled)
		if !reflect.DeepEqual(h.state(t), stable) {
			t.Fatal("从详情打开或退出意外改变了安装状态")
		}

		// 关闭请求仅隐藏同一面板；无头不读取 WindowState，原生才检查实际可见性。
		if h.surface.Close() {
			t.Fatal("主面板关闭请求不应销毁设置正文")
		}
		if nsgotest.Target() == "windows" {
			h.surface.WaitUntil(time.Second, func() bool { return !h.surface.WindowState().Visible })
		}
		h.app.Post(h.panel.Focus)
		h.app.Settle()
		if nsgotest.Target() == "windows" {
			h.surface.WaitUntil(time.Second, func() bool { return h.surface.WindowState().Visible })
		}
		assertPluginEnabledDetail(t, h, enabled)
		if !reflect.DeepEqual(h.state(t), stable) {
			t.Fatal("隐藏或恢复主面板取消或重置了详情状态")
		}

		// 菜单、详情、宿主按层级分别消费 Escape，不一次穿透多个层级。
		openPluginEnabledSettings(t, h, true)
		h.surface.Key("Escape")
		h.surface.WaitForGone("id:plugin-detail-settings-popup", time.Second)
		assertPluginEnabledDetail(t, h, enabled)
		h.surface.Key("Escape")
		h.surface.WaitFor("id:plugin-list", time.Second)
		if h.surface.Exists("id:plugin-detail") ||
			h.surface.Find("id:plugin-record-status-"+hostTestPluginID).Text != "已启用" {
			t.Fatal("详情 Escape 未仅返回正确的已启用列表")
		}
		h.surface.Key("Escape")
		h.surface.WaitFor("id:launcher-query", time.Second)
		if h.surface.Exists("id:app-settings") || !reflect.DeepEqual(h.state(t), stable) {
			t.Fatal("宿主 Escape 未返回搜索，或错误取消了设置会话")
		}

		h.surface.Press("id:launcher-brand")
		h.surface.WaitFor("id:plugin-list", time.Second)
		checkPanel = pluginEnabledPanelCheck(t, h)
		h.surface.Press("id:plugin-record-" + hostTestPluginID)
		openPluginEnabledSettings(t, h, true)
		before = h.state(t).Revision
		h.surface.Press("id:plugin-detail-enabled")
		waitPluginEnabledResult(t, h, before, disabled)
		assertPluginEnabledRecords(t, h, store, []catalog.Record{disabled})
		assertPluginEnabledDetail(t, h, disabled)
		checkPanel("后台确认禁用")
		if len(pluginSearchMatches(t, h, hostTestPluginID)) != 0 {
			t.Fatal("禁用后搜索仍保留插件")
		}
		openPluginEnabledSettings(t, h, false)
		h.surface.Key("Escape")
		h.surface.Press("id:plugin-detail-back")
		h.surface.WaitFor("id:plugin-list", time.Second)
		if got := h.surface.Find("id:plugin-record-status-" + hostTestPluginID).Text; got != "已禁用" {
			t.Fatalf("禁用后的列表状态 = %q", got)
		}
		checkPanel("详情返回列表")
		select {
		case <-h.opened:
			t.Fatal("启用状态操作额外打开了 Store")
		default:
		}
		persisted = disabled.Clone()
	}) {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 原生应用 Scope 存活到进程结束，但子测试 Context 取消会停止 worker。
	// 只等写入锁的短暂释放，不重试损坏或恢复等其它错误，不从图线程开 Store。
	reopened, err := install.OpenStore(ctx, root)
	for errors.Is(err, install.ErrStoreLocked) {
		select {
		case <-ctx.Done():
			t.Fatalf("宿主退出后未及时释放 Store：%v", err)
		case <-time.After(10 * time.Millisecond):
		}
		reopened, err = install.OpenStore(ctx, root)
	}
	if err != nil {
		t.Fatalf("宿主清理后重新打开 Store：%v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("关闭重开的隔离 Store：%v", err)
		}
	}()
	if got := reopened.Snapshot(); !reflect.DeepEqual(got, []catalog.Record{persisted}) {
		t.Fatalf("启用状态未持久化，重开快照 = %+v", got)
	}
}

// TestPluginEnabledDamagedEntryKeepsLastGoodSearch 验证后台失败不覆盖确认快照，
// 并验证同一个已打开 Store 仍可禁用入口损坏的已启用版本。
func TestPluginEnabledDamagedEntryKeepsLastGoodSearch(t *testing.T) {
	h := startHostInstallHarness(t)
	disabled := pluginSearchRecord(t, hostTestPluginID, false)
	survivor := pluginSearchRecord(t, "dev.fixture.searchable", true)
	survivor.Manifest.Name, survivor.Manifest.Keywords = "保留搜索工具", []string{"enabled-sentinel"}
	writeSearchInstallation(t, h.root, disabled)
	writeSearchInstallation(t, h.root, survivor)
	h.surface.Press("id:launcher-brand")
	h.surface.Press("id:app-settings-nav-plugins")
	store := h.store(t)
	h.surface.WaitFor("id:plugin-list", 3*time.Second)
	records := []catalog.Record{disabled, survivor}
	assertPluginEnabledRecords(t, h, store, records)
	beforeCurrent := pluginEnabledCurrent(t, h.root, disabled)
	beforeSearch := pluginSearchMatches(t, h, "enabled-sentinel")
	if len(beforeSearch) != 1 || len(pluginSearchMatches(t, h, hostTestPluginID)) != 0 {
		t.Fatal("损坏前的启用与禁用夹具搜索状态不正确")
	}

	// 真正的 settings 回调必须保留完整 expected，不能只凭相同插件 ID 覆盖最新记录。
	h.surface.Press("id:plugin-record-" + hostTestPluginID)
	stale := disabled.Clone()
	stale.Source.Name = "stale-expected.nspark"
	before := h.state(t).Revision
	h.app.Post(func() { h.settings.Plugins.SetEnabled(stale, true) })
	h.surface.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		return state.Revision > before && state.Phase == installflow.Idle && state.Error
	})
	if state := h.state(t); state.Message != installflow.MessageEnabledConflict || state.EnabledResult != nil {
		t.Fatalf("过期完整记录未被生产接线拒绝：%+v", state)
	}
	assertPluginEnabledRecords(t, h, store, records)
	if !bytes.Equal(beforeCurrent, pluginEnabledCurrent(t, h.root, disabled)) ||
		!reflect.DeepEqual(beforeSearch, pluginSearchMatches(t, h, "enabled-sentinel")) {
		t.Fatal("过期详情请求改变了 current 或搜索")
	}

	// Store 已打开后才清空入口，失败必须来自本次后台启用复核，而非启动加载。
	entry := filepath.Join(h.root, filepath.FromSlash(disabled.Directory), disabled.Manifest.Entry)
	if err := os.WriteFile(entry, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	openPluginEnabledSettings(t, h, false)
	before = h.state(t).Revision
	h.surface.Press("id:plugin-detail-enabled")
	h.surface.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		return state.Revision > before && state.Phase == installflow.Idle && state.Error
	})
	state := h.state(t)
	if state.EnabledResult != nil || state.RecoveryRequired || state.Preview != nil ||
		state.Message != installflow.MessageEnabledDamaged {
		t.Fatalf("入口损坏没有返回固定的未提交失败：%+v", state)
	}
	assertPluginEnabledDetail(t, h, disabled)
	h.surface.Find("id:plugin-status >> text:" + installflow.MessageEnabledDamaged)
	if visible := strings.Join(h.surface.Texts(), "\n"); strings.Contains(visible, h.root) || strings.Contains(visible, filepath.ToSlash(h.root)) {
		t.Fatalf("启用失败详情泄露本地路径：%q", visible)
	}
	assertPluginEnabledRecords(t, h, store, records)
	if !bytes.Equal(beforeCurrent, pluginEnabledCurrent(t, h.root, disabled)) ||
		!reflect.DeepEqual(beforeSearch, pluginSearchMatches(t, h, "enabled-sentinel")) ||
		len(pluginSearchMatches(t, h, hostTestPluginID)) != 0 {
		t.Fatal("启用失败改变了 current 或 last-good 搜索")
	}
	openPluginEnabledSettings(t, h, false)
	h.surface.Key("Escape")
	h.surface.Press("id:plugin-detail-back")
	h.surface.Press("id:plugin-record-" + survivor.Manifest.ID)

	entry = filepath.Join(h.root, filepath.FromSlash(survivor.Directory), survivor.Manifest.Entry)
	if err := os.WriteFile(entry, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	openPluginEnabledSettings(t, h, true)
	before = h.state(t).Revision
	h.surface.Press("id:plugin-detail-enabled")
	survivor.Enabled = false
	waitPluginEnabledResult(t, h, before, survivor)
	assertPluginEnabledRecords(t, h, store, []catalog.Record{disabled, survivor})
	assertPluginEnabledDetail(t, h, survivor)
	if len(pluginSearchMatches(t, h, "enabled-sentinel")) != 0 {
		t.Fatal("同一 Store 禁用损坏版本后未移除搜索入口")
	}
	if contents, err := os.ReadFile(entry); err != nil || len(contents) != 0 {
		t.Fatalf("禁用不应重写或修复损坏入口：内容=%q，错误=%v", contents, err)
	}
	h.surface.Press("id:plugin-detail-back")
	h.surface.WaitFor("id:plugin-list", time.Second)
	for _, record := range []catalog.Record{disabled, survivor} {
		if got := h.surface.Find("id:plugin-record-status-" + record.Manifest.ID).Text; got != "已禁用" {
			t.Fatalf("损坏版本列表状态 = %q", got)
		}
	}
}

// TestPluginEnabledSearchNeverCallsPlatformOpener 从正式组合入口点击真实启用结果，
// 让打开器调用可观测；入口仍是隔离 throw 夹具，测试不接入运行会话。
func TestPluginEnabledSearchNeverCallsPlatformOpener(t *testing.T) {
	requireWindowsStore(t)
	root := t.TempDir()
	record := pluginSearchRecord(t, hostTestPluginID, true)
	writeSearchInstallation(t, root, record)
	opened := make(chan search.Entry, 1)
	stores := make(chan *install.Store, 1)
	host := New(nil, noApplications, nil, func(entry search.Entry) error {
		opened <- entry
		return nil
	}, nil, installflow.Options{
		Policy: installflow.DefaultPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			store, err := install.OpenStore(ctx, root)
			if err == nil {
				stores <- store
			}
			return store, err
		},
	})
	app := nsgotest.StartApp(t, func(cx *core.Scope) { host.start(t.Context(), cx) }, testDesktopEnvironment())
	panel := launcherPanel(t, app)
	panelID := panel.Config().ID
	panel.Type("id:launcher-query", hostTestPluginID)
	panel.WaitFor("id:launcher-results >> role:option "+record.Manifest.Name, 3*time.Second)
	panel.Press("id:launcher-results >> role:option " + record.Manifest.Name)
	// 已接入的真实会话执行 throw 夹具后收敛为固定错误正文，不进入平台打开器。
	panel.WaitFor("id:plugin-runtime-error", 3*time.Second)
	select {
	case entry := <-opened:
		t.Fatalf("插件搜索结果进入平台打开器：%+v", entry)
	default:
	}
	select {
	case store := <-stores:
		if got := store.Snapshot(); !reflect.DeepEqual(got, []catalog.Record{record}) {
			t.Fatalf("拒绝运行改变了安装记录：%+v", got)
		}
	default:
		t.Fatal("搜索结果不是来自真实打开的隔离 Store")
	}
	pluginEnabledCurrent(t, root, record)
	if current := launcherPanel(t, app).Config(); current.ID != panelID {
		t.Fatal("拒绝运行更换了主面板")
	}
	for _, surface := range app.Surfaces() {
		if surface.Config().Kind == nsgotest.SurfaceWindow {
			t.Fatalf("尚未接入运行时却创建了独立窗口：%+v", surface.Config())
		}
	}
}

// TestPluginEnabledSnapshotPublicationOrdering 验证搜索单独按有效候选的 Revision 前进。
// 更高的忙碌/失败快照保留展示顺序，旧确认可以补发搜索，但不能覆盖更新的有效索引。
func TestPluginEnabledSnapshotPublicationOrdering(t *testing.T) {
	old := pluginSearchRecord(t, hostTestPluginID, false)
	confirmed := old.Clone()
	confirmed.Enabled = true
	var scope *core.Scope
	app := nsgotest.StartApp(t, func(cx *core.Scope) { scope = cx }, testDesktopEnvironment())
	for _, tc := range []struct {
		name           string
		order          []int
		wantRevision   uint64
		wantEnabled    bool
		finalizeFailed bool
	}{
		{name: "busy overtakes confirmation", order: []int{0, 2, 1}, wantRevision: 3, wantEnabled: true},
		{name: "error overtakes confirmation", order: []int{0, 3, 1}, wantRevision: 4, wantEnabled: true},
		{name: "error then older busy then confirmation", order: []int{0, 3, 2, 1}, wantRevision: 4, wantEnabled: true},
		{name: "older initial arrives last", order: []int{2, 1, 0}, wantRevision: 3, wantEnabled: true},
		{name: "newer candidate rejects older confirmation", order: []int{0, 4, 1}, wantRevision: 5},
		{name: "newer error retains newer candidate", order: []int{0, 4, 3, 1}, wantRevision: 5},
		{name: "published finalize error still confirms", order: []int{0, 3, 1}, wantRevision: 4, wantEnabled: true, finalizeFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshots := []installflow.State{
				{Revision: 1, Phase: installflow.Idle, Records: []catalog.Record{old}},
				{Revision: 2, Phase: installflow.Idle, Records: []catalog.Record{confirmed}, EnabledResult: &confirmed},
				{Revision: 3, Phase: installflow.ChangingEnabled, Records: []catalog.Record{confirmed}},
				{Revision: 4, Phase: installflow.Idle, Records: []catalog.Record{confirmed}, Error: true},
				{Revision: 5, Phase: installflow.Idle, Records: []catalog.Record{old}, EnabledResult: &old},
			}
			if tc.finalizeFailed {
				snapshots[1].Error = true
				snapshots[1].RecoveryRequired = true
			}
			var displayed installflow.State
			var index *search.Index
			app.Post(func() {
				state := core.NewSignal(scope, &installflow.State{})
				lastGood := core.NewSignal(scope, search.NewIndex(nil))
				publish := pluginSnapshotPublisher(state, lastGood.Set)
				for _, i := range tc.order {
					snapshot := snapshots[i].Clone()
					publish(snapshot, pluginSearchIndex(snapshot))
				}
				displayed = state.GetUntracked().Clone()
				index = lastGood.GetUntracked()
			})
			app.Settle()
			if displayed.Revision != tc.wantRevision {
				t.Fatalf("展示 Revision = %d，期望 %d", displayed.Revision, tc.wantRevision)
			}
			if (len(index.Match(hostTestPluginID)) == 1) != tc.wantEnabled {
				t.Fatalf("乱序发布的搜索启用状态不正确，期望 %v", tc.wantEnabled)
			}
		})
	}
}

// 每个顶层只启动一个原生 App，固定确认回调被下一次旧 expected 请求越过的交错。
func TestPluginEnabledPublicationOvertakenOnEnable(t *testing.T) {
	testPluginEnabledPublicationOvertaken(t, false)
}

func TestPluginEnabledPublicationOvertakenOnDisable(t *testing.T) {
	testPluginEnabledPublicationOvertaken(t, true)
}

func testPluginEnabledPublicationOvertaken(t *testing.T, initialEnabled bool) {
	t.Helper()
	requireWindowsStore(t)
	root := t.TempDir()
	old := pluginSearchRecord(t, hostTestPluginID, initialEnabled)
	writeSearchInstallation(t, root, old)

	type delivery struct {
		state installflow.State
		index *search.Index
	}
	updates := make(chan delivery, 16)
	firstCommitted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	installer := installflow.New(t.Context(), t.TempDir(), installflow.Options{
		Policy: installflow.DefaultPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			return install.OpenStore(ctx, root)
		},
	}, func(next installflow.State) {
		snapshot := next.Clone()
		if snapshot.Phase == installflow.Idle && snapshot.EnabledResult != nil {
			close(firstCommitted)
			select {
			case <-releaseFirst:
			case <-t.Context().Done():
			}
		}
		updates <- delivery{state: snapshot, index: pluginSearchIndex(snapshot)}
	})
	t.Cleanup(func() {
		release()
		if err := installer.Close(); err != nil {
			t.Errorf("关闭隔离安装器：%v", err)
		}
	})

	var state *core.Signal[*installflow.State]
	var lastGood *core.Signal[*search.Index]
	var publish func(installflow.State, *search.Index)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		state = core.NewSignal(cx, &installflow.State{})
		lastGood = core.NewSignal(cx, search.NewIndex(nil))
		// 直接调用正式消费逻辑，不镜像 Revision 门槛或替换 Store 行为。
		publish = pluginSnapshotPublisher(state, lastGood.Set)
	}, testDesktopEnvironment())
	var displayed installflow.State
	var index *search.Index
	read := func() {
		app.Post(func() {
			displayed = state.GetUntracked().Clone()
			index = lastGood.GetUntracked()
		})
		app.Settle()
	}
	consume := func() {
		select {
		case next := <-updates:
			app.Post(func() { publish(next.state, next.index) })
			app.Settle()
			read()
		case <-time.After(5 * time.Second):
			t.Fatal("等待状态发布超时")
		}
	}
	if err := installer.Refresh(); err != nil {
		t.Fatal(err)
	}
	for displayed.Phase != installflow.Idle || len(displayed.Records) != 1 {
		consume()
	}
	if (len(index.Match(hostTestPluginID)) == 1) != initialEnabled {
		t.Fatal("初始静态搜索夹具状态不一致")
	}
	if err := installer.SetEnabled(old, !initialEnabled); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstCommitted:
	case <-time.After(5 * time.Second):
		t.Fatal("首次状态操作没有提交")
	}
	// 图线程仍显示旧记录时再提交同一目标，第二次动作只能冲突，不能吞掉第一次确认。
	if err := installer.SetEnabled(old, !initialEnabled); err != nil {
		t.Fatal(err)
	}
	release()
	for displayed.Phase != installflow.Idle || !displayed.Error {
		consume()
	}
	confirmed := old.Clone()
	confirmed.Enabled = !initialEnabled
	if displayed.Message != installflow.MessageEnabledConflict || displayed.EnabledResult != nil ||
		!reflect.DeepEqual(displayed.Records, []catalog.Record{confirmed}) {
		t.Fatalf("第二次请求没有保留第一次已提交的完整记录：%+v", displayed)
	}
	if displayed.Revision != installer.Snapshot().Revision {
		t.Fatal("搜索补发回退了更新的展示状态")
	}
	pluginEnabledCurrent(t, root, confirmed)
	wantMatches := 0
	if confirmed.Enabled {
		wantMatches = 1
	}
	if got := len(index.Match(hostTestPluginID)); got != wantMatches {
		t.Fatalf("后续失败吞掉已确认搜索：得到 %d，期望 %d", got, wantMatches)
	}
}

// pluginEnabledCurrent 仅在测试线程读取隔离根，比较完整 current 而非单个布尔值。
func pluginEnabledCurrent(t *testing.T, root string, expected catalog.Record) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, expected.Manifest.ID, "current.json"))
	if err != nil {
		t.Fatal(err)
	}
	record, err := catalog.Parse(data)
	if err != nil || !reflect.DeepEqual(record, expected) {
		t.Fatalf("current 与预期记录不一致：记录=%+v，错误=%v，预期=%+v", record, err, expected)
	}
	return data
}

func assertPluginEnabledRecords(t *testing.T, h *hostInstallHarness, store *install.Store, expected []catalog.Record) {
	t.Helper()
	if got := store.Snapshot(); !reflect.DeepEqual(got, expected) {
		t.Fatalf("Store 快照不一致：得到 %+v，期望 %+v", got, expected)
	}
	if got := h.state(t).Records; !reflect.DeepEqual(got, expected) {
		t.Fatalf("展示快照不一致：得到 %+v，期望 %+v", got, expected)
	}
	for _, record := range expected {
		pluginEnabledCurrent(t, h.root, record)
	}
}

func waitPluginEnabledResult(t *testing.T, h *hostInstallHarness, before uint64, expected catalog.Record) {
	t.Helper()
	h.surface.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		return state.Revision > before && state.Phase == installflow.Idle &&
			state.EnabledResult != nil && reflect.DeepEqual(*state.EnabledResult, expected)
	})
	state := h.state(t)
	message := installflow.MessageDisabled
	if expected.Enabled {
		message = installflow.MessageEnabled
	}
	if state.Error || state.RecoveryRequired || state.Busy() || state.Preview != nil || state.Message != message {
		t.Fatalf("后台确认状态未回到正常 Idle：%+v", state)
	}
}

func assertPluginEnabledDetail(t *testing.T, h *hostInstallHarness, record catalog.Record) {
	t.Helper()
	h.surface.WaitFor("id:plugin-detail", time.Second)
	status := "已禁用"
	if record.Enabled {
		status = "已启用"
	}
	for _, field := range []struct{ id, text string }{
		{"name", record.Manifest.Name}, {"status", status}, {"id", record.Manifest.ID},
		{"version", record.Manifest.Version}, {"source", "本地文件 · " + record.Source.Name},
		{"capabilities", "未声明能力"},
	} {
		if got := h.surface.Find("id:plugin-detail-" + field.id).Text; got != field.text {
			t.Fatalf("详情 %s = %q，期望 %q", field.id, got, field.text)
		}
	}
	if note := h.surface.Find("id:plugin-detail-runtime-note").Text; !strings.Contains(note, "只应启用可信来源的插件") {
		t.Fatalf("详情运行边界说明 = %q", note)
	}
}

func openPluginEnabledSettings(t *testing.T, h *hostInstallHarness, checked bool) {
	t.Helper()
	h.surface.Press("id:plugin-detail-settings")
	h.surface.WaitFor("id:plugin-detail-settings-popup", time.Second)
	if props := h.surface.Find("id:plugin-detail-enabled").Props; props.Checked != checked || props.Disabled {
		t.Fatalf("详情开关未反映已确认记录：Checked=%v，Disabled=%v，期望 Checked=%v", props.Checked, props.Disabled, checked)
	}
}

func checkPluginEnabledPanelIdentity(t *testing.T, h *hostInstallHarness, id uint32) {
	t.Helper()
	if got := launcherPanel(t, h.app).Config(); got.ID != id || got.Kind != nsgotest.SurfacePanel {
		t.Fatalf("详情操作更换了主面板：%+v", got)
	}
	for _, surface := range h.app.Surfaces() {
		if surface.Config().Kind == nsgotest.SurfaceWindow {
			t.Fatalf("状态管理或拒绝运行额外创建独立窗口：%+v", surface.Config())
		}
	}
}

// pluginEnabledPanelCheck 只在 Windows 原生运行采样真实 Frame；无头仍验证 panel 身份。
func pluginEnabledPanelCheck(t *testing.T, h *hostInstallHarness) func(string) {
	t.Helper()
	id := h.surface.Config().ID
	var before core.WindowFrame
	if nsgotest.Target() == "windows" {
		before = h.surface.WindowState().Frame
	}
	return func(stage string) {
		t.Helper()
		checkPluginEnabledPanelIdentity(t, h, id)
		if nsgotest.Target() != "windows" {
			return
		}
		after := h.surface.WindowState().Frame
		near := func(a, b core.Points) bool { return math.Abs(float64(a-b)) <= 1 }
		if !near(before.Width, after.Width) || !near(before.Height, after.Height) ||
			before.Move && (!after.Move || !near(before.X, after.X) || !near(before.Y, after.Y)) {
			t.Fatalf("%s 改变同一主面板的尺寸或位置：之前 %+v，之后 %+v", stage, before, after)
		}
	}
}
