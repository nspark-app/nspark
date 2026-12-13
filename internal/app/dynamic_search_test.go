package app

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/dynsearch"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

// fakeDynamicQuerySession 记录查询与选择请求，并按入口 code 返回固定结果。
type fakeDynamicQuerySession struct {
	*fakePluginSession
	mu      sync.Mutex
	queries []dynsearch.Query
	selects []dynsearch.Select
	results map[string][]dynsearch.Item
	enter   bool
	err     error
	// gate 非 nil 时阻塞查询，用于构造迟到结果。
	gate <-chan struct{}
}

func newFakeDynamicQuerySession() *fakeDynamicQuerySession {
	return &fakeDynamicQuerySession{
		fakePluginSession: newFakePluginSessionNode(nil),
		results:           make(map[string][]dynsearch.Item),
	}
}

func (f *fakeDynamicQuerySession) QueryDynamicSearch(ctx context.Context, query dynsearch.Query) ([]dynsearch.Item, error) {
	f.mu.Lock()
	f.queries = append(f.queries, query)
	gate := f.gate
	// 结果在查询开始时取快照，迟到的旧查询不会读到之后更新的结果。
	items := slices.Clone(f.results[query.Code])
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()

	return items, err
}

func (f *fakeDynamicQuerySession) SelectDynamicSearch(_ context.Context, request dynsearch.Select) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selects = append(f.selects, request)

	return f.enter, f.err
}

// setGate 设置或解除查询阻塞。
func (f *fakeDynamicQuerySession) setGate(gate <-chan struct{}) {
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
}

// queryCount 返回已收到的查询数量。
func (f *fakeDynamicQuerySession) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

// dynamicHarness 在无头应用作用域中承载动态搜索协调器。
type dynamicHarness struct {
	app     *nsgotest.App
	host    *dynamicSearchHost
	record  catalog.Record
	session *fakeDynamicQuerySession
}

// startDynamicHarness 用单条 mainPush 记录启动协调器，不创建原生隐藏窗口。
func startDynamicHarness(t *testing.T, record catalog.Record) *dynamicHarness {
	t.Helper()
	h := &dynamicHarness{record: record.Clone(), session: newFakeDynamicQuerySession()}
	h.session.results["weather"] = []dynsearch.Item{
		{ID: "beijing", Title: "北京天气", Subtitle: "晴 25°C"},
	}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.host = newDynamicSearchHost(cx, dynamicSearchOptions{
			Open: func(context.Context, string, string) (pluginSession, error) {
				return h.session, nil
			},
			Records: func() []catalog.Record { return []catalog.Record{h.record} },
		})
	}, testDesktopEnvironment())

	return h
}

// waitDynamicEntries 在图线程读取当前动态结果，直到数量达到 want。
func (h *dynamicHarness) waitDynamicEntries(t *testing.T, want int) []search.Entry {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var entries []search.Entry
	for time.Now().Before(deadline) {
		h.app.Post(func() { entries = h.host.Entries() })
		h.app.Settle()
		if len(entries) == want {
			return entries
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("动态结果数量 = %d，期望 %d（查询数 %d）：%+v", len(entries), want, h.session.queryCount(), entries)

	return entries
}

// setQuery 在图线程提交查询并推进去抖定时器；先结算投递再前进时钟。
func (h *dynamicHarness) setQuery(t *testing.T, text string) {
	t.Helper()
	h.app.Post(func() { h.host.SetQuery(text) })
	h.app.Settle()
	// 预留一帧余量：SetQuery 在 Settle 中执行，去抖定时器从该时刻起算。
	h.app.Advance(dynamicSearchDebounce + time.Second)
}

// waitDynamicQueries 等待假会话收到指定数量的查询，避免依赖固定休眠。
func waitDynamicQueries(t *testing.T, session *fakeDynamicQuerySession, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for session.queryCount() < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := session.queryCount(); got != want {
		t.Fatalf("查询数量 = %d，期望 %d", got, want)
	}
}

// dynamicRecord 构造含 mainPush 与普通入口的已启用安装记录。
func dynamicRecord(t *testing.T) catalog.Record {
	t.Helper()
	record := pluginSearchRecord(t, "dev.example.weather", true)
	record.Manifest.Entries = []manifest.Entry{
		{Code: "weather", Title: "天气", Type: "text", MainPush: true, Keywords: []string{"forecast"}},
		{Code: "copy", Title: "复制天气", Type: "text"},
	}

	return record
}

// TestDynamicSearchCandidates 验证只收集启用插件的 mainPush 入口。
func TestDynamicSearchCandidates(t *testing.T) {
	record := dynamicRecord(t)
	record.Manifest.DataSchemaVersion = 1
	record.Manifest.DataMigrationEntry = "migrate"
	record.Manifest.Entries = append(record.Manifest.Entries, manifest.Entry{
		Code: "migrate", Title: "天气迁移", Mode: manifest.EntryModeNone, MainPush: true,
	})
	disabled := record.Clone()
	disabled.Enabled = false
	host := &dynamicSearchHost{records: func() []catalog.Record {
		return []catalog.Record{disabled, record}
	}}

	got := host.candidates("帮我查 天气 北京")
	if len(got) != 1 || got[0].feature.Code != "weather" {
		t.Fatalf("candidates() = %+v", got)
	}
	if candidates := host.candidates("FORECAST"); len(candidates) != 1 {
		t.Fatalf("关键词匹配 candidates() = %+v", candidates)
	}
	if candidates := host.candidates("音乐"); len(candidates) != 0 {
		t.Fatalf("不匹配查询仍产生候选：%+v", candidates)
	}
}

func TestDynamicSearchContentCandidatesPreserveTextCase(t *testing.T) {
	record := dynamicRecord(t)
	record.Manifest.Entries = []manifest.Entry{
		{Code: "over", Title: "文本匹配", Type: "over", MainPush: true, MaxLength: 40, Exclude: "/FOO/"},
		{Code: "regex", Title: "HTTP 匹配", Type: "regex", MainPush: true, Regex: "/^HTTP/"},
	}
	host := &dynamicSearchHost{records: func() []catalog.Record { return []catalog.Record{record} }}

	candidates := host.candidates("HTTP://example.com")
	if len(candidates) != 2 || candidates[0].feature.Code != "over" || candidates[1].feature.Code != "regex" {
		t.Fatalf("大小写敏感 regex 候选 = %+v", candidates)
	}
	if candidates := host.candidates("FOO"); len(candidates) != 0 {
		t.Fatalf("大小写敏感 exclude 未排除文本：%+v", candidates)
	}
	if candidates := host.candidates(strings.Repeat("a", 41)); len(candidates) != 0 {
		t.Fatalf("超过 over maxLength 的文本仍产生候选：%+v", candidates)
	}
}

// TestDynamicSearchCandidateLimit 验证单次查询的候选数量上限。
func TestDynamicSearchCandidateLimit(t *testing.T) {
	record := dynamicRecord(t)
	record.Manifest.Entries = nil
	for index := 0; index < dynamicMaxCandidates+2; index++ {
		record.Manifest.Entries = append(record.Manifest.Entries, manifest.Entry{
			Code: "tool", Title: "工具", MainPush: true,
		})
	}
	host := &dynamicSearchHost{records: func() []catalog.Record {
		return []catalog.Record{record}
	}}

	if got := host.candidates("工具"); len(got) != dynamicMaxCandidates {
		t.Fatalf("candidates() 数量 = %d，期望 %d", len(got), dynamicMaxCandidates)
	}
}

// TestDynamicSearchQueryPublishesResults 验证去抖后查询隐藏会话并发布条目。
func TestDynamicSearchQueryPublishesResults(t *testing.T) {
	h := startDynamicHarness(t, dynamicRecord(t))
	h.setQuery(t, "天气 北京")

	entries := h.waitDynamicEntries(t, 1)
	entry := entries[0]
	if entry.Title != "北京天气" || entry.Subtitle != "晴 25°C" || entry.Kind != search.Plugin {
		t.Fatalf("动态条目 = %+v", entry)
	}
	if entry.Dynamic == nil || entry.Dynamic.PluginID != "dev.example.weather" ||
		entry.Dynamic.EntryCode != "weather" || entry.Dynamic.ItemID != "beijing" ||
		entry.Dynamic.RequestID == "" || entry.ID == "" {
		t.Fatalf("动态载荷 = %+v", entry.Dynamic)
	}
	h.session.mu.Lock()
	queries := slices.Clone(h.session.queries)
	h.session.mu.Unlock()
	if len(queries) != 1 || queries[0].Code != "weather" || queries[0].Query != "天气 北京" ||
		queries[0].Type != "text" || queries[0].RequestID != entry.Dynamic.RequestID {
		t.Fatalf("查询事件 = %+v", queries)
	}
}

// TestDynamicSearchDiscardsStaleResults 验证旧查询的迟到结果不覆盖新查询。
func TestDynamicSearchDiscardsStaleResults(t *testing.T) {
	h := startDynamicHarness(t, dynamicRecord(t))
	// 先建立会话，避免首个查询仍处于加载阶段。
	h.setQuery(t, "天气 预热")
	h.waitDynamicEntries(t, 1)

	gate := make(chan struct{})
	h.session.setGate(gate)
	before := h.session.queryCount()
	h.session.mu.Lock()
	h.session.results["weather"] = []dynsearch.Item{{ID: "old", Title: "旧结果"}}
	h.session.mu.Unlock()
	h.setQuery(t, "天气 旧")
	waitDynamicQueries(t, h.session, before+1)

	h.session.mu.Lock()
	h.session.results["weather"] = []dynsearch.Item{{ID: "new", Title: "新结果"}}
	h.session.mu.Unlock()
	h.setQuery(t, "天气 新")
	waitDynamicQueries(t, h.session, before+2)
	// 同时放行两次查询：旧序号完成得更早也不能覆盖新结果。
	close(gate)

	entries := h.waitDynamicEntries(t, 1)
	if entries[0].Title != "新结果" || entries[0].Dynamic.ItemID != "new" {
		t.Fatalf("新查询结果 = %+v", entries[0])
	}
}

// TestDynamicSearchSelection 验证选择请求携带产生结果的请求与项。
func TestDynamicSearchSelection(t *testing.T) {
	h := startDynamicHarness(t, dynamicRecord(t))
	h.session.mu.Lock()
	h.session.enter = true
	h.session.mu.Unlock()
	h.setQuery(t, "天气")
	entry := h.waitDynamicEntries(t, 1)[0]

	var session dynamicQuerySession
	var err error
	h.app.Post(func() { session, err = h.host.SelectSession(entry.Dynamic) })
	h.app.Settle()
	if err != nil || session == nil {
		t.Fatalf("SelectSession() = %v, %v", session, err)
	}
	enter, err := session.SelectDynamicSearch(t.Context(), dynsearch.Select{
		Version: dynsearch.Version, RequestID: entry.Dynamic.RequestID, Code: entry.Dynamic.EntryCode,
		Item: dynsearch.Item{ID: entry.Dynamic.ItemID, Title: entry.Dynamic.Title},
	})
	if err != nil || !enter {
		t.Fatalf("SelectDynamicSearch() = %v, %v", enter, err)
	}
	h.session.mu.Lock()
	selects := slices.Clone(h.session.selects)
	h.session.mu.Unlock()
	if len(selects) != 1 || selects[0].RequestID != entry.Dynamic.RequestID || selects[0].Item.ID != "beijing" {
		t.Fatalf("选择事件 = %+v", selects)
	}
}

// TestDynamicSearchSyncRecordsClosesSession 验证禁用或更新后释放隐藏会话与结果。
func TestDynamicSearchSyncRecordsClosesSession(t *testing.T) {
	h := startDynamicHarness(t, dynamicRecord(t))
	h.setQuery(t, "天气")
	h.waitDynamicEntries(t, 1)

	updated := h.record.Clone()
	updated.TransactionID = "CCCCCCCCCCCCCCCCCCCCCCCCCC"
	h.app.Post(func() { h.host.SyncRecords([]catalog.Record{updated}) })
	h.app.Settle()
	if entries := h.waitDynamicEntries(t, 0); len(entries) != 0 {
		t.Fatalf("同步记录后仍显示动态结果：%+v", entries)
	}
	select {
	case <-h.session.Done():
	default:
		t.Fatal("事务变化后隐藏会话未关闭")
	}
}

// TestDynamicSearchIdleRelease 验证闲置到期释放隐藏会话并清除结果。
func TestDynamicSearchIdleRelease(t *testing.T) {
	h := startDynamicHarness(t, dynamicRecord(t))
	h.setQuery(t, "天气")
	h.waitDynamicEntries(t, 1)

	h.app.Advance(dynamicSessionIdle + time.Second)
	if entries := h.waitDynamicEntries(t, 0); len(entries) != 0 {
		t.Fatalf("闲置释放后仍显示动态结果：%+v", entries)
	}
	select {
	case <-h.session.Done():
	default:
		t.Fatal("闲置到期后隐藏会话未关闭")
	}
}

// TestDynamicResultEntriesWithoutID 验证省略 ID 的结果仍生成稳定展示条目。
func TestDynamicResultEntriesWithoutID(t *testing.T) {
	candidate := dynamicCandidate{record: dynamicRecord(t), feature: manifest.Entry{Code: "weather"}}
	entries := dynamicResultEntries(candidate, "REQ", []dynsearch.Item{
		{Title: "第一项"},
		{Title: "第二项"},
	})
	if len(entries) != 2 || entries[0].ID == entries[1].ID {
		t.Fatalf("生成条目 = %+v", entries)
	}
	if !strings.Contains(entries[0].ID, "plugin:dev.example.weather#weather@REQ:") {
		t.Fatalf("条目 ID = %q", entries[0].ID)
	}
	if entries[0].Dynamic.ItemID != "" || entries[0].Dynamic.Title != "第一项" {
		t.Fatalf("动态载荷 = %+v", entries[0].Dynamic)
	}
}
