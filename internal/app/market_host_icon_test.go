package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/market"
)

const marketIconTestBaseURL = "https://icons.example"

// 图标用例只构造网络依赖，不启动 NSGo 图线程或 Windows 原生窗口。
// synctest.Wait 等到所有协程阻塞后再断言，不用真实时间猜测请求顺序。
type marketIconTestHarness struct {
	session    *marketSession
	transport  *marketIconTestTransport
	pageCtx    context.Context
	cancelPage context.CancelFunc
}

func newMarketIconTestHarness(t *testing.T) *marketIconTestHarness {
	t.Helper()
	var payload bytes.Buffer
	if err := png.Encode(&payload, image.NewRGBA(image.Rect(0, 0, 4, 2))); err != nil {
		t.Fatal(err)
	}
	transport := &marketIconTestTransport{
		payload: payload.Bytes(),
		status:  http.StatusOK,
		gates:   make(map[string]<-chan struct{}),
		calls:   make(map[string]int),
		aborted: make(map[string]int),
	}
	pageCtx, cancelPage := context.WithCancel(t.Context())
	sessionCtx, cancelSession := context.WithCancel(t.Context())
	return &marketIconTestHarness{
		session: &marketSession{
			ctx:       sessionCtx,
			cancel:    cancelSession,
			client:    &market.Client{HTTPClient: transport},
			iconSlots: make(chan struct{}, 2),
		},
		transport:  transport,
		pageCtx:    pageCtx,
		cancelPage: cancelPage,
	}
}

func (harness *marketIconTestHarness) close() {
	// 失败路径也取消 Resource，确保旧实现的回归用例不会留下阻塞协程。
	harness.cancelPage()
	harness.session.close()
}

type marketIconTestTransport struct {
	mu        sync.Mutex
	payload   []byte
	status    int
	gates     map[string]<-chan struct{}
	calls     map[string]int
	aborted   map[string]int
	active    int
	maxActive int
}

func (transport *marketIconTestTransport) block(path string) func() {
	gate := make(chan struct{})
	transport.mu.Lock()
	transport.gates[path] = gate
	transport.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (transport *marketIconTestTransport) Do(request *http.Request) (*http.Response, error) {
	return transport.RoundTrip(request)
}

func (transport *marketIconTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	path := request.URL.Path
	transport.mu.Lock()
	transport.calls[path]++
	transport.active++
	transport.maxActive = max(transport.maxActive, transport.active)
	gate, status := transport.gates[path], transport.status
	transport.mu.Unlock()
	defer func() {
		transport.mu.Lock()
		transport.active--
		transport.mu.Unlock()
	}()

	if gate != nil {
		select {
		case <-gate:
		case <-request.Context().Done():
			transport.mu.Lock()
			transport.aborted[path]++
			transport.mu.Unlock()
			return nil, request.Context().Err()
		}
	}
	return &http.Response{
		StatusCode:    status,
		Header:        make(http.Header),
		Body:          io.NopCloser(bytes.NewReader(transport.payload)),
		ContentLength: int64(len(transport.payload)),
		Request:       request,
	}, nil
}

type marketIconTestStats struct {
	calls     map[string]int
	aborted   map[string]int
	active    int
	maxActive int
}

func (transport *marketIconTestTransport) stats() marketIconTestStats {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	return marketIconTestStats{
		calls:     maps.Clone(transport.calls),
		aborted:   maps.Clone(transport.aborted),
		active:    transport.active,
		maxActive: transport.maxActive,
	}
}

type marketIconTestResult struct {
	data string
	err  error
}

func startMarketIconTestLoad(session *marketSession, ctx context.Context, path string) <-chan marketIconTestResult {
	result := make(chan marketIconTestResult, 1)
	go func() {
		data, err := session.loadIcon(ctx, marketIconTestBaseURL+path, core.ResourceInfo{})
		result <- marketIconTestResult{data: data, err: err}
	}()
	return result
}

func marketIconTestResultNow(t *testing.T, result <-chan marketIconTestResult, wantErr error) marketIconTestResult {
	t.Helper()
	select {
	case got := <-result:
		if wantErr != nil {
			if !errors.Is(got.err, wantErr) || got.data != "" {
				t.Fatalf("loadIcon() error = %v, data bytes = %d, want %v and no data", got.err, len(got.data), wantErr)
			}
			return got
		}
		if got.err != nil || !strings.HasPrefix(got.data, "data:image/png;base64,") {
			t.Fatalf("loadIcon() error = %v, data bytes = %d, want a PNG data URI", got.err, len(got.data))
		}
		return got
	default:
		t.Fatal("loadIcon() is still blocked after the synchronization barrier")
		return marketIconTestResult{}
	}
}

func marketIconTestStillPending(t *testing.T, result <-chan marketIconTestResult) {
	t.Helper()
	select {
	case got := <-result:
		t.Fatalf("loadIcon() ended before release: error = %v, data bytes = %d", got.err, len(got.data))
	default:
	}
}

func assertMarketIconTestCalls(t *testing.T, transport *marketIconTestTransport, want map[string]int) {
	t.Helper()
	if got := transport.stats().calls; !maps.Equal(got, want) {
		t.Fatalf("network calls = %v, want %v", got, want)
	}
}

func TestMarketSessionIconParallelRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseFirst := harness.transport.block("/first")
		releaseSecond := harness.transport.block("/second")
		first := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		second := startMarketIconTestLoad(harness.session, harness.pageCtx, "/second")

		synctest.Wait()
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/first": 1, "/second": 1})
		if active := harness.transport.stats().active; active != 2 {
			t.Fatalf("active requests = %d, want 2", active)
		}
		releaseFirst()
		releaseSecond()
		synctest.Wait()
		marketIconTestResultNow(t, first, nil)
		marketIconTestResultNow(t, second, nil)
	})
}

func TestMarketSessionIconConcurrencyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseFirst := harness.transport.block("/first")
		releaseSecond := harness.transport.block("/second")
		releaseThird := harness.transport.block("/third")
		first := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		second := startMarketIconTestLoad(harness.session, harness.pageCtx, "/second")
		synctest.Wait()
		third := startMarketIconTestLoad(harness.session, harness.pageCtx, "/third")
		synctest.Wait()
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/first": 1, "/second": 1})
		marketIconTestStillPending(t, third)

		releaseFirst()
		synctest.Wait()
		marketIconTestResultNow(t, first, nil)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/first": 1, "/second": 1, "/third": 1})
		if stats := harness.transport.stats(); stats.active != 2 || stats.maxActive != 2 {
			t.Fatalf("request concurrency = %+v, want active/max 2", stats)
		}
		releaseSecond()
		releaseThird()
		synctest.Wait()
		marketIconTestResultNow(t, second, nil)
		marketIconTestResultNow(t, third, nil)
	})
}

func TestMarketSessionIconSingleflightAndCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseShared := harness.transport.block("/shared")
		releaseOther := harness.transport.block("/other")
		leader := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		waiter := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		other := startMarketIconTestLoad(harness.session, harness.pageCtx, "/other")
		synctest.Wait()
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 1, "/other": 1})
		marketIconTestStillPending(t, waiter)

		releaseShared()
		synctest.Wait()
		first := marketIconTestResultNow(t, leader, nil)
		if got := marketIconTestResultNow(t, waiter, nil); got.data != first.data {
			t.Fatal("same-URL callers received different icons")
		}
		cached, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+"/shared", core.ResourceInfo{})
		if err != nil || cached != first.data {
			t.Fatalf("cached loadIcon() error = %v, same data = %v", err, cached == first.data)
		}
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 1, "/other": 1})
		releaseOther()
		synctest.Wait()
		marketIconTestResultNow(t, other, nil)
	})
}

func TestMarketSessionIconCacheBypassesNetworkSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		cached, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+"/cached", core.ResourceInfo{})
		if err != nil {
			t.Fatal(err)
		}
		releaseFirst := harness.transport.block("/first")
		releaseSecond := harness.transport.block("/second")
		first := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		second := startMarketIconTestLoad(harness.session, harness.pageCtx, "/second")
		synctest.Wait()
		hit := startMarketIconTestLoad(harness.session, harness.pageCtx, "/cached")
		synctest.Wait()
		if got := marketIconTestResultNow(t, hit, nil); got.data != cached {
			t.Fatal("cache hit changed the icon")
		}
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/cached": 1, "/first": 1, "/second": 1})
		releaseFirst()
		releaseSecond()
		synctest.Wait()
		marketIconTestResultNow(t, first, nil)
		marketIconTestResultNow(t, second, nil)
	})
}

func TestMarketSessionIconWaiterCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseShared := harness.transport.block("/shared")
		leader := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		waiterCtx, cancelWaiter := context.WithCancel(harness.pageCtx)
		defer cancelWaiter()
		waiter := startMarketIconTestLoad(harness.session, waiterCtx, "/shared")
		survivor := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		cancelWaiter()
		synctest.Wait()
		marketIconTestResultNow(t, waiter, context.Canceled)
		marketIconTestStillPending(t, leader)
		marketIconTestStillPending(t, survivor)
		if stats := harness.transport.stats(); len(stats.aborted) != 0 || stats.active != 1 {
			t.Fatalf("waiter cancellation changed the shared request: %+v", stats)
		}
		releaseShared()
		synctest.Wait()
		marketIconTestResultNow(t, leader, nil)
		marketIconTestResultNow(t, survivor, nil)
		cached := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		marketIconTestResultNow(t, cached, nil)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 1})
	})
}

func TestMarketSessionIconQueuedCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseFirst := harness.transport.block("/first")
		releaseSecond := harness.transport.block("/second")
		first := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		second := startMarketIconTestLoad(harness.session, harness.pageCtx, "/second")
		synctest.Wait()
		queuedCtx, cancelQueued := context.WithCancel(harness.pageCtx)
		defer cancelQueued()
		queued := startMarketIconTestLoad(harness.session, queuedCtx, "/queued")
		synctest.Wait()
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/first": 1, "/second": 1})
		cancelQueued()
		synctest.Wait()
		marketIconTestResultNow(t, queued, context.Canceled)
		if stats := harness.transport.stats(); len(stats.aborted) != 0 || stats.active != 2 {
			t.Fatalf("queued cancellation changed active requests: %+v", stats)
		}
		releaseFirst()
		releaseSecond()
		synctest.Wait()
		marketIconTestResultNow(t, first, nil)
		marketIconTestResultNow(t, second, nil)
		retry := startMarketIconTestLoad(harness.session, harness.pageCtx, "/queued")
		synctest.Wait()
		marketIconTestResultNow(t, retry, nil)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/first": 1, "/second": 1, "/queued": 1})
	})
}

func TestMarketSessionIconPageCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		releaseShared := harness.transport.block("/shared")
		resourceCtx, cancelResource := context.WithCancel(harness.pageCtx)
		defer cancelResource()
		leader := startMarketIconTestLoad(harness.session, resourceCtx, "/shared")
		synctest.Wait()
		waiter := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		cancelResource()
		synctest.Wait()
		marketIconTestResultNow(t, leader, context.Canceled)
		marketIconTestResultNow(t, waiter, context.Canceled)
		if got := harness.transport.stats().aborted; !maps.Equal(got, map[string]int{"/shared": 1}) {
			t.Fatalf("canceled network requests = %v", got)
		}
		// 发起者的 Resource 结束后共享任务也结束；存活页面可重新发起，不缓存取消错误。
		releaseShared()
		retry := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		marketIconTestResultNow(t, retry, nil)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 2})
	})
}

func TestMarketSessionIconCloseCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		if _, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+"/cached", core.ResourceInfo{}); err != nil {
			t.Fatal(err)
		}
		harness.transport.block("/first")
		harness.transport.block("/second")
		first := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		second := startMarketIconTestLoad(harness.session, harness.pageCtx, "/second")
		synctest.Wait()
		waiter := startMarketIconTestLoad(harness.session, harness.pageCtx, "/first")
		queued := startMarketIconTestLoad(harness.session, harness.pageCtx, "/queued")
		synctest.Wait()
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/cached": 1, "/first": 1, "/second": 1})
		harness.session.close()
		synctest.Wait()
		for _, result := range []<-chan marketIconTestResult{first, second, waiter, queued} {
			marketIconTestResultNow(t, result, context.Canceled)
		}
		if got := harness.transport.stats().aborted; !maps.Equal(got, map[string]int{"/first": 1, "/second": 1}) {
			t.Fatalf("close did not cancel both network requests: %v", got)
		}
		harness.session.iconMu.Lock()
		bytes, entries, pending := harness.session.iconBytes, len(harness.session.icons), len(harness.session.iconSingleflight)
		harness.session.iconMu.Unlock()
		if bytes != 0 || entries != 0 || pending != 0 || len(harness.session.iconSlots) != 0 {
			t.Fatalf("closed icon state: bytes=%d entries=%d pending=%d slots=%d", bytes, entries, pending, len(harness.session.iconSlots))
		}
		closedHit := startMarketIconTestLoad(harness.session, harness.pageCtx, "/cached")
		synctest.Wait()
		marketIconTestResultNow(t, closedHit, context.Canceled)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/cached": 1, "/first": 1, "/second": 1})
		harness.session.close()
	})
}

func TestMarketSessionIconPreCanceledResource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		if _, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+"/cached", core.ResourceInfo{}); err != nil {
			t.Fatal(err)
		}
		harness.cancelPage()
		for _, path := range []string{"/cached", "/new"} {
			data, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+path, core.ResourceInfo{})
			if !errors.Is(err, context.Canceled) || data != "" {
				t.Fatalf("pre-canceled loadIcon(%q): error=%v data bytes=%d", path, err, len(data))
			}
		}
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/cached": 1})
	})
}

func TestMarketSessionIconFailureRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		harness.transport.mu.Lock()
		harness.transport.status = http.StatusNotFound
		harness.transport.mu.Unlock()
		release := harness.transport.block("/shared")
		leader := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		waiter := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		release()
		synctest.Wait()
		marketIconTestResultNow(t, leader, market.ErrFetch)
		marketIconTestResultNow(t, waiter, market.ErrFetch)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 1})
		harness.transport.mu.Lock()
		harness.transport.status = http.StatusOK
		harness.transport.mu.Unlock()
		retry := startMarketIconTestLoad(harness.session, harness.pageCtx, "/shared")
		synctest.Wait()
		marketIconTestResultNow(t, retry, nil)
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/shared": 2})
	})
}

func TestMarketSessionIconCacheBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		extraByte int
		wantSeed  bool
	}{
		{name: "exactly 8 MiB", wantSeed: true},
		{name: "one byte over 8 MiB", extraByte: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				harness := newMarketIconTestHarness(t)
				defer harness.close()
				icon, err := harness.session.loadIcon(harness.pageCtx, marketIconTestBaseURL+"/prime", core.ResourceInfo{})
				if err != nil {
					t.Fatal(err)
				}
				const budget = 8 << 20
				seedURL, nextURL := marketIconTestBaseURL+"/seed", marketIconTestBaseURL+"/next"
				// 直接填充预算边界，避免为了测缓存而下载数万张图；URL 字节也属于缓存。
				seed := strings.Repeat("s", budget-len(seedURL)-len(nextURL)-len(icon)+tc.extraByte)
				harness.session.iconMu.Lock()
				harness.session.icons = map[string]string{seedURL: seed}
				harness.session.iconBytes = len(seedURL) + len(seed)
				harness.session.iconMu.Unlock()
				if _, err := harness.session.loadIcon(harness.pageCtx, nextURL, core.ResourceInfo{}); err != nil {
					t.Fatal(err)
				}
				harness.session.iconMu.Lock()
				var total int
				for endpoint, data := range harness.session.icons {
					total += len(endpoint) + len(data)
				}
				_, hasSeed := harness.session.icons[seedURL]
				accounted := harness.session.iconBytes
				harness.session.iconMu.Unlock()
				if total > budget || accounted != total || hasSeed != tc.wantSeed {
					t.Fatalf("cache bytes=%d accounted=%d has seed=%v, want <=%d and seed=%v", total, accounted, hasSeed, budget, tc.wantSeed)
				}
				assertMarketIconTestCalls(t, harness.transport, map[string]int{"/prime": 1, "/next": 1})
			})
		})
	}
}

func TestMarketSessionIconOversizedEntryNotCached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		endpoint := marketIconTestBaseURL + "/oversized?" + strings.Repeat("x", 8<<20)
		for range 2 {
			if _, err := harness.session.loadIcon(harness.pageCtx, endpoint, core.ResourceInfo{}); err != nil {
				t.Fatal(err)
			}
		}
		harness.session.iconMu.Lock()
		entries, bytes := len(harness.session.icons), harness.session.iconBytes
		harness.session.iconMu.Unlock()
		if entries != 0 || bytes != 0 {
			t.Fatalf("oversized cache entry retained: entries=%d bytes=%d", entries, bytes)
		}
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/oversized": 2})
	})
}

func TestMarketSessionIconResourceDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		harness := newMarketIconTestHarness(t)
		defer harness.close()
		harness.transport.block("/deadline")
		resourceCtx, cancel := context.WithTimeout(harness.pageCtx, time.Second)
		defer cancel()
		_, err := harness.session.loadIcon(resourceCtx, marketIconTestBaseURL+"/deadline", core.ResourceInfo{})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Resource deadline error=%v", err)
		}
		assertMarketIconTestCalls(t, harness.transport, map[string]int{"/deadline": 1})
		if aborted := harness.transport.stats().aborted; !maps.Equal(aborted, map[string]int{"/deadline": 1}) {
			t.Fatalf("Resource deadline did not cancel the active request: %v", aborted)
		}
	})
}
