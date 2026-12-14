package market

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testEntry 返回与 validCatalogJSON 对应的目录条目。
func testEntry() Entry {
	return Entry{
		ID:          "dev.nspark.example",
		Name:        "示例插件",
		Repository:  "nspark-app/plugins",
		Source:      SourceOfficial,
		Release:     Release{Tag: "v1.2.3", Asset: "example-1.2.3.nspp"},
		Version:     "1.2.3",
		Platforms:   []string{"windows"},
		Permissions: []string{"clipboard.read"},
		UpdatedAt:   "2026-12-09T00:00:00Z",
	}
}

func TestDefaultCatalogURLUsesHTTPS(t *testing.T) {
	if err := validateEndpoint(DefaultCatalogURL); err != nil {
		t.Fatalf("DefaultCatalogURL invalid: %v", err)
	}
}

func TestRefreshFetchesAndCaches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/catalog.json" {
			t.Errorf("request path = %q", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Write([]byte(validCatalogJSON))
	}))
	defer server.Close()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cache := &Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	client := &Client{
		CatalogURL: server.URL + "/catalog.json",
		Cache:      cache,
		Now:        func() time.Time { return now },
	}
	snapshot, err := client.Refresh(t.Context())
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if snapshot.Source != SourceOfficial || snapshot.FetchedAt != "2026-12-09T12:00:00Z" ||
		len(snapshot.Plugins) != 1 || snapshot.Plugins[0].Source != SourceOfficial {
		t.Fatalf("Refresh() = %+v", snapshot)
	}
	cached, ok, err := client.LastCache()
	if err != nil || !ok || cached.FetchedAt != snapshot.FetchedAt ||
		len(cached.Plugins) != 1 || cached.Plugins[0].Source != SourceOfficial {
		t.Fatalf("LastCache() = %+v, %v, %v", cached, ok, err)
	}
}

func TestRefreshFallsBackToCache(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Write([]byte(validCatalogJSON))
	}))
	defer good.Close()
	cache := &Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	client := &Client{CatalogURL: good.URL, Cache: cache}
	seed, err := client.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    error
	}{
		{
			name: "服务端错误",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				http.Error(writer, "boom", http.StatusInternalServerError)
			},
			want: ErrFetch,
		},
		{
			name: "目录损坏",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Write([]byte(`{`))
			},
			want: ErrInvalidCatalog,
		},
		{
			name: "缺少插件列表",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Write([]byte(`{"formatVersion":1}`))
			},
			want: ErrInvalidCatalog,
		},
		{
			name: "插件列表为 null",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Write([]byte(`{"formatVersion":1,"plugins":null}`))
			},
			want: ErrInvalidCatalog,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			client := &Client{CatalogURL: server.URL, Cache: cache}
			snapshot, err := client.Refresh(t.Context())
			if !errors.Is(err, tc.want) {
				t.Fatalf("Refresh() error = %v, want %v", err, tc.want)
			}
			if snapshot.FetchedAt != seed.FetchedAt || len(snapshot.Plugins) != 1 {
				t.Fatalf("Refresh() 未返回上一份缓存：%+v", snapshot)
			}
		})
	}
}

func TestRefreshRetriesTransientServerError(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			http.Error(writer, "temporary", http.StatusServiceUnavailable)
			return
		}
		writer.Write([]byte(validCatalogJSON))
	}))
	defer server.Close()
	client := &Client{CatalogURL: server.URL}
	if _, err := client.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestMarketRateLimitCooldown(test *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, fixture := range []struct {
		name                    string
		status                  int
		retry, remaining, reset string
		wait                    time.Duration
	}{
		{name: "请求过多", status: 429, retry: "12", wait: 12 * time.Second},
		{name: "重试日期", status: 403, retry: start.Add(45 * time.Second).Format(http.TimeFormat), wait: 45 * time.Second},
		{name: "配额用尽", status: 403, remaining: "0", reset: strconv.FormatInt(start.Unix()+90, 10), wait: 90 * time.Second},
		{name: "最后一次成功请求", status: 200, remaining: "0", reset: strconv.FormatInt(start.Unix()+30, 10), wait: 30 * time.Second},
		{name: "无期限", status: 429, wait: time.Minute},
		{name: "无效期限", status: 429, retry: "invalid", wait: time.Minute},
		{name: "普通禁止访问", status: 403},
	} {
		test.Run(fixture.name, func(test *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if calls.Add(1) == 1 {
					writer.Header().Set("Retry-After", fixture.retry)
					writer.Header().Set("X-RateLimit-Remaining", fixture.remaining)
					writer.Header().Set("X-RateLimit-Reset", fixture.reset)
					writer.WriteHeader(fixture.status)
				}
				writer.Write([]byte(validCatalogJSON))
			}))
			defer server.Close()
			now := start
			client := &Client{CatalogURL: server.URL, Now: func() time.Time { return now }}
			_, err := client.Refresh(test.Context())
			if errors.Is(err, ErrRateLimited) != (fixture.wait > 0 && fixture.status != 200) ||
				errors.Is(err, ErrFetch) != (fixture.status != 200) {
				test.Fatalf("首次请求错误分类不正确：%v", err)
			}
			if fixture.wait > 0 {
				now = start.Add(fixture.wait - time.Millisecond)
				if _, err := client.Refresh(test.Context()); !errors.Is(err, ErrRateLimited) || calls.Load() != 1 {
					test.Fatalf("冷却期间重复请求：%v，调用 %d 次", err, calls.Load())
				}
			}
			now = start.Add(fixture.wait)
			if _, err := client.Refresh(test.Context()); err != nil || calls.Load() != 2 {
				test.Fatalf("未按时恢复请求：%v，调用 %d 次", err, calls.Load())
			}
		})
	}
}

func TestMarketRateLimitPreservesCacheAndOtherHosts(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	other := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Write([]byte(validCatalogJSON))
	}))
	defer other.Close()
	client := &Client{CatalogURL: other.URL, ReleaseBaseURL: server.URL, Cache: &Cache{Path: filepath.Join(test.TempDir(), "catalog.json")}}
	if _, err := client.Download(test.Context(), testEntry(), test.TempDir()); !errors.Is(err, ErrDownload) || !errors.Is(err, ErrRateLimited) {
		test.Fatalf("未识别下载限流：%v", err)
	}
	seed, err := client.Refresh(test.Context())
	if err != nil {
		test.Fatalf("其他来源被错误限流：%v", err)
	}
	client.CatalogURL = server.URL
	stale, err := client.Refresh(test.Context())
	if !errors.Is(err, ErrRateLimited) || stale.FetchedAt != seed.FetchedAt || len(stale.Plugins) != 1 {
		test.Fatalf("限流时未保留目录缓存：%v %+v", err, stale)
	}
}

func TestRefreshRejectsInsecureEndpoint(t *testing.T) {
	client := &Client{CatalogURL: "http://example.com/catalog.json"}
	if _, err := client.Refresh(t.Context()); !errors.Is(err, ErrFetch) {
		t.Fatalf("Refresh() error = %v, want ErrFetch", err)
	}
}

func TestRefreshWithoutCacheReturnsError(t *testing.T) {
	client := &Client{CatalogURL: "http://127.0.0.1:1/unreachable"}
	if _, err := client.Refresh(t.Context()); !errors.Is(err, ErrFetch) {
		t.Fatalf("Refresh() error = %v, want ErrFetch", err)
	}
	snapshot, ok, err := client.LastCache()
	if err != nil || ok || len(snapshot.Plugins) != 0 {
		t.Fatalf("LastCache() = %+v, %v, %v", snapshot, ok, err)
	}
}

func TestRefreshEnforcesCatalogLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Write([]byte(validCatalogJSON))
	}))
	defer server.Close()
	client := &Client{CatalogURL: server.URL, MaxCatalogBytes: 16}
	if _, err := client.Refresh(t.Context()); !errors.Is(err, ErrFetch) {
		t.Fatalf("Refresh() error = %v, want ErrFetch", err)
	}
}

func TestDownloadWritesAsset(t *testing.T) {
	payload := []byte("nspark package bytes")
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotPath = request.URL.Path
		writer.Write(payload)
	}))
	defer server.Close()

	dir := t.TempDir()
	client := &Client{ReleaseBaseURL: server.URL}
	path, err := client.Download(t.Context(), testEntry(), dir)
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if gotPath != "/nspark-app/plugins/releases/download/v1.2.3/example-1.2.3.nspp" {
		t.Fatalf("request path = %q", gotPath)
	}
	if path != filepath.Join(dir, "example-1.2.3.nspp") {
		t.Fatalf("path = %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(payload) {
		t.Fatalf("asset content = %q", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "example-1.2.3.nspp" {
		t.Fatalf("下载目录残留临时文件：%+v", entries)
	}
}

func TestDownloadRejectsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	client := &Client{ReleaseBaseURL: "https://example.invalid"}

	bad := testEntry()
	bad.Repository = "community/plugins"
	if _, err := client.Download(t.Context(), bad, dir); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("下载接受了错误的官方发布仓库: %v", err)
	}
	bad = testEntry()
	bad.Release.Asset = "../escape.nspp"
	if _, err := client.Download(t.Context(), bad, dir); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("Download() error = %v, want ErrInvalidCatalog", err)
	}
	if _, err := client.Download(t.Context(), testEntry(), filepath.Join(dir, "missing")); !errors.Is(err, ErrDownload) {
		t.Fatalf("Download() error = %v, want ErrDownload", err)
	}
}

func TestDownloadRejectsExistingAsset(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "example-1.2.3.nspp")
	if err := os.WriteFile(final, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	client := &Client{ReleaseBaseURL: "https://example.invalid"}
	if _, err := client.Download(t.Context(), testEntry(), dir); !errors.Is(err, ErrDownload) {
		t.Fatalf("Download() error = %v, want ErrDownload", err)
	}
	data, err := os.ReadFile(final)
	if err != nil || string(data) != "existing" {
		t.Fatalf("existing asset changed: %q, %v", data, err)
	}
}

func TestDownloadRejectsInsecureEndpoint(t *testing.T) {
	client := &Client{ReleaseBaseURL: "http://example.com"}
	if _, err := client.Download(t.Context(), testEntry(), t.TempDir()); !errors.Is(err, ErrDownload) {
		t.Fatalf("Download() error = %v, want ErrDownload", err)
	}
}

func TestDownloadRejectsHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		handler  http.HandlerFunc
		maxBytes int64
	}{
		{
			name: "状态非成功",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				http.Error(writer, "missing", http.StatusNotFound)
			},
		},
		{
			name: "声明体积超限",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Length", "9999")
				writer.Write([]byte("small"))
			},
			maxBytes: 16,
		},
		{
			name: "流式体积超限",
			handler: func(writer http.ResponseWriter, _ *http.Request) {
				writer.Write([]byte("0123456789abcdef0123456789abcdef"))
			},
			maxBytes: 16,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			dir := t.TempDir()
			client := &Client{ReleaseBaseURL: server.URL, MaxAssetBytes: tc.maxBytes}
			if _, err := client.Download(t.Context(), testEntry(), dir); !errors.Is(err, ErrDownload) {
				t.Fatalf("Download() error = %v, want ErrDownload", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("失败下载残留文件：%+v", entries)
			}
		})
	}
}

func TestDownloadHonorsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Write([]byte("payload"))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &Client{ReleaseBaseURL: server.URL}
	if _, err := client.Download(ctx, testEntry(), t.TempDir()); !errors.Is(err, ErrDownload) {
		t.Fatalf("Download() error = %v, want ErrDownload", err)
	}
}

// 模拟响应正文已被缓冲，取消时最后一次读取仍能正常完成。
type cancelOnRead struct {
	reader io.Reader
	cancel context.CancelFunc
}

func (body cancelOnRead) Read(data []byte) (int, error) {
	count, err := body.reader.Read(data)
	body.cancel()
	return count, err
}

func TestMarketCancellationBeforePublish(test *testing.T) {
	for _, scenario := range []string{"catalog", "asset"} {
		test.Run(scenario, func(test *testing.T) {
			directory := test.TempDir()
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			client := &Client{
				CatalogURL: "https://market.example.test/catalog.json", Cache: &Cache{Path: filepath.Join(directory, "catalog.json")},
				HTTPClient: marketIconRoundTripFunc(func(*http.Request) (*http.Response, error) {
					body := cancelOnRead{reader: strings.NewReader(validCatalogJSON), cancel: cancel}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
				}),
			}
			if scenario == "catalog" {
				snapshot, err := client.Refresh(ctx)
				if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrFetch) || snapshot.FetchedAt != "" {
					test.Errorf("取消后仍发布目录: %v", err)
				}
			} else {
				path, err := client.Download(ctx, testEntry(), directory)
				if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrDownload) || path != "" {
					test.Errorf("取消后仍发布安装包: %v", err)
				}
			}
			if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
				test.Fatalf("取消后留下文件: %v, %v", entries, err)
			}
		})
	}
}
