package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/dynsearch"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

const (
	// dynamicSearchDebounce 合并连续输入，避免每个按键都启动一次隐藏会话查询。
	dynamicSearchDebounce = 300 * time.Millisecond
	// dynamicSearchTimeout 是单次查询或选择的最长等待时间；超时只影响该入口。
	dynamicSearchTimeout = 3 * time.Second
	// dynamicSessionOpenTimeout 限制隐藏会话读取固定版本与创建沙箱的时间。
	dynamicSessionOpenTimeout = 10 * time.Second
	// dynamicSessionIdle 是隐藏会话在无查询后保留的时间；到期释放原生窗口与脚本运行时。
	dynamicSessionIdle = 5 * time.Minute
	// dynamicMaxCandidates 限制一次查询并行启动的 mainPush 入口数量。
	dynamicMaxCandidates = 4
)

var (
	// errDynamicSearchUnavailable 表示宿主未接线动态搜索。
	errDynamicSearchUnavailable = errors.New("app: dynamic search is unavailable")
	// errDynamicSearchSession 表示结果所属的隐藏会话已释放或尚未就绪。
	errDynamicSearchSession = errors.New("app: dynamic search session is unavailable")
)

// dynamicQuerySession 是动态搜索协调器需要的最小运行时能力。
// 真实实现由 *pluginruntime.Session 提供；测试可注入不执行脚本的假会话。
type dynamicQuerySession interface {
	pluginSession
	QueryDynamicSearch(context.Context, dynsearch.Query) ([]dynsearch.Item, error)
	SelectDynamicSearch(context.Context, dynsearch.Select) (bool, error)
}

// dynamicSearchOptions 组装隐藏会话池与查询所需的应用回调。
type dynamicSearchOptions struct {
	Log *slog.Logger
	// Open 在后台读取固定已安装版本并建立启用动态搜索 Host 的会话。
	Open func(ctx context.Context, id, transactionID string) (pluginSession, error)
	// Mount 在图线程把会话挂到隐藏窗口；nil 时 只运行脚本，不创建原生窗口（测试）。
	Mount func(pluginSession) (*core.Window, error)
	// Records 返回当前已发布的安装快照；只读取 enabled 记录中的 mainPush 入口。
	Records func() []catalog.Record
	// Grants 返回用户已授予的能力集合；nil 时沿用安装确认的全部声明。
	Grants func(id string, declared []string) []string
	// Enter 在插件要求进入页面时打开该插件的入口 UI。
	Enter func(search.Entry) error
}

// dynamicSession 是某个插件 ID 的隐藏会话及其闲置释放路径。
// 所有字段只在图线程读写；查询等待在调用方 goroutine 中完成。
type dynamicSession struct {
	id            string
	transactionID string
	loading       bool
	session       dynamicQuerySession
	window        *core.Window
	idleStop      func() bool
	// cancel 结束会话的完整生命周期 context；不能在 New 返回后立即调用。
	cancel context.CancelFunc
}

// dynamicCandidate 是一条参与本次查询的 mainPush 入口及其安装快照。
type dynamicCandidate struct {
	record  catalog.Record
	feature manifest.Entry
}

// dynamicRun 跟踪一次已提交查询的候选与到达顺序。
type dynamicRun struct {
	sequence   uint64
	query      string
	order      []string
	candidates map[string]dynamicCandidate
	results    map[string][]search.Entry
	issued     map[string]bool
	done       map[string]bool
	// 每个入口先等待查询，结果发布后才允许选择，两者不会同时占用同一键。
	pending   map[string]context.CancelFunc
	selecting string
}

func (run *dynamicRun) cancel(key string) {
	if cancel := run.pending[key]; cancel != nil {
		cancel()
		delete(run.pending, key)
	}
	if run.selecting == key {
		run.selecting = ""
	}
}

// dynamicSearchHost 协调 mainPush 隐藏会话、查询去抖、过期丢弃与结果发布。
// 只在图线程调用公开方法；后台只负责会话创建与单次查询等待。
type dynamicSearchHost struct {
	cx     *core.Scope
	parent context.Context
	log    *slog.Logger
	open   func(context.Context, string, string) (pluginSession, error)
	mount  func(pluginSession) (*core.Window, error)
	// records/grants/enter 由图线程读取；nil 时对应能力不可用。
	records func() []catalog.Record
	grants  func(string, []string) []string
	enter   func(search.Entry) error

	entries *core.Signal[[]search.Entry]
	// sessions 只保存已启用、事务已固定的隐藏会话；关闭时先移除再释放。
	sessions map[string]*dynamicSession

	guard    dynsearch.Guard
	run      *dynamicRun
	debounce func() bool
}

// newDynamicSearchHost 创建协调器；entries 信号让启动器在异步结果到达时重算。
func newDynamicSearchHost(cx *core.Scope, options dynamicSearchOptions) *dynamicSearchHost {
	// 在图线程创建宿主时获取应用上下文，后台查询不再读取当前控件作用域。
	return &dynamicSearchHost{
		cx: cx, parent: cx.Context(), log: options.Log, open: options.Open, mount: options.Mount,
		records: options.Records, grants: options.Grants, enter: options.Enter,
		entries:  core.NewSignalFunc[[]search.Entry](cx, nil, nil),
		sessions: make(map[string]*dynamicSession),
	}
}

// SetQuery 在已提交查询变化时重置去抖与结果；空查询立即清除动态条目。
func (d *dynamicSearchHost) SetQuery(text string) {
	if d == nil || d.cx == nil || d.cx.Disposed() {
		return
	}
	text = strings.TrimSpace(text)
	if d.debounce != nil {
		d.debounce()
		d.debounce = nil
	}
	d.clearRun()
	sequence := d.guard.Begin()
	if text == "" {
		return
	}
	d.debounce = d.afterFunc(dynamicSearchDebounce, func() {
		d.debounce = nil
		if !d.guard.Current(sequence) {
			return
		}
		d.start(sequence, text)
	})
}

// 新输入立即取消整轮请求，不等去抖结束。可复用的隐藏会话仍按空闲期限回收。
func (d *dynamicSearchHost) clearRun() {
	if run := d.run; run != nil {
		for key := range run.pending {
			run.cancel(key)
		}
		d.run = nil
	}
	d.publishEntries(nil)
}

// 切换到设置或插件正文会保留原搜索词，但上一页仍在等待的选择不能在返回后生效。
func (d *dynamicSearchHost) cancelSelection() {
	if d == nil || d.run == nil || d.run.selecting == "" {
		return
	}
	key := d.run.selecting
	d.run.cancel(key)
	delete(d.run.results, key)
	d.publish(d.run)
}

// 输入框和结果行会随页面切换销毁，去抖和空闲回收计时器由宿主统一管理。
func (d *dynamicSearchHost) afterFunc(delay time.Duration, callback func()) func() bool {
	var stop func() bool
	d.cx.Run(func() { stop = d.cx.AfterFunc(delay, callback) })
	return stop
}

// Entries 返回当前查询已经到达的动态结果；读取信号让结果区在异步返回时更新。
func (d *dynamicSearchHost) Entries() []search.Entry {
	if d == nil || d.entries == nil {
		return nil
	}
	return d.entries.Get()
}

// ClosePlugin 在插件卸载、禁用或更新前释放隐藏会话并清除相关结果。
func (d *dynamicSearchHost) ClosePlugin(id string) {
	if d == nil {
		return
	}
	d.closeSession(id)
}

// SyncRecords 按安装快照关闭已移除、禁用或事务变化的隐藏会话。
func (d *dynamicSearchHost) SyncRecords(records []catalog.Record) {
	if d == nil || len(d.sessions) == 0 {
		return
	}
	enabled := make(map[string]catalog.Record, len(records))
	for _, record := range records {
		if record.Enabled {
			enabled[record.Manifest.ID] = record
		}
	}
	for id, session := range d.sessions {
		record, ok := enabled[id]
		if ok && record.TransactionID == session.transactionID {
			continue
		}
		d.closeSession(id)
	}
}

// Close 在应用退出时释放所有隐藏会话与在途查询。
func (d *dynamicSearchHost) Close() {
	if d == nil {
		return
	}
	if d.debounce != nil {
		d.debounce()
		d.debounce = nil
	}
	d.guard.Reset()
	d.clearRun()
	for id := range d.sessions {
		d.closeSession(id)
	}
}

// SelectSession 返回产生该结果的隐藏会话，并刷新其闲置期限。
// 调用方必须在图线程取得会话后再到后台等待插件答复。
func (d *dynamicSearchHost) SelectSession(result *search.DynamicResult) (dynamicQuerySession, error) {
	if d == nil || result == nil {
		return nil, errDynamicSearchUnavailable
	}
	session := d.sessions[result.PluginID]
	if session == nil || session.loading || session.session == nil || !d.hasResult(result) {
		return nil, errDynamicSearchSession
	}
	d.touch(session)

	return session.session, nil
}

// 请求 ID 只在产生它的这一轮有效。未提供 item ID 的结果也必须匹配原始载荷。
func (d *dynamicSearchHost) hasResult(result *search.DynamicResult) bool {
	return d.run != nil && slices.ContainsFunc(d.entries.GetUntracked(), func(entry search.Entry) bool {
		return entry.Dynamic != nil && *entry.Dynamic == *result
	})
}

// start 为当前查询收集候选并按插件建立或复用隐藏会话。
func (d *dynamicSearchHost) start(sequence uint64, query string) {
	candidates := d.candidates(query)
	if len(candidates) == 0 {
		return
	}
	run := &dynamicRun{
		sequence: sequence, query: query,
		candidates: make(map[string]dynamicCandidate, len(candidates)),
		results:    make(map[string][]search.Entry),
		issued:     make(map[string]bool),
		done:       make(map[string]bool),
		pending:    make(map[string]context.CancelFunc),
	}
	for _, candidate := range candidates {
		key := dynamicCandidateKey(candidate.record.Manifest.ID, candidate.feature.Code)
		if _, exists := run.candidates[key]; exists {
			continue
		}
		run.order = append(run.order, key)
		run.candidates[key] = candidate
	}
	d.run = run
	d.dispatch(run)
}

// dispatch 为尚未发出的候选启动查询；加载中的会话在就绪后再次进入。
func (d *dynamicSearchHost) dispatch(run *dynamicRun) {
	if run == nil || run != d.run || !d.guard.Current(run.sequence) {
		return
	}
	for _, key := range run.order {
		if run.issued[key] || run.done[key] {
			continue
		}
		candidate := run.candidates[key]
		session := d.session(candidate.record)
		if session == nil {
			if d.loading(candidate.record.Manifest.ID) {
				continue
			}
			// 会话不可用：只丢弃该入口，静态搜索与其他插件仍正常。
			run.done[key] = true
			d.publish(run)
			continue
		}
		run.issued[key] = true
		d.touch(d.sessions[candidate.record.Manifest.ID])
		ctx, cancel := context.WithTimeout(d.parent, dynamicSearchTimeout)
		run.pending[key] = cancel
		go d.queryCandidate(ctx, run, key, candidate, session)
	}
}

// queryCandidate 在后台等待单次动态查询，并把结果交回图线程。
func (d *dynamicSearchHost) queryCandidate(ctx context.Context, run *dynamicRun, key string, candidate dynamicCandidate, session dynamicQuerySession) {
	requestID := dynsearch.NewRequestID()
	items, err := session.QueryDynamicSearch(ctx, dynsearch.Query{
		Version: dynsearch.Version, RequestID: requestID, Code: candidate.feature.Code,
		Type: dynamicEntryType(candidate.feature), Query: run.query,
	})
	if err == nil {
		err = ctx.Err()
	}
	d.cx.Post(func() {
		if d.cx.Disposed() {
			return
		}
		d.queryDone(run, key, candidate, requestID, items, err)
	})
}

// queryDone 只接受当前查询序号的结果；过期结果不覆盖新查询。
func (d *dynamicSearchHost) queryDone(run *dynamicRun, key string, candidate dynamicCandidate, requestID string, items []dynsearch.Item, err error) {
	if run == nil || run != d.run || run.done[key] || !d.guard.Current(run.sequence) {
		return
	}
	run.cancel(key)
	run.done[key] = true
	if err == nil && len(items) > 0 {
		run.results[key] = dynamicResultEntries(candidate, requestID, items)
	}
	d.publish(run)
}

// publish 按候选顺序重建动态条目，避免插件返回顺序改变结果位置。
func (d *dynamicSearchHost) publish(run *dynamicRun) {
	if run == nil || run != d.run || !d.guard.Current(run.sequence) {
		return
	}
	entries := make([]search.Entry, 0)
	for _, key := range run.order {
		entries = append(entries, run.results[key]...)
	}
	d.publishEntries(entries)
}

// publishEntries 统一处理空结果，避免把空切片当成有效动态结果发布。
func (d *dynamicSearchHost) publishEntries(entries []search.Entry) {
	if d == nil || d.entries == nil {
		return
	}
	if len(entries) == 0 {
		entries = nil
	}
	d.entries.Set(entries)
}

// session 返回可查询的会话；缺失时启动后台创建并返回 nil。
func (d *dynamicSearchHost) session(record catalog.Record) dynamicQuerySession {
	if d == nil || d.open == nil {
		return nil
	}
	id := record.Manifest.ID
	existing := d.sessions[id]
	if existing != nil {
		if existing.transactionID != record.TransactionID {
			d.closeSession(id)
		} else if existing.loading {
			return nil
		} else if existing.session != nil {
			return existing.session
		}
	}

	granted := record.Manifest.Capabilities
	if d.grants != nil {
		granted = d.grants(id, record.Manifest.Capabilities)
	}
	// 会话 context 必须活到释放为止；New 读取完成后不能立即取消。
	ctx, cancel := context.WithCancel(d.parent)
	ctx = context.WithValue(ctx, grantedCapabilitiesContextKey{}, granted)
	session := &dynamicSession{
		id: id, transactionID: record.TransactionID, loading: true, cancel: cancel,
	}
	d.sessions[id] = session
	go func() {
		// 只限制读取与创建阶段；成功后取消定时器，保留生命周期 context。
		timeout := time.AfterFunc(dynamicSessionOpenTimeout, cancel)
		opened, err := d.open(ctx, id, record.TransactionID)
		if !timeout.Stop() || ctx.Err() != nil {
			if opened != nil {
				opened.Close()
				opened = nil
			}
			err = context.Cause(ctx)
		}
		d.cx.Post(func() {
			if d.cx.Disposed() {
				cancel()
				if opened != nil {
					opened.Close()
				}
				return
			}
			d.sessionOpened(session, opened, err)
		})
	}()

	return nil
}

// sessionOpened 在图线程接收会话，校验接口后挂载隐藏窗口。
func (d *dynamicSearchHost) sessionOpened(session *dynamicSession, opened pluginSession, err error) {
	if d.sessions[session.id] != session {
		// 加载期间被卸载、禁用或替换：迟到的会话必须立即释放。
		if opened != nil {
			opened.Close()
		}
		return
	}
	query, ok := opened.(dynamicQuerySession)
	if err != nil || opened == nil || !ok {
		if opened != nil {
			opened.Close()
		}
		d.removeSession(session)
		return
	}
	var window *core.Window
	if d.mount != nil {
		window, err = d.mount(opened)
	}
	if err != nil {
		opened.Close()
		d.removeSession(session)
		if d.log != nil {
			d.log.Debug("动态搜索隐藏窗口不可用", "plugin", session.id)
		}
		return
	}
	session.session = query
	session.window = window
	session.loading = false
	d.touch(session)
	go func() {
		<-opened.Done()
		d.cx.Post(func() {
			if d.cx.Disposed() {
				return
			}
			d.sessionEnded(session, opened)
		})
	}()
	d.dispatch(d.run)
}

// sessionEnded 在插件脚本自行结束时移除会话并让候选等待结束。
func (d *dynamicSearchHost) sessionEnded(session *dynamicSession, opened pluginSession) {
	if d.sessions[session.id] != session || session.session != opened {
		return
	}
	d.removeSession(session)
}

// loading 报告指定插件是否正在后台创建隐藏会话。
func (d *dynamicSearchHost) loading(id string) bool {
	session := d.sessions[id]
	return session != nil && session.loading
}

// touch 重置闲置期限；到期只释放该插件的隐藏会话。
func (d *dynamicSearchHost) touch(session *dynamicSession) {
	if session == nil {
		return
	}
	if session.idleStop != nil {
		session.idleStop()
	}
	session.idleStop = d.afterFunc(dynamicSessionIdle, func() {
		session.idleStop = nil
		if d.sessions[session.id] != session {
			return
		}
		d.closeSession(session.id)
	})
}

// closeSession 释放会话与隐藏窗口；加载中的会话由迟到回调自行关闭。
func (d *dynamicSearchHost) closeSession(id string) {
	session := d.sessions[id]
	if session == nil {
		return
	}
	d.removeSession(session)
}

// removeSession 只移除仍由该实例占用的登记，避免关闭新会话。
func (d *dynamicSearchHost) removeSession(session *dynamicSession) {
	if d.sessions[session.id] != session {
		return
	}
	delete(d.sessions, session.id)
	if session.idleStop != nil {
		session.idleStop()
		session.idleStop = nil
	}
	if session.session != nil {
		session.session.Close()
	}
	if session.window != nil {
		session.window.Close()
		session.window = nil
	}
	if session.cancel != nil {
		session.cancel()
		session.cancel = nil
	}
	// 一个插件的所有入口共用会话。标记本轮结束，避免其他会话就绪时再次加载，
	// 并拒绝已发出查询的迟到结果。新事务和其他插件仍可正常发布。
	if run := d.run; run != nil {
		changed := false
		for key, candidate := range run.candidates {
			if candidate.record.Manifest.ID != session.id || candidate.record.TransactionID != session.transactionID {
				continue
			}
			run.cancel(key)
			run.done[key] = true
			if len(run.results[key]) != 0 {
				delete(run.results, key)
				changed = true
			}
		}
		if changed {
			d.publish(run)
		}
	}
}

// candidates 返回本次查询的 mainPush 入口；标题或关键词需出现在查询文本中。
func (d *dynamicSearchHost) candidates(query string) []dynamicCandidate {
	if d == nil || d.records == nil {
		return nil
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	candidates := make([]dynamicCandidate, 0, dynamicMaxCandidates)
	for _, record := range d.records() {
		if !record.Enabled {
			continue
		}
		for _, feature := range record.Manifest.Entries {
			if record.Manifest.IsDataMigrationEntry(feature.Code) ||
				!feature.MainPush || !dynamicCommandMatches(feature, query) {
				continue
			}
			candidates = append(candidates, dynamicCandidate{record: record.Clone(), feature: feature})
			if len(candidates) >= dynamicMaxCandidates {
				return candidates
			}
		}
	}

	return candidates
}

// dynamicCommandMatches 用入口标题或关键词判断 mainPush 命令是否被查询命中。
func dynamicCommandMatches(feature manifest.Entry, query string) bool {
	query = strings.TrimSpace(query)
	if feature.Type == "over" {
		feature.MainPush = false
		return (feature.MaxLength == 0 || utf8.RuneCountInString(query) <= feature.MaxLength) && feature.MatchesText(query)
	}
	if feature.Type == "regex" {
		feature.MainPush = false
		return feature.MatchesRegex(query)
	}
	lowerQuery := strings.ToLower(query)
	terms := make([]string, 0, len(feature.Keywords)+1)
	terms = append(terms, feature.Title)
	terms = append(terms, feature.Keywords...)
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if term != "" && strings.Contains(lowerQuery, term) {
			return true
		}
	}

	return false
}

// dynamicCandidateKey 为同一插件内的入口 code 生成稳定候选键。
func dynamicCandidateKey(id, code string) string {
	return id + "\x00" + code
}

// dynamicEntryType 返回查询事件中的入口类型；缺省按普通文本处理。
func dynamicEntryType(feature manifest.Entry) string {
	if feature.Type == "" {
		return "text"
	}
	return feature.Type
}

// dynamicResultEntries 把插件结果转换为启动器条目，保留查询请求 ID 与原始项载荷。
func dynamicResultEntries(candidate dynamicCandidate, requestID string, items []dynsearch.Item) []search.Entry {
	base := pluginEntryID(candidate.record.Manifest.ID, candidate.feature.Code)
	entries := make([]search.Entry, 0, len(items))
	for index, item := range items {
		itemID := item.ID
		if itemID == "" {
			// 协议允许省略 ID；生成当前响应内稳定的展示用 ID。
			itemID = fmt.Sprintf("item-%d", index)
		}
		entries = append(entries, search.Entry{
			ID:       fmt.Sprintf("%s@%s:%s", base, requestID, itemID),
			Title:    item.Title,
			Subtitle: item.Subtitle,
			Kind:     search.Plugin,
			Icon:     "apps",
			Dynamic: &search.DynamicResult{
				PluginID: candidate.record.Manifest.ID, EntryCode: candidate.feature.Code,
				RequestID: requestID, ItemID: item.ID, Title: item.Title, Subtitle: item.Subtitle,
			},
		})
	}

	return entries
}

// openDynamicResult 通知隐藏会话用户选择了动态结果；答复进入页面时才打开插件。
// 调用发生在图线程；等待插件答复放到后台，避免阻塞宿主。
func (h *launcherHost) openDynamicResult(entry search.Entry) error {
	if h == nil || h.dynamicSearch == nil || h.current == nil {
		return errDynamicSearchUnavailable
	}
	searchHost := h.dynamicSearch
	session, err := searchHost.SelectSession(entry.Dynamic)
	if err != nil {
		return err
	}
	run := searchHost.run
	// 同一响应的所有选项共用请求 ID，等待答复期间不能重复发送选择。
	if run.selecting != "" {
		return nil
	}
	result := *entry.Dynamic
	key := dynamicCandidateKey(result.PluginID, result.EntryCode)
	owner := h.current
	transaction := run.candidates[key].record.TransactionID
	if !h.canSelectDynamic(owner, result.PluginID, transaction) {
		return errDynamicSearchSession
	}
	request := dynsearch.Select{
		Version: dynsearch.Version, RequestID: result.RequestID, Code: result.EntryCode,
		Item: dynsearch.Item{ID: result.ItemID, Title: result.Title, Subtitle: result.Subtitle},
	}
	cx := h.cx
	ctx, cancel := context.WithTimeout(searchHost.parent, dynamicSearchTimeout)
	run.pending[key] = cancel
	run.selecting = key
	go func() {
		enter, err := session.SelectDynamicSearch(ctx, request)
		if err == nil {
			err = ctx.Err()
		}
		cx.Post(func() {
			if searchHost.run != run || run.selecting != key {
				return
			}
			run.cancel(key)
			if !searchHost.hasResult(&result) || !h.canSelectDynamic(owner, result.PluginID, transaction) {
				return
			}
			if err != nil {
				// 失败不能当成插件明确返回 enter:false，也不复用可能收到迟到答复的请求 ID。
				delete(run.results, key)
				searchHost.publish(run)
				if h.log != nil {
					h.log.Debug("动态搜索结果选择失败", "plugin", result.PluginID)
				}
				return
			}
			h.dynamicSelected(&result, enter)
		})
	}()

	return nil
}

func (h *launcherHost) canSelectDynamic(owner *launcherInstance, id, transaction string) bool {
	if h.current != owner || owner.mode.GetUntracked() != panelModeLauncher || !owner.panel.Visible() {
		return false
	}
	record, ok := h.lookup(id)
	return ok && record.Enabled && record.TransactionID == transaction && !h.pluginMigrationActive(id)
}

// dynamicSelected 只应用当前查询的有效选择答复。
func (h *launcherHost) dynamicSelected(result *search.DynamicResult, enter bool) {
	if !enter {
		h.current.panel.Hide()
		return
	}
	// 插件页面沿用当前启动器卡片切换，不先隐藏窗口再重新聚焦。
	ui := search.Entry{
		ID:    pluginEntryID(result.PluginID, result.EntryCode),
		Title: result.Title, Kind: search.Plugin,
		Input: &search.Input{Dynamic: result},
	}
	if h.dynamicSearch.enter == nil {
		return
	}
	if err := h.dynamicSearch.enter(ui); err != nil && h.log != nil {
		h.log.Debug("动态搜索结果无法打开插件页面", "plugin", result.PluginID)
	}
}
