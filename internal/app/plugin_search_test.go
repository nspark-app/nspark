package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

func TestPluginGridIconsReadEachEnabledPluginOnce(test *testing.T) {
	first := pluginSearchRecord(test, hostTestPluginID, true)
	first.Manifest.Icon = "icon.png"
	broken := pluginSearchRecord(test, "dev.fixture.broken", true)
	broken.Manifest.Icon = "missing.png"
	disabled := pluginSearchRecord(test, "dev.fixture.disabled", false)
	disabled.Manifest.Icon = "icon.png"
	noIcon := pluginSearchRecord(test, "dev.fixture.empty", true)
	ids := []string{
		pluginEntryID(first.Manifest.ID, "clock"), pluginEntryID(first.Manifest.ID, "dynamic") + "@42:1",
		pluginEntryID(broken.Manifest.ID, "one"), pluginEntryID(broken.Manifest.ID, "two"),
		pluginEntryID(disabled.Manifest.ID, ""), pluginEntryID(noIcon.Manifest.ID, ""), "plugin:removed",
	}
	var reads, results []string
	loadPluginGridIcons(test.Context(), ids, []catalog.Record{first, broken, disabled, noIcon},
		func(_ context.Context, record catalog.Record) (string, error) {
			reads = append(reads, record.Manifest.ID)
			if record.Manifest.ID == broken.Manifest.ID {
				return "", errors.New("missing icon")
			}
			return "data:image/png;base64,AA==", nil
		}, func(id, uri string) { results = append(results, id) })
	if !slices.Equal(reads, []string{first.Manifest.ID, broken.Manifest.ID}) || !slices.Equal(results, ids[:2]) {
		test.Fatalf("读取插件 %v，提交入口 %v", reads, results)
	}
}

// 通过正式组合根和隔离安装根确认搜索展示插件图标，无需启动插件会话。
func TestPluginGridIconFromInstalledRecord(test *testing.T) {
	requireWindowsStore(test)
	root := test.TempDir()
	record := pluginSearchRecord(test, hostTestPluginID, true)
	record.Manifest.Icon = "icon.png"
	writeSearchInstallation(test, root, record)
	uri := listTestMarketIcon(test)
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, record.Directory, record.Manifest.Icon), data, 0o600); err != nil {
		test.Fatal(err)
	}
	host := New(nil, noApplications, nil, nil, nil, installflow.Options{
		Policy: installflow.DefaultPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			return install.OpenStore(ctx, root)
		},
	})
	app := nsgotest.StartApp(test, func(cx *core.Scope) { host.start(test.Context(), cx) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.Type("id:launcher-query", "timestamp")
	const selector = "role:option 时间工具 >> id:launcher-icon"
	panel.WaitFor(selector, 3*time.Second)
	panel.WaitUntil(3*time.Second, func() bool { return panel.Find(selector).Kind == nsgotest.KindImage })
	actual := panel.Find(selector).Image.Source.URI
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(actual, "data:image/png;base64,"))
	if err != nil {
		test.Fatal(err)
	}
	imageData, err := png.Decode(bytes.NewReader(decoded))
	if err != nil {
		test.Fatal(err)
	}
	if red, green, blue, alpha := imageData.At(0, 0).RGBA(); red != 20*257 || green != 124*257 || blue != 230*257 || alpha != 65535 {
		test.Fatal("搜索结果没有使用已安装图标的像素")
	}
}

// pluginSearchRecord 构造有效的内存安装记录；Enabled 只是历史状态夹具，不授予运行能力。
func pluginSearchRecord(t *testing.T, id string, enabled bool) catalog.Record {
	t.Helper()
	const tx = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
	directory, err := catalog.VersionDirectory(id, "1.0.0", tx)
	if err != nil {
		t.Fatal(err)
	}
	return catalog.Record{
		FormatVersion: catalog.RecordFormatVersion, TransactionID: tx, Directory: directory,
		Enabled: enabled, Source: catalog.Source{Kind: catalog.SourceLocal, Name: "fixture.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
			ID: id, Name: "时间工具", Version: "1.0.0", Entry: "bundle.js",
			Description: "处理日期", Keywords: []string{"timestamp", "计时"},
			HostAPIVersion: 1, Runtime: manifest.Runtime{NSGo: "0.5.0"},
		},
	}
}

func TestPluginSearchEntries(t *testing.T) {
	t.Parallel()
	record := pluginSearchRecord(t, hostTestPluginID, true)
	disabled := pluginSearchRecord(t, "dev.fixture.disabled", false)
	disabled.Manifest.Name = "禁用示例"
	before := record.Clone()
	entries, err := pluginSearchEntries([]catalog.Record{disabled, record})
	if err != nil || len(entries) != 1 {
		t.Fatalf("pluginSearchEntries = %+v, %v", entries, err)
	}
	entry := entries[0]
	if entry.ID != "plugin:"+record.Manifest.ID || entry.Title != record.Manifest.Name || entry.Kind != search.Plugin ||
		entry.Target != "" || entry.IconDataURI != "" {
		t.Fatalf("plugin entry contains a platform target or wrong identity: %+v", entry)
	}
	idx := search.NewIndex(entries)
	for _, query := range []string{"时间", "shijian", "sj", "timestamp", "处理日期", "riqi", "计时", hostTestPluginID} {
		if got := idx.Match(query); len(got) != 1 || got[0].ID != entry.ID {
			t.Errorf("Match(%q) = %+v", query, got)
		}
	}
	for _, query := range []string{"禁用示例", disabled.Manifest.ID, "bundle.js", "fixture.nspp"} {
		if got := idx.Match(query); len(got) != 0 {
			t.Errorf("non-discovery metadata became searchable: query=%q results=%+v", query, got)
		}
	}
	entries[0].Keywords[0] = "modified"
	if !reflect.DeepEqual(record, before) {
		t.Fatal("conversion returned an alias of record metadata")
	}
	record.Manifest.Keywords[0] = "caller mutation"
	if got := idx.Match("timestamp"); len(got) != 1 || got[0].Keywords[0] != "timestamp" {
		t.Fatalf("source mutation reached published index: %+v", got)
	}
}

func TestPluginSearchEntriesRejectsInvalidSnapshot(t *testing.T) {
	for _, name := range []string{"duplicate", "zero", "bad directory", "bad transaction", "bad manifest"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record := pluginSearchRecord(t, hostTestPluginID, true)
			broken := pluginSearchRecord(t, "dev.fixture.other", true)
			want := catalog.ErrInvalidRecord
			switch name {
			case "duplicate":
				broken, want = record.Clone(), catalog.ErrDuplicateID
			case "zero":
				broken = catalog.Record{}
			case "bad directory":
				broken.Directory, want = "../outside", catalog.ErrInvalidDirectory
			case "bad transaction":
				broken.TransactionID, want = "bad", catalog.ErrInvalidTransactionID
			case "bad manifest":
				broken.Manifest.Name = ""
			}
			entries, err := pluginSearchEntries([]catalog.Record{record, broken})
			if err == nil || entries != nil || !errors.Is(err, want) {
				t.Fatalf("invalid snapshot returned partial entries: %+v, %v; want %v", entries, err, want)
			}
		})
	}
}

func TestPluginSearchIndexEligibleStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state installflow.State
		valid bool
	}{
		{name: "idle", state: installflow.State{Phase: installflow.Idle}, valid: true},
		{name: "committed", state: installflow.State{Phase: installflow.Complete}, valid: true},
		{name: "zero"},
		{name: "opening", state: installflow.State{Phase: installflow.Opening}},
		{name: "preparing", state: installflow.State{Phase: installflow.Preparing}},
		{name: "preview", state: installflow.State{Phase: installflow.Previewing}},
		{name: "committing", state: installflow.State{Phase: installflow.Committing}},
		{name: "changing enabled", state: installflow.State{Phase: installflow.ChangingEnabled}},
		{name: "removing", state: installflow.State{Phase: installflow.Removing}},
		{name: "cleaning", state: installflow.State{Phase: installflow.Cleaning}},
		{name: "cleanup failed", state: installflow.State{Phase: installflow.CleanupFailed}},
		{name: "unavailable", state: installflow.State{Phase: installflow.Unavailable}},
		{name: "closed", state: installflow.State{Phase: installflow.Closed}},
		{name: "idle error", state: installflow.State{Phase: installflow.Idle, Error: true}},
		{name: "unconfirmed cleanup", state: installflow.State{Phase: installflow.Idle, Error: true, Message: installflow.MessageUninstallTempFailed}},
		{name: "unconfirmed removal", state: installflow.State{Phase: installflow.Removing, Message: installflow.MessageUninstalled}},
		{name: "committed cleanup error", state: installflow.State{Phase: installflow.Complete, Error: true}},
		{name: "recovery", state: installflow.State{Phase: installflow.Idle, RecoveryRequired: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.state.Records = []catalog.Record{pluginSearchRecord(t, hostTestPluginID, true)}
			idx := pluginSearchIndex(tc.state)
			if (idx != nil) != tc.valid {
				t.Fatalf("eligible index = %v, want %v", idx != nil, tc.valid)
			}
			if idx != nil && len(idx.Match("timestamp")) != 1 {
				t.Fatal("accepted snapshot lost installed record")
			}
		})
	}
}

func TestPluginSearchIndexReplacesWholeSnapshot(t *testing.T) {
	t.Parallel()
	record := pluginSearchRecord(t, hostTestPluginID, true)
	old := pluginSearchIndex(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
	updated := record.Clone()
	updated.Manifest.Name, updated.Manifest.Description, updated.Manifest.Keywords = "新版工具", "", nil
	updated.Manifest.Version, updated.TransactionID = "2.0.0", strings.Repeat("C", 26)
	var err error
	updated.Directory, err = catalog.VersionDirectory(updated.Manifest.ID, updated.Manifest.Version, updated.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	next := pluginSearchIndex(installflow.State{Phase: installflow.Complete, Records: []catalog.Record{updated}})
	if next == nil || len(next.Match("新版")) != 1 || len(next.Match("timestamp")) != 0 || len(old.Match("timestamp")) != 1 {
		t.Fatal("update mutated last-good index or retained obsolete metadata")
	}
	record.Enabled = false
	for _, records := range [][]catalog.Record{nil, {}, {record}} {
		empty := pluginSearchIndex(installflow.State{Phase: installflow.Idle, Records: records})
		if empty == nil || len(empty.Match(hostTestPluginID)) != 0 {
			t.Fatal("valid empty or all-disabled snapshot must clear old entries")
		}
	}
	// 卸载完成只发布空记录与固定结果；已确认移除必须清空旧插件发现项。
	uninstalled := pluginSearchIndex(installflow.State{
		Phase: installflow.Idle, Message: installflow.MessageUninstalled,
	})
	if uninstalled == nil || len(uninstalled.Match(hostTestPluginID)) != 0 {
		t.Fatal("confirmed uninstall did not clear the plugin discovery index")
	}
	if rejected := pluginSearchIndex(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{{}}}); rejected != nil {
		t.Fatal("invalid snapshot must not replace last-good index")
	}
}

// TestPluginSearchIndexConfirmedEnabledResult 验证已确认发布与未知失败的边界，不把收尾错误当作回滚。
func TestPluginSearchIndexConfirmedEnabledResult(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := map[bool]string{false: "disabled", true: "enabled"}[enabled]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name         string
				phase        installflow.Phase
				error        bool
				recovery     bool
				confirmation string
				valid        bool
			}{
				{name: "confirmed error", phase: installflow.Idle, error: true, valid: true},
				{name: "confirmed recovery", phase: installflow.Idle, recovery: true, valid: true},
				{name: "confirmed error and recovery", phase: installflow.Idle, error: true, recovery: true, valid: true},
				{name: "confirmed complete", phase: installflow.Complete, error: true, valid: true},
				{name: "nil confirmation", phase: installflow.Idle, error: true, confirmation: "nil"},
				{name: "different state", phase: installflow.Idle, error: true, confirmation: "state"},
				{name: "different metadata", phase: installflow.Idle, recovery: true, confirmation: "metadata"},
				{name: "missing record", phase: installflow.Idle, error: true, confirmation: "missing"},
				{name: "invalid other record", phase: installflow.Idle, error: true, confirmation: "invalid"},
				{name: "duplicate record", phase: installflow.Idle, error: true, confirmation: "duplicate"},
				{name: "changing", phase: installflow.ChangingEnabled, error: true},
				{name: "unavailable", phase: installflow.Unavailable, recovery: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					record := pluginSearchRecord(t, hostTestPluginID, enabled)
					confirmed := record.Clone()
					other := pluginSearchRecord(t, "dev.fixture.other", true)
					state := installflow.State{
						Phase: tc.phase, Error: tc.error, RecoveryRequired: tc.recovery,
						Records: []catalog.Record{record, other}, EnabledResult: &confirmed,
					}
					switch tc.confirmation {
					case "nil":
						state.EnabledResult = nil
					case "state":
						confirmed.Enabled = !enabled
					case "metadata":
						confirmed.Manifest.Keywords[0] = "not-the-confirmed-snapshot"
					case "missing":
						state.Records = []catalog.Record{other}
					case "invalid":
						state.Records[1].Manifest.Name = ""
					case "duplicate":
						state.Records = append(state.Records, record.Clone())
					}
					before := state.Clone()
					idx := pluginSearchIndex(state)
					if (idx != nil) != tc.valid {
						t.Fatalf("accepted index = %v, want %v", idx != nil, tc.valid)
					}
					if !reflect.DeepEqual(state, before) {
						t.Fatal("index construction mutated the confirmed result or records")
					}
					if idx == nil {
						return
					}
					if found := len(idx.Match(hostTestPluginID)) == 1; found != enabled {
						t.Fatalf("confirmed record discoverable = %v, want %v", found, enabled)
					}
					if len(idx.Match(other.Manifest.ID)) != 1 {
						t.Fatal("confirmed state change discarded an unrelated enabled plugin")
					}
				})
			}
		})
	}
}

// pluginSearchMatches 在图线程读取生产接线保存的索引，不借用任何 Store 或 Session。
func pluginSearchMatches(t *testing.T, h *hostInstallHarness, query string) []search.Entry {
	t.Helper()
	result := make(chan []search.Entry, 1)
	h.app.Post(func() { result <- h.search.Get().Match(query) })
	h.app.Settle()
	select {
	case matches := <-result:
		return matches
	default:
		t.Fatal("could not read graph-owned plugin search snapshot")
		return nil
	}
}

// TestPluginSearchStartupPackagePrecedesRefresh 覆盖注册前缓存的启动包异步交付，不执行夹具 bundle。
func TestPluginSearchStartupPackagePrecedesRefresh(t *testing.T) {
	filename := hostPluginPackage(t, "startup.nspp", "1.0.0", nil)
	h := startHostInstallHarness(t, filename)
	h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	state := h.state(t)
	if state.Phase != installflow.Previewing || state.Preview == nil || state.Preview.Source.Name != "startup.nspp" {
		t.Fatalf("startup package was lost to automatic refresh: %+v", state)
	}
	if len(pluginSearchMatches(t, h, hostTestPluginID)) != 0 {
		t.Fatal("unconfirmed startup package became discoverable")
	}
	h.surface.Press("id:plugin-preview-cancel")
	h.surface.WaitFor("id:plugin-list", 3*time.Second)
}

// TestPluginSearchInstallCancelUpdateAndFailure 验证真实安装结果才替换索引，启动刷新不抢占已接收包。
func TestPluginSearchInstallCancelUpdateAndFailure(t *testing.T) {
	h := startHostInstallHarness(t)
	record := pluginSearchRecord(t, hostTestPluginID, true)
	writeSearchInstallation(t, h.root, record)
	update := hostPluginPackage(t, "update.nspp", "2.0.0", func(m *manifest.Manifest) {
		m.Name, m.Description, m.Keywords = "新版工具", "更新后的本地示例", []string{"new-keyword"}
	})
	h.deliver(update)
	// 模拟初次 OnOpenFiles 已提交 Prepare 后才执行启动刷新；不得取消或覆盖该预览。
	h.app.Post(h.startup)
	store := h.store(t)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	if state := h.state(t); state.Preview == nil || state.Preview.Manifest.Version != "2.0.0" || len(state.Records) != 1 {
		t.Fatalf("initial package displaced or installed records not loaded: %+v", state)
	}
	h.surface.Press("id:plugin-preview-cancel")
	h.surface.WaitUntil(3*time.Second, func() bool { return h.state(t).Phase == installflow.Idle })
	if got := pluginSearchMatches(t, h, "timestamp"); len(got) != 1 || got[0].Title != record.Manifest.Name {
		t.Fatalf("cancel did not publish existing installation: %+v", got)
	}

	h.deliver(update)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	if len(pluginSearchMatches(t, h, "timestamp")) != 1 || len(pluginSearchMatches(t, h, "new-keyword")) != 0 {
		t.Fatal("unconfirmed preview changed discovery snapshot")
	}
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-confirm")
	h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
	if got := pluginSearchMatches(t, h, "new-keyword"); len(got) != 1 || got[0].Title != "新版工具" ||
		len(pluginSearchMatches(t, h, "timestamp")) != 0 {
		t.Fatalf("committed update did not replace old search metadata: %+v", got)
	}
	installed := store.Snapshot()
	if len(installed) != 1 || installed[0].Manifest.Version != "2.0.0" || !installed[0].Enabled {
		t.Fatalf("update fixture did not preserve existing enabled state: %+v", installed)
	}

	bad := hostPluginPackage(t, "bad.nspp", "3.0.0", func(m *manifest.Manifest) {
		m.Capabilities = []string{"clipboard.read"}
	})
	before := h.state(t).Revision
	h.deliver(bad)
	h.surface.WaitUntil(3*time.Second, func() bool {
		state := h.state(t)
		return state.Revision > before && state.Phase == installflow.Idle && state.Error
	})
	if len(pluginSearchMatches(t, h, "new-keyword")) != 1 || !reflect.DeepEqual(store.Snapshot(), installed) {
		t.Fatal("failed preparation replaced last-good index or installation")
	}

	fresh := hostPluginPackage(t, "new.nspp", "1.0.0", func(m *manifest.Manifest) {
		m.ID, m.Name, m.Keywords = "dev.fixture.new", "新装示例", []string{"fresh-enabled"}
	})
	h.deliver(fresh)
	h.surface.WaitFor("id:plugin-preview", 3*time.Second)
	h.surface.Press("id:plugin-risk-open")
	h.surface.Press("id:plugin-risk-confirm")
	h.surface.WaitFor("id:plugin-install-complete", 3*time.Second)
	// 新安装默认启用并立即进入搜索，同时不能挤掉已有插件的静态发现。
	if len(pluginSearchMatches(t, h, "fresh-enabled")) != 1 || len(pluginSearchMatches(t, h, "new-keyword")) != 1 {
		t.Fatal("first installation did not enter search, or discarded existing plugin discovery")
	}
	records := store.Snapshot()
	if len(records) != 2 || !slices.ContainsFunc(records, func(record catalog.Record) bool {
		return record.Manifest.ID == "dev.fixture.new" && record.Enabled
	}) {
		t.Fatalf("new plugin was not installed enabled: %+v", records)
	}
}

// writeSearchInstallation 只在新建测试根生成静态版本树，bundle 故意抛错且绝不执行。
func writeSearchInstallation(t *testing.T, root string, record catalog.Record) {
	t.Helper()
	data, err := catalog.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(record.Directory))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		path string
		data []byte
	}{
		{path: filepath.Join(root, record.Manifest.ID, "current.json"), data: data},
		{path: filepath.Join(dir, manifest.Filename), data: value},
		{path: filepath.Join(dir, record.Manifest.Entry), data: []byte(`throw new Error("discovery must never execute bundle");`)},
	} {
		if err := os.WriteFile(file.path, file.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPluginSearchStartupAndLateApplicationScan 驱动正式组合入口，延迟扫描不覆盖插件结果。
func TestPluginSearchStartupAndLateApplicationScan(t *testing.T) {
	requireWindowsStore(t)
	root := t.TempDir()
	record := pluginSearchRecord(t, hostTestPluginID, true)
	writeSearchInstallation(t, root, record)
	disabled := pluginSearchRecord(t, "dev.fixture.disabled", false)
	disabled.Manifest.Name = "禁用示例"
	writeSearchInstallation(t, root, disabled)
	ready := make(chan struct{}, 1)
	continueScan, continueIcons := make(chan struct{}), make(chan struct{})
	iconReady := make(chan struct{}, 1)
	opened := make(chan search.Entry, 1)
	load := func(ctx context.Context) ([]search.Entry, error) {
		ready <- struct{}{}
		select {
		case <-continueScan:
			return []search.Entry{{ID: "app:editor", Title: "Editor", Kind: search.Application}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	icons := func(ctx context.Context, entries []search.Entry) []search.Entry {
		iconReady <- struct{}{}
		select {
		case <-continueIcons:
			next := slices.Clone(entries)
			next[0].IconDataURI = "data:image/png;base64,AAAA"
			return next
		case <-ctx.Done():
			return nil
		}
	}
	host := New(nil, load, icons, func(entry search.Entry) error {
		opened <- entry
		return nil
	}, nil, installflow.Options{
		Policy: installflow.DefaultPolicy(),
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			return install.OpenStore(ctx, root)
		},
	})
	app := nsgotest.StartApp(t, func(cx *core.Scope) { host.start(t.Context(), cx) }, testDesktopEnvironment())
	panel := launcherPanel(t, app)
	panel.Type("id:launcher-query", "时间")
	panel.WaitFor("role:option 时间工具", 3*time.Second)
	panel.Press("id:launcher-results >> role:option 时间工具")
	// 运行入口在隔离夹具中执行 throw 入口，固定错误正文仍允许返回搜索继续。
	panel.WaitFor("id:plugin-runtime-error", 3*time.Second)
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)
	select {
	case entry := <-opened:
		t.Fatalf("plugin was delegated to platform opener: %+v", entry)
	default:
	}
	if !panel.WindowState().Visible {
		t.Fatal("blocked plugin result hid launcher")
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("application scan did not start")
	}
	close(continueScan)
	select {
	case <-iconReady:
	case <-time.After(time.Second):
		t.Fatal("icon scan did not start")
	}
	panel.WaitFor("role:option 时间工具", time.Second)
	panel.Key("Escape")
	panel.Type("id:launcher-query", "Editor")
	panel.WaitFor("role:option Editor", time.Second)
	close(continueIcons)
	// 应用结果已出现即可证明应用索引晚到没有覆盖插件；图标补充沿用独立适配器测试。
	panel.Find("role:option Editor")
	panel.Key("Escape")
	panel.Type("id:launcher-query", "时间")
	panel.WaitFor("role:option 时间工具", time.Second)
	panel.Key("Escape")
	panel.Type("id:launcher-query", "禁用示例")
	panel.WaitFor("id:launcher-empty", time.Second)
	panel.Key("Escape")
	// 点击已启用插件即成功发起运行并进入最近使用；正文随后报错不撤销记录。
	// 禁用记录仍不参与搜索，这里确认清空查询后可再次从最近使用打开该插件。
	panel.WaitFor("role:option 时间工具", time.Second)
	panel.Type("id:launcher-query", "Editor")
	panel.Key("Enter")
	select {
	case entry := <-opened:
		if entry.ID != "app:editor" {
			t.Fatalf("platform opener = %+v", entry)
		}
	default:
		t.Fatal("normal application opening regressed")
	}
}

// TestPluginSearchEntriesMultiEntry 验证清单多入口生成独立搜索结果且共享插件单例标记。
func TestPluginSearchEntriesMultiEntry(t *testing.T) {
	record := pluginSearchRecord(t, hostTestPluginID, true)
	record.Manifest.Singleton = true
	record.Manifest.Entries = []manifest.Entry{
		{Code: "clock", Title: "时钟面板", Keywords: []string{"时间"}},
		{Code: "countdown", Title: "倒计时", Keywords: []string{"计时"}},
		{Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone},
		{Code: "dynamic", Title: "动态入口", MainPush: true},
		{Code: "migrate", Title: "数据迁移", Mode: manifest.EntryModeNone},
		{Code: "url", Title: "打开网址", Type: "regex", Regex: `^https?://`},
		{Code: "text", Title: "处理文本", Type: "over"},
		{Code: "image", Title: "识别截图", Type: "img"},
	}
	record.Manifest.DataSchemaVersion = 1
	record.Manifest.DataMigrationEntry = "migrate"
	record.Manifest.Capabilities = []string{"plugin.storage"}
	entries, err := pluginSearchEntries([]catalog.Record{record})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("入口数量 = %d，期望 3", len(entries))
	}
	byID := make(map[string]search.Entry, len(entries))
	for _, entry := range entries {
		byID[entry.ID] = entry
	}
	wantIDs := []string{
		"plugin:" + hostTestPluginID + "#clock",
		"plugin:" + hostTestPluginID + "#countdown",
		"plugin:" + hostTestPluginID + "#quick",
	}
	for _, want := range wantIDs {
		entry, ok := byID[want]
		if !ok || entry.Kind != search.Plugin || !entry.Singleton {
			t.Fatalf("入口 %q = %+v, %v", want, entry, ok)
		}
	}
	if !byID[wantIDs[2]].RunWithoutUI {
		t.Fatalf("无界面入口元数据未传到搜索项：%+v", byID[wantIDs[2]])
	}
	idx := search.NewIndex(entries)
	matched := idx.Match("倒计时")
	if len(matched) != 1 || matched[0].ID != wantIDs[1] {
		t.Fatalf("倒计时匹配 = %+v", matched)
	}
	if matched := idx.Match(hostTestPluginID); len(matched) != 3 {
		t.Fatalf("插件 ID 应匹配全部入口，实际 %+v", matched)
	}
}

func TestPluginEntryDataBindsNoUIModeToManifest(t *testing.T) {
	t.Parallel()

	record := pluginSearchRecord(t, hostTestPluginID, true)
	record.Manifest.Entries = []manifest.Entry{{
		Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone,
	}}
	entry := search.Entry{
		ID: "plugin:" + hostTestPluginID + "#quick", Kind: search.Plugin, RunWithoutUI: true,
	}
	payload, err := pluginEntryData(record, entry)
	if err != nil || !payload.runWithoutUI || payload.code != "quick" {
		t.Fatalf("pluginEntryData() = %+v, %v", payload, err)
	}
	entry.RunWithoutUI = false
	if _, err := pluginEntryData(record, entry); err == nil {
		t.Fatal("清单与搜索项模式不匹配时仍允许执行")
	}
}
