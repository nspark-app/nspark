package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx/pkg"

	"github.com/nspark-dev/nspark/internal/plugin/dynsearch"
)

var (
	// ErrDynamicSearchUnavailable 表示会话没有启用动态搜索 Host。
	ErrDynamicSearchUnavailable = errors.New("plugin runtime: dynamic search is not enabled")
	// ErrDynamicSearchClosed 表示会话关闭时取消了所有未完成查询。
	ErrDynamicSearchClosed = errors.New("plugin runtime: dynamic search is closed")
	// ErrDynamicSearchOptions 表示动态搜索会话混用了入口参数或输入。
	ErrDynamicSearchOptions = errors.New("plugin runtime: dynamic search cannot be combined with an entry")
)

// dynamicSearchBridge 把 NSGo Host 接到固定的动态搜索 DTO。
//
// 请求 ID 由宿主生成，插件只能回显；pending 只保存尚未超时的请求。闭包与
// 处理器都不向 JS 暴露 Go 对象或任意函数。查询等待发生在调用方 goroutine，
// 不占用图线程；会话关闭会向所有等待方投递关闭错误。
type dynamicSearchBridge struct {
	mu      sync.Mutex
	closed  bool
	host    *core.Host
	pending map[string]*dynamicPending
}

// dynamicPending 是一次查询或选择的唯一等待点；缓冲区让 Host 线程不阻塞。
type dynamicPending struct {
	ctx           context.Context
	selectRequest bool
	replies       chan dynamicReply
}

// dynamicReply 统一查询结果、选择答复和关闭错误。
type dynamicReply struct {
	results  []dynsearch.Item
	selected bool
	err      error
}

// newDynamicSearchBridge 建立只含两个 Host 方法的桥。
func newDynamicSearchBridge() *dynamicSearchBridge {
	bridge := &dynamicSearchBridge{
		host: core.NewHost(), pending: make(map[string]*dynamicPending),
	}
	bridge.host.Handle(dynsearch.ResultsMethod, func(call *core.HostCall) {
		request, err := dynsearch.DecodeResults(call.Data)
		if err != nil {
			call.Reject(fmt.Errorf("%s: %w", dynsearch.InvalidRequestCode, err))
			return
		}
		accepted := bridge.acceptResults(request)
		call.Resolve(dynsearch.ResultsReply{Version: dynsearch.Version, Accepted: accepted})
	})
	bridge.host.Handle(dynsearch.SelectResultMethod, func(call *core.HostCall) {
		request, err := dynsearch.DecodeSelectResult(call.Data)
		if err != nil {
			call.Reject(fmt.Errorf("%s: %w", dynsearch.InvalidRequestCode, err))
			return
		}
		accepted := bridge.acceptSelectResult(request)
		call.Resolve(dynsearch.SelectReply{Version: dynsearch.Version, Accepted: accepted})
	})

	return bridge
}

// QueryDynamicSearch 发送一次 mainPush 查询并等待插件答复。
//
// 调用方应使用带超时的 context；插件未注册监听、返回错误或会话关闭都会以
// 错误结束，不会阻塞静态搜索。结果仍须由调用方按请求序号确认没有过期。
func (s *Session) QueryDynamicSearch(ctx context.Context, request dynsearch.Query) ([]dynsearch.Item, error) {
	bridge, err := s.dynamicBridge()
	if err != nil {
		return nil, err
	}

	return bridge.query(ctx, request)
}

// SelectDynamicSearch 通知插件用户选择了某次查询的结果，并等待是否进入页面。
func (s *Session) SelectDynamicSearch(ctx context.Context, request dynsearch.Select) (bool, error) {
	bridge, err := s.dynamicBridge()
	if err != nil {
		return false, err
	}

	return bridge.selectItem(ctx, request)
}

// dynamicBridge 在关闭或未启用时返回稳定错误。
func (s *Session) dynamicBridge() (*dynamicSearchBridge, error) {
	if s == nil || s.done == nil {
		return nil, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dynamicSearch == nil {
		return nil, ErrDynamicSearchUnavailable
	}
	if s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed {
		return nil, ErrDynamicSearchClosed
	}

	return s.dynamicSearch, nil
}

// query 登记请求、发送事件并等待插件答复；ctx 取消或会话关闭时返回错误。
func (b *dynamicSearchBridge) query(ctx context.Context, request dynsearch.Query) ([]dynsearch.Item, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateDynamicQuery(request); err != nil {
		return nil, err
	}
	pending, err := b.register(ctx, request.RequestID, false)
	if err != nil {
		return nil, err
	}
	defer b.forget(request.RequestID, pending)
	if err := b.host.Send(dynsearch.QueryEvent, request); err != nil {
		return nil, fmt.Errorf("plugin runtime: send dynamic query: %w", err)
	}

	select {
	case reply := <-pending.replies:
		return reply.results, reply.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// selectItem 通知插件用户选择了某次查询的结果，并等待是否进入页面的答复。
func (b *dynamicSearchBridge) selectItem(ctx context.Context, request dynsearch.Select) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateDynamicSelect(request); err != nil {
		return false, err
	}
	pending, err := b.register(ctx, request.RequestID, true)
	if err != nil {
		return false, err
	}
	defer b.forget(request.RequestID, pending)
	if err := b.host.Send(dynsearch.SelectEvent, request); err != nil {
		return false, fmt.Errorf("plugin runtime: send dynamic select: %w", err)
	}

	select {
	case reply := <-pending.replies:
		return reply.selected, reply.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// register 在发送事件前占住请求 ID；重复 ID 或已关闭时失败。
func (b *dynamicSearchBridge) register(ctx context.Context, requestID string, selectRequest bool) (*dynamicPending, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.closed {
		return nil, ErrDynamicSearchClosed
	}
	if _, exists := b.pending[requestID]; exists {
		return nil, fmt.Errorf("%w: request %q is already pending", dynsearch.ErrInvalidRequest, requestID)
	}
	pending := &dynamicPending{ctx: ctx, selectRequest: selectRequest, replies: make(chan dynamicReply, 1)}
	b.pending[requestID] = pending

	return pending, nil
}

// forget 只移除仍由本次请求占用的登记，避免迟到答复误删新请求。
func (b *dynamicSearchBridge) forget(requestID string, pending *dynamicPending) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[requestID] == pending {
		delete(b.pending, requestID)
	}
}

// acceptResults 接受一次查询结果；请求已过期或类型不符时返回 false。
func (b *dynamicSearchBridge) acceptResults(request dynsearch.ResultsRequest) bool {
	b.mu.Lock()
	pending := b.take(request.RequestID, false)
	b.mu.Unlock()
	if pending == nil {
		return false
	}
	pending.replies <- dynamicReply{results: request.Results}

	return true
}

// acceptSelectResult 接受一次选择答复；请求已过期或类型不符时返回 false。
func (b *dynamicSearchBridge) acceptSelectResult(request dynsearch.SelectResultRequest) bool {
	b.mu.Lock()
	pending := b.take(request.RequestID, true)
	b.mu.Unlock()
	if pending == nil {
		return false
	}
	pending.replies <- dynamicReply{selected: request.Enter}

	return true
}

// take 取出并删除匹配类型的待完成请求；调用方持有 b.mu。
func (b *dynamicSearchBridge) take(requestID string, selectRequest bool) *dynamicPending {
	pending := b.pending[requestID]
	if pending == nil || pending.selectRequest != selectRequest {
		return nil
	}
	delete(b.pending, requestID)
	// 等待方可能还没执行 defer 清理，此时也不能把已取消的请求报告为已接受。
	if pending.ctx.Err() != nil {
		return nil
	}

	return pending
}

// close 拒绝所有等待方；重复关闭无副作用。
func (b *dynamicSearchBridge) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	pending := b.pending
	b.pending = make(map[string]*dynamicPending)
	b.mu.Unlock()

	for _, request := range pending {
		request.replies <- dynamicReply{err: ErrDynamicSearchClosed}
	}
}

// capabilities 返回精确的 Host 方法集合，不使用通配或父 Host 继承。
func (b *dynamicSearchBridge) capabilities() *pkg.Capabilities {
	return &pkg.Capabilities{Host: []string{dynsearch.ResultsMethod, dynsearch.SelectResultMethod}}
}

// validateDynamicQuery 校验宿主构造的查询事件；错误不回显查询正文。
func validateDynamicQuery(request dynsearch.Query) error {
	if request.Version != dynsearch.Version {
		return fmt.Errorf("%w: unsupported version %d", dynsearch.ErrInvalidRequest, request.Version)
	}
	if !dynsearch.ValidRequestID(request.RequestID) {
		return fmt.Errorf("%w: invalid request id", dynsearch.ErrInvalidRequest)
	}
	if !dynsearch.ValidCode(request.Code) || !dynsearch.ValidQuery(request.Query) {
		return fmt.Errorf("%w: invalid query", dynsearch.ErrInvalidRequest)
	}
	if request.Type == "" || len(request.Type) > 16 {
		return fmt.Errorf("%w: invalid entry type", dynsearch.ErrInvalidRequest)
	}

	return nil
}

// validateDynamicSelect 校验宿主构造的选择事件。
func validateDynamicSelect(request dynsearch.Select) error {
	if request.Version != dynsearch.Version {
		return fmt.Errorf("%w: unsupported version %d", dynsearch.ErrInvalidRequest, request.Version)
	}
	if !dynsearch.ValidRequestID(request.RequestID) {
		return fmt.Errorf("%w: invalid request id", dynsearch.ErrInvalidRequest)
	}
	if !dynsearch.ValidCode(request.Code) || request.Item.Title == "" {
		return fmt.Errorf("%w: invalid selection", dynsearch.ErrInvalidRequest)
	}

	return nil
}
