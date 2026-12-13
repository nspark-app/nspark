package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/dynsearch"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// unusedBundleReader 让选项组合校验在读取安装目录前失败。
type unusedBundleReader struct{}

func (unusedBundleReader) ReadBundle(context.Context, string, string, install.BundlePolicy) (install.Bundle, error) {
	return install.Bundle{}, errors.New("bundle reader must not be reached")
}

// TestDynamicSearchOptionsRejectEntryInput 验证动态搜索会话不能混用入口参数。
func TestDynamicSearchOptionsRejectEntryInput(t *testing.T) {
	_, err := New(t.Context(), unusedBundleReader{}, "dev.example.plugin", "tx", Options{
		DynamicSearch: true, EntryCode: "weather",
	})
	if !errors.Is(err, ErrDynamicSearchOptions) {
		t.Fatalf("New() error = %v, want ErrDynamicSearchOptions", err)
	}
}

// waitDynamicPending 等待请求登记完成，避免依赖固定休眠时间。
func waitDynamicPending(t *testing.T, bridge *dynamicSearchBridge, requestID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		bridge.mu.Lock()
		_, ok := bridge.pending[requestID]
		bridge.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("request %q was not registered", requestID)
}

// TestDynamicSearchQueryAndResults 验证查询事件与结果答复按请求 ID 关联。
func TestDynamicSearchQueryAndResults(t *testing.T) {
	bridge := newDynamicSearchBridge()
	request := dynsearch.Query{
		Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(),
		Code: "weather", Type: "text", Query: "北京",
	}
	done := make(chan struct {
		items []dynsearch.Item
		err   error
	}, 1)
	go func() {
		items, err := bridge.query(context.Background(), request)
		done <- struct {
			items []dynsearch.Item
			err   error
		}{items, err}
	}()
	waitDynamicPending(t, bridge, request.RequestID)
	if !bridge.acceptResults(dynsearch.ResultsRequest{
		Version: dynsearch.Version, RequestID: request.RequestID,
		Results: []dynsearch.Item{{ID: "r1", Title: "晴"}},
	}) {
		t.Fatal("acceptResults() = false")
	}
	got := <-done
	if got.err != nil || len(got.items) != 1 || got.items[0].Title != "晴" {
		t.Fatalf("query() = %+v, %v", got.items, got.err)
	}
	// 同一请求不能重复接受。
	if bridge.acceptResults(dynsearch.ResultsRequest{
		Version: dynsearch.Version, RequestID: request.RequestID, Results: []dynsearch.Item{{Title: "雨"}},
	}) {
		t.Fatal("duplicate acceptResults() = true")
	}
}

// TestDynamicSearchIgnoresStaleResults 验证未知请求 ID 不改变任何等待方。
func TestDynamicSearchIgnoresStaleResults(t *testing.T) {
	bridge := newDynamicSearchBridge()
	if bridge.acceptResults(dynsearch.ResultsRequest{
		Version: dynsearch.Version, RequestID: "UNKNOWN", Results: []dynsearch.Item{{Title: "旧"}},
	}) {
		t.Fatal("acceptResults(unknown) = true")
	}
	if bridge.acceptSelectResult(dynsearch.SelectResultRequest{
		Version: dynsearch.Version, RequestID: "UNKNOWN", Enter: true,
	}) {
		t.Fatal("acceptSelectResult(unknown) = true")
	}
}

// TestDynamicSearchTimeoutAndClose 验证超时与会话关闭都会结束等待。
func TestDynamicSearchTimeoutAndClose(t *testing.T) {
	bridge := newDynamicSearchBridge()
	request := dynsearch.Query{Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(), Type: "text", Query: "查询"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := bridge.query(ctx, request); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("query() error = %v, want DeadlineExceeded", err)
	}
	bridge.mu.Lock()
	pending := len(bridge.pending)
	bridge.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending after timeout = %d, want 0", pending)
	}

	closeRequest := dynsearch.Query{Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(), Type: "text", Query: "关闭"}
	done := make(chan error, 1)
	go func() {
		_, err := bridge.query(context.Background(), closeRequest)
		done <- err
	}()
	waitDynamicPending(t, bridge, closeRequest.RequestID)
	bridge.close()
	if err := <-done; !errors.Is(err, ErrDynamicSearchClosed) {
		t.Fatalf("query() after close error = %v", err)
	}
	if _, err := bridge.query(context.Background(), closeRequest); !errors.Is(err, ErrDynamicSearchClosed) {
		t.Fatalf("query() on closed bridge error = %v", err)
	}
}

// TestDynamicSearchSelect 验证选择事件与进入页面的答复。
func TestDynamicSearchSelect(t *testing.T) {
	bridge := newDynamicSearchBridge()
	request := dynsearch.Select{
		Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(),
		Code: "weather", Item: dynsearch.Item{ID: "r1", Title: "晴"},
	}
	done := make(chan bool, 1)
	go func() {
		enter, _ := bridge.selectItem(context.Background(), request)
		done <- enter
	}()
	waitDynamicPending(t, bridge, request.RequestID)
	if !bridge.acceptSelectResult(dynsearch.SelectResultRequest{
		Version: dynsearch.Version, RequestID: request.RequestID, Enter: true,
	}) {
		t.Fatal("acceptSelectResult() = false")
	}
	if enter := <-done; !enter {
		t.Fatal("selectItem() = false, want true")
	}
	// 查询结果不能确认选择请求，反之亦然。
	queryRequest := dynsearch.Query{Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(), Type: "text", Query: "查询"}
	if _, err := bridge.register(t.Context(), queryRequest.RequestID, false); err != nil {
		t.Fatal(err)
	}
	if bridge.acceptSelectResult(dynsearch.SelectResultRequest{
		Version: dynsearch.Version, RequestID: queryRequest.RequestID, Enter: true,
	}) {
		t.Fatal("acceptSelectResult() accepted a query request")
	}
}

func TestDynamicSearchRejectsCanceledRequests(test *testing.T) {
	bridge := newDynamicSearchBridge()
	defer bridge.close()
	ctx, cancel := context.WithCancel(test.Context())
	queryID, selectID := dynsearch.NewRequestID(), dynsearch.NewRequestID()
	if _, err := bridge.register(ctx, queryID, false); err != nil {
		test.Fatal(err)
	}
	if _, err := bridge.register(ctx, selectID, true); err != nil {
		test.Fatal(err)
	}
	cancel()
	if bridge.acceptResults(dynsearch.ResultsRequest{RequestID: queryID}) ||
		bridge.acceptSelectResult(dynsearch.SelectResultRequest{RequestID: selectID, Enter: true}) {
		test.Fatal("取消后仍接受了答复")
	}
	if _, err := bridge.register(ctx, queryID, false); !errors.Is(err, context.Canceled) || len(bridge.pending) != 0 {
		test.Fatalf("已取消的请求不应登记，err=%v, pending=%d", err, len(bridge.pending))
	}
}

// TestDynamicSearchRejectsInvalidRequests 验证宿主构造的请求在发送前校验。
func TestDynamicSearchRejectsInvalidRequests(t *testing.T) {
	bridge := newDynamicSearchBridge()
	tests := []dynsearch.Query{
		{Version: 2, RequestID: "A", Type: "text", Query: "q"},
		{Version: dynsearch.Version, RequestID: "bad id", Type: "text", Query: "q"},
		{Version: dynsearch.Version, RequestID: "A", Code: "Bad", Type: "text", Query: "q"},
		{Version: dynsearch.Version, RequestID: "A", Type: "", Query: "q"},
		{Version: dynsearch.Version, RequestID: "A", Type: "text", Query: string(make([]byte, 5000))},
	}
	for _, request := range tests {
		if _, err := bridge.query(context.Background(), request); !errors.Is(err, dynsearch.ErrInvalidRequest) {
			t.Fatalf("query(%+v) error = %v, want ErrInvalidRequest", request, err)
		}
	}
	// 重复请求 ID 在第一个请求等待期间被拒绝。
	first := dynsearch.Query{Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(), Type: "text", Query: "一"}
	go func() { _, _ = bridge.query(context.Background(), first) }()
	waitDynamicPending(t, bridge, first.RequestID)
	if _, err := bridge.query(context.Background(), first); !errors.Is(err, dynsearch.ErrInvalidRequest) {
		t.Fatalf("duplicate query error = %v, want ErrInvalidRequest", err)
	}
	bridge.close()
}

// TestDynamicSearchBridgeCapabilities 验证只放行两个固定 Host 方法。
func TestDynamicSearchBridgeCapabilities(t *testing.T) {
	bridge := newDynamicSearchBridge()
	capabilities := bridge.capabilities()
	if len(capabilities.Host) != 2 ||
		capabilities.Host[0] != dynsearch.ResultsMethod || capabilities.Host[1] != dynsearch.SelectResultMethod {
		t.Fatalf("capabilities = %+v", capabilities)
	}
}
