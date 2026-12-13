package runtime

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx/pkg"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

const (
	TitleSearchVersion         = 1
	TitleSearchConfigureMethod = "titleSearch.configure"
	TitleSearchReadMethod      = "titleSearch.read"
	TitleSearchSetTextMethod   = "titleSearch.setText"
	TitleSearchQueryEvent      = "titleSearch.query"
	TitleSearchSubmitEvent     = "titleSearch.submit"
	// 错误码只固定本轮搜索协议，不冻结完整 Host API 或权限模型。
	TitleSearchInvalidRequest = "ERR_TITLE_SEARCH_INVALID_REQUEST"
	TitleSearchClosed         = "ERR_TITLE_SEARCH_CLOSED"
)

var (
	// ErrInvalidTitleSearch 和 ErrTitleSearchBound 约束正式 Session 的绑定时序。
	ErrInvalidTitleSearch = errors.New("plugin runtime: a live title search is required")
	ErrTitleSearchBound   = errors.New("plugin runtime: title search is already bound")
)

// BindTitleSearch 在 Mount 前绑定本次运行独占的搜索。必须在 Search 的图线程调用，
// Search 与 Mount 的 owner 必须属于同一图；调用方每次运行创建新 Search，不能复用。
// 未调用时保持原 sandbox 空 Host 行为；这里只增加精确 UI 方法，不扩大其他能力。
func (s *Session) BindTitleSearch(search *titlesearch.Search) error {
	if s == nil || s.done == nil {
		return ErrClosed
	}
	if search.Closed() {
		return ErrInvalidTitleSearch
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed {
		return ErrClosed
	}
	if s.isBound {
		return ErrAlreadyMounted
	}
	if s.titleSearch != nil || s.dynamicSearch != nil {
		return ErrTitleSearchBound
	}
	bridge, err := newTitleSearchBridge(search, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed
	})
	if err != nil {
		return err
	}
	if s.entry != nil {
		if err := bridge.addEntryBridge(s.entry); err != nil {
			bridge.close()
			return err
		}
	}
	s.titleSearch = bridge
	return nil
}

// titleSearchBridge 不向 JS 注册 Go 对象/任意函数，只将 NSGo Host 接到固定 JSON DTO。
// handlers 在同一图上执行；mu 只保护引用，不跨信号写入/flush 持锁，Close 不等待图线程。
// 预览工具也复用这一窄桥，但不会创建正式运行 Session。
type titleSearchBridge struct {
	mu       sync.Mutex
	isClosed atomic.Bool
	host     *core.Host
	search   *titlesearch.Search
	remove   func()

	capabilityMethods []string
	provided          atomic.Bool

	// 累积关闭标记先于图线程回收，迟到的事件不得进入已关闭 Host。
	sessionClosed func() bool
}

// newPreviewTitleSearchBridge 限制预览源码仅调用标题栏搜索的三种方法。
func newPreviewTitleSearchBridge(search *titlesearch.Search, ownerDisposed func() bool) (*titleSearchBridge, error) {
	return newTitleSearchBridgeWithMethods(search, ownerDisposed, titleSearchMethods())
}

type titleSearchState struct {
	Version int `json:"version"`
	titlesearch.State
}

type titleSearchEvent struct {
	Version int    `json:"version"`
	Text    string `json:"text"`
	Query   string `json:"query"`
}

type titleSearchRequest struct {
	Version     int    `json:"version"`
	Placeholder string `json:"placeholder,omitzero"`
	Visible     *bool  `json:"visible,omitzero"`
	Text        string `json:"text,omitzero"`
}

func newTitleSearchBridge(search *titlesearch.Search, sessionClosed func() bool) (*titleSearchBridge, error) {
	return newTitleSearchBridgeWithMethods(search, sessionClosed, nil)
}

func newTitleSearchBridgeWithMethods(
	search *titlesearch.Search,
	sessionClosed func() bool,
	methods []string,
) (*titleSearchBridge, error) {
	if search == nil || search.Closed() || sessionClosed == nil {
		return nil, ErrInvalidTitleSearch
	}
	b := &titleSearchBridge{
		host: core.NewHost(), search: search, sessionClosed: sessionClosed,
		capabilityMethods: append([]string(nil), methods...),
	}
	remove, err := search.Listen(func(event titlesearch.Event) {
		if b.sessionClosed() {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.isClosed.Load() {
			return
		}
		name := TitleSearchQueryEvent
		if event.Kind == titlesearch.EventSubmit {
			name = TitleSearchSubmitEvent
		}
		// 这里只发送固定的可 JSON 编码 DTO；JS listener 的预算和错误由 NSGo 处理。
		if err := b.host.Send(name, titleSearchEvent{
			Version: TitleSearchVersion, Text: event.Text, Query: event.Query,
		}); err != nil {
			panic(err)
		}
	})
	if err != nil {
		return nil, ErrInvalidTitleSearch
	}
	b.remove = remove
	for _, name := range titleSearchMethods() {
		b.host.Handle(name, b.handle)
	}
	return b, nil
}

// addEntryBridge 把只读入口查询及可选的单例重入事件绑定到同一 Host。
func (b *titleSearchBridge) addEntryBridge(entry *entryBridge) error {
	if b == nil || entry == nil {
		return nil
	}
	if err := entry.attach(b.host); err != nil {
		return err
	}
	if b.capabilityMethods == nil {
		b.capabilityMethods = titleSearchMethods()
	}
	for _, method := range entry.methods() {
		if !slices.Contains(b.capabilityMethods, method) {
			b.capabilityMethods = append(b.capabilityMethods, method)
		}
	}
	return nil
}

func titleSearchMethods() []string {
	return []string{TitleSearchConfigureMethod, TitleSearchReadMethod, TitleSearchSetTextMethod}
}

func (b *titleSearchBridge) capabilities() *pkg.Capabilities {
	methods := b.capabilityMethods
	if methods == nil {
		methods = titleSearchMethods()
	}
	methods = slices.Clone(methods)
	// 每次返回独立 slice；没有通配、文件、网络或 Storage 放行。
	return &pkg.Capabilities{Host: methods}
}

// Provide 将精确 Host 和能力 allow-list 绑定到专属正文作用域。
// owner 应是与 Search 同级的窗口子作用域；销毁窗口时会级联解绑。
func (b *titleSearchBridge) provide(owner *core.Scope) (*core.Scope, error) {
	if b == nil || b.isClosed.Load() || owner == nil || owner.Disposed() || !owner.HasTree() {
		return nil, ErrInvalidTitleSearch
	}
	if !b.provided.CompareAndSwap(false, true) {
		return nil, ErrTitleSearchBound
	}
	owner.Run(func() {
		owner.ProvideAccess(titleSearchAccess{capabilities: b.capabilities()})
		owner.ProvideHost(b.host)
	})
	return owner, nil
}

// MountPreviewWindow 在一次调用内构造稳定搜索 UI、精确 Host 和受限正文。
// window scope 持有 Search/Input，正文 HMR 不重建输入；函数只接受唯一预览 content。
func MountPreviewWindow(
	window *core.Scope,
	placeholder string,
	content func(*core.Scope) core.Node,
	compose func(titleSearch, body core.Node) core.Node,
) (core.Node, error) {
	return MountDevelopmentWindow(window, placeholder, manifest.Entry{}, content, compose)
}

// MountDevelopmentWindow 在热预览的同一个受限 Host 上可选地提供只读入口信息。
func MountDevelopmentWindow(
	window *core.Scope,
	placeholder string,
	entry manifest.Entry,
	content func(*core.Scope) core.Node,
	compose func(titleSearch, body core.Node) core.Node,
) (core.Node, error) {
	if entry.Mode == manifest.EntryModeNone || entry.MainPush || (entry.Type != "" && entry.Type != "text") {
		return nil, ErrInvalidEntryMode
	}
	if window == nil || window.Disposed() || !window.HasTree() || content == nil || compose == nil {
		return nil, ErrInvalidTitleSearch
	}

	var searchOwner, bodyOwner *core.Scope
	window.Run(func() {
		searchOwner = window.Child()
		bodyOwner = window.Child()
	})
	search := titlesearch.New(searchOwner)
	if search == nil {
		searchOwner.Dispose()
		bodyOwner.Dispose()
		return nil, ErrInvalidTitleSearch
	}
	if err := search.Configure(placeholder, true); err != nil {
		searchOwner.Dispose()
		bodyOwner.Dispose()
		return nil, err
	}
	bridge, err := newPreviewTitleSearchBridge(search, func() bool { return window.Disposed() })
	if err != nil {
		searchOwner.Dispose()
		bodyOwner.Dispose()
		return nil, err
	}
	window.Cleanup(func() {
		bridge.Close()
		searchOwner.Dispose()
		bodyOwner.Dispose()
	})
	if entry.Code != "" {
		info := newEntryBridge(nil, entry.Code, entry.Params, nil, false, false)
		window.Cleanup(info.close)
		if err := bridge.addEntryBridge(info); err != nil {
			return nil, err
		}
	}

	var searchNode, bodyNode core.Node
	searchOwner.Run(func() {
		searchNode = search.Node(searchOwner, titlesearch.NodeOptions{
			TestID: "preview-title-search", Label: "搜索预览内容",
		})
	})
	if searchNode == nil {
		bridge.Close()
		searchOwner.Dispose()
		bodyOwner.Dispose()
		return nil, ErrInvalidTitleSearch
	}
	if _, err := bridge.provide(bodyOwner); err != nil {
		bridge.Close()
		searchOwner.Dispose()
		bodyOwner.Dispose()
		return nil, err
	}
	bodyOwner.Run(func() { bodyNode = content(bodyOwner) })
	return compose(searchNode, bodyNode), nil
}

// Close 可从任意 goroutine 调用，不触碰 Search 的图状态。
func (b *titleSearchBridge) Close() { b.close() }

type titleSearchAccess struct {
	capabilities *pkg.Capabilities
}

func (a titleSearchAccess) Allows(request core.AccessRequest) bool {
	return a.capabilities.Allows(request.Permission, request.Resource, request.Method)
}

func (a titleSearchAccess) WebHosts() []string { return a.capabilities.WebHosts() }

// acceptsOwner 在 Mount 图线程校验宿主作用域，防止把另一图的信号交给本 Host。
func (b *titleSearchBridge) acceptsOwner(cx *core.Scope) bool {
	b.mu.Lock()
	search := b.search
	b.mu.Unlock()
	return !b.isClosed.Load() && search.Owns(cx)
}

func (b *titleSearchBridge) handle(call *core.HostCall) {
	b.mu.Lock()
	search := b.search
	b.mu.Unlock()
	if b.isClosed.Load() || b.sessionClosed() || search.Closed() {
		call.Reject(&core.Error{Code: TitleSearchClosed, Message: "title search is closed"})
		return
	}
	request, err := decodeTitleSearchRequest(call.Name, call.Data)
	if err != nil {
		// 不向插件回显 schema 的输入正文或内部错误链。
		call.Reject(&core.Error{Code: TitleSearchInvalidRequest, Message: "invalid title search request"})
		return
	}
	// 结构校验后再次检查，关闭后的迟到请求不能写入（Search 从不换成新实例）。
	if b.isClosed.Load() || b.sessionClosed() {
		call.Reject(&core.Error{Code: TitleSearchClosed, Message: "title search is closed"})
		return
	}
	switch call.Name {
	case TitleSearchConfigureMethod:
		visible := true
		if request.Visible != nil {
			visible = *request.Visible
		}
		err = search.Configure(request.Placeholder, visible)
	case TitleSearchSetTextMethod:
		err = search.SetText(request.Text)
	}
	if err != nil {
		call.Reject(&core.Error{Code: TitleSearchClosed, Message: "title search is closed"})
		return
	}
	state, err := search.Read()
	if err != nil {
		call.Reject(&core.Error{Code: TitleSearchClosed, Message: "title search is closed"})
		return
	}
	call.Resolve(titleSearchState{Version: TitleSearchVersion, State: state})
}

// close 可从任意 goroutine 调用；旧 handler 快照也须经过 closed 检查。
func (b *titleSearchBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.isClosed.Store(true)
	b.search = nil
	remove := b.remove
	b.remove = nil
	b.mu.Unlock()
	for _, name := range titleSearchMethods() {
		b.host.RemoveHandler(name)
	}
	if remove != nil {
		remove()
	}
}

var titleSearchSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	resolved := map[string]*jsonschema.Resolved{}
	for _, method := range titleSearchMethods() {
		properties := map[string]*jsonschema.Schema{
			"version": {Type: "integer", Enum: []any{TitleSearchVersion}},
		}
		required := []string{"version"}
		switch method {
		case TitleSearchConfigureMethod:
			properties["placeholder"] = &jsonschema.Schema{
				Type: "string", MaxLength: jsonschema.Ptr(titlesearch.MaxPlaceholderRunes),
			}
			properties["visible"] = &jsonschema.Schema{Type: "boolean"}
			required = append(required, "placeholder")
		case TitleSearchSetTextMethod:
			properties["text"] = &jsonschema.Schema{
				Type: "string", MaxLength: jsonschema.Ptr(titlesearch.MaxTextRunes),
			}
			required = append(required, "text")
		}
		schema, err := (&jsonschema.Schema{
			Type: "object", Properties: properties, Required: required,
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		}).Resolve(nil)
		if err != nil {
			return nil, err
		}
		resolved[method] = schema
	}
	return resolved, nil
})

func decodeTitleSearchRequest(method string, data any) (titleSearchRequest, error) {
	schemas, err := titleSearchSchemas()
	if err != nil {
		return titleSearchRequest{}, err
	}
	schema := schemas[method]
	if schema == nil {
		return titleSearchRequest{}, core.ErrNoHostHandler
	}
	// NSGo 已做 JSON round-trip；再次使用 v2 编码拒绝宿主侧非法 UTF-8。
	encoded, err := json.Marshal(data)
	if err != nil {
		return titleSearchRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return titleSearchRequest{}, err
	}
	var request titleSearchRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil {
		return titleSearchRequest{}, err
	}
	return request, nil
}
