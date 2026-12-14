package market

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultRequestTimeout 是单次目录或资产请求的默认时限。
const defaultRequestTimeout = 30 * time.Second

// requestAttempts 是单个请求的最大尝试次数；只对临时网络错误和 5xx 重试一次。
const requestAttempts = 2

// ErrRateLimited 表示服务端明确限流，或同一来源仍在等待重试。
var ErrRateLimited = errors.New("market: request rate limited")

// errResponseTooLarge 区分响应内容超限和读取中断，供调用方决定是否保留缓存。
var errResponseTooLarge = errors.New("response exceeds size limit")

// HTTPClient 是目录与资产请求所需的最小 HTTP 接口，便于测试注入。
type HTTPClient interface {
	Do(request *http.Request) (*http.Response, error)
}

// Client 访问官方目录并下载所选 Release 资产。
//
// 所有请求都受调用方 context 和单次请求时限约束；目录响应和资产各有字节
// 上限，网络错误和 5xx 最多重试一次。Client 不持有后台任务，刷新失败时只
// 返回上一份可读缓存，不阻断宿主启动或搜索。
type Client struct {
	CatalogURL      string
	ReleaseBaseURL  string
	HTTPClient      HTTPClient
	Cache           *Cache
	ThirdPartyCache *Cache
	MaxCatalogBytes int64
	MaxAssetBytes   int64
	RequestTimeout  time.Duration
	Now             func() time.Time

	// 第三方发现地址可由测试注入；生产使用 GitHub 官方地址。
	ThirdPartySearchURL       string
	ThirdPartyRawBaseURL      string
	GitHubAPIBaseURL          string
	MaxThirdPartyRepositories int
	limitMu                   sync.Mutex
	retryAt                   map[string]time.Time
}

// Refresh 拉取并校验官方目录，成功后写入本地缓存。
//
// 网络或解析失败时返回上一份可读缓存和对应错误；调用方可用非零
// Snapshot.FetchedAt 识别这是过期缓存并展示缓存时间。没有缓存时返回零快照。
func (client *Client) Refresh(ctx context.Context) (Snapshot, error) {
	if client == nil || client.CatalogURL == "" {
		return Snapshot{}, fmt.Errorf("%w: catalog url is empty", ErrFetch)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	response, err := client.doGet(ctx, client.CatalogURL, "application/json")
	if err != nil {
		return client.stale(fmt.Errorf("%w: %w", ErrFetch, err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return client.stale(fmt.Errorf("%w: status %s", ErrFetch, response.Status))
	}
	data, err := readLimited(response.Body, client.maxCatalogBytes())
	if err != nil {
		return client.stale(fmt.Errorf("%w: %w", ErrFetch, err))
	}
	catalog, err := ParseCatalog(data)
	if err != nil {
		return client.stale(err)
	}
	snapshot := Snapshot{
		Catalog:   catalog,
		Source:    SourceOfficial,
		FetchedAt: client.now().UTC().Format(time.RFC3339),
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrFetch, err)
	}
	// 缓存写失败不影响本次已校验的目录；下次刷新会继续尝试。
	if client.Cache != nil {
		_ = client.Cache.Save(snapshot)
	}

	return snapshot, nil
}

// LastCache 返回当前可读的本地缓存；不存在时 ok 为 false。
func (client *Client) LastCache() (Snapshot, bool, error) {
	if client == nil || client.Cache == nil {
		return Snapshot{}, false, nil
	}
	snapshot, err := client.Cache.Load()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, false, nil
		}

		return Snapshot{}, false, err
	}

	return snapshot, true, nil
}

// Download 将目录条目的 Release 资产下载到 dir 并返回最终路径。
//
// 下载先写同目录临时文件，成功后再改名为资产名；任何失败或取消都会删除
// 临时文件。这里只检查文件名、大小和 HTTP 状态，不执行或解压包内容。
func (client *Client) Download(ctx context.Context, entry Entry, dir string) (string, error) {
	if err := validateEntry(entry); err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: destination %q is not a directory", ErrDownload, dir)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	assetURL, err := client.assetURL(entry)
	if err != nil {
		return "", err
	}
	final := filepath.Join(dir, entry.Release.Asset)
	switch _, err := os.Stat(final); {
	case err == nil:
		return "", fmt.Errorf("%w: asset %q already exists", ErrDownload, entry.Release.Asset)
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%w: inspect asset %q: %w", ErrDownload, entry.Release.Asset, err)
	}
	response, err := client.doGet(ctx, assetURL, "application/octet-stream")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDownload, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %s", ErrDownload, response.Status)
	}
	maxBytes := client.maxAssetBytes()
	if response.ContentLength > maxBytes {
		return "", fmt.Errorf("%w: asset is %d bytes, limit %d", ErrDownload, response.ContentLength, maxBytes)
	}
	temp, err := os.CreateTemp(dir, ".nspp-*.tmp")
	if err != nil {
		return "", fmt.Errorf("%w: create temporary asset: %w", ErrDownload, err)
	}
	tempName := temp.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			os.Remove(tempName)
		}
	}()
	written, err := io.Copy(temp, io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		temp.Close()

		return "", fmt.Errorf("%w: download: %w", ErrDownload, err)
	}
	if written > maxBytes {
		temp.Close()

		return "", fmt.Errorf("%w: asset exceeds %d bytes", ErrDownload, maxBytes)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()

		return "", fmt.Errorf("%w: sync asset: %w", ErrDownload, err)
	}
	if err := temp.Close(); err != nil {
		return "", fmt.Errorf("%w: close asset: %w", ErrDownload, err)
	}
	// 响应可能已全部缓冲，读取成功后仍要在发布前核对取消状态。
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrDownload, err)
	}
	if err := os.Rename(tempName, final); err != nil {
		return "", fmt.Errorf("%w: publish asset: %w", ErrDownload, err)
	}
	removeTemp = false

	return final, nil
}

// doGet 发起带单次时限和有限重试的 GET 请求。
//
// 只对临时网络错误和 5xx 重试一次；重试仍受调用方 context 约束。响应体
// 关闭时释放本次请求的超时 context。
func (client *Client) doGet(ctx context.Context, endpoint, accept string) (*http.Response, error) {
	return client.doGetWithPolicy(ctx, endpoint, accept, validateEndpoint)
}

func (client *Client) doGetWithPolicy(ctx context.Context, endpoint, accept string, validate func(string) error) (*http.Response, error) {
	if err := validate(endpoint); err != nil {
		return nil, err
	}
	timeout := client.RequestTimeout
	if timeout == 0 {
		timeout = defaultRequestTimeout
	}
	var lastErr error
	for attempt := 0; attempt < requestAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		request, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			cancel()

			return nil, err
		}
		request.Header.Set("Accept", accept)
		request.Header.Set("User-Agent", "NSpark")
		response, err := client.request(request, validate)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrRateLimited) {
				return nil, ErrRateLimited
			}
			lastErr = err
			continue
		}
		if response.StatusCode >= 500 && response.Header.Get("Retry-After") == "" && attempt+1 < requestAttempts {
			response.Body.Close()
			cancel()
			lastErr = fmt.Errorf("status %s", response.Status)
			continue
		}
		response.Body = &cancelReadCloser{ReadCloser: response.Body, cancel: cancel}

		return response, nil
	}

	return nil, lastErr
}

// 跳转到 CDN 时单独检查目标主机的冷却期。只复制标准 HTTP 客户端，所有市场请求共用限流记录。
func (client *Client) request(request *http.Request, validate func(string) error) (*http.Response, error) {
	host := strings.ToLower(request.URL.Host)
	if client.rateLimited(host) {
		return nil, ErrRateLimited
	}
	transport := client.httpClient()
	if original, ok := transport.(*http.Client); ok {
		checked := *original
		checked.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if err := validate(next.URL.String()); err != nil {
				return err
			}
			destination := strings.ToLower(next.URL.Host)
			if client.rateLimited(destination) {
				return ErrRateLimited
			}
			if original.CheckRedirect != nil {
				if err := original.CheckRedirect(next, via); err != nil {
					return err
				}
			} else if len(via) >= 10 {
				return errors.New("market: too many redirects")
			}
			host = destination
			return nil
		}
		transport = &checked
	}
	response, err := transport.Do(request)
	if err != nil {
		return nil, err
	}
	if client.recordRateLimit(host, response) {
		response.Body.Close()
		return nil, ErrRateLimited
	}
	return response, nil
}

func (client *Client) rateLimited(host string) bool {
	client.limitMu.Lock()
	retryAt := client.retryAt[host]
	client.limitMu.Unlock()
	return !retryAt.IsZero() && client.now().Before(retryAt)
}

// recordRateLimit 按请求来源记住冷却期，避免反复刷新耗尽 GitHub 配额。普通 403 不推断为限流。
func (client *Client) recordRateLimit(host string, response *http.Response) bool {
	remaining := response.Header.Get("X-RateLimit-Remaining")
	retry := response.Header.Get("Retry-After")
	limited := response.StatusCode == http.StatusTooManyRequests ||
		(response.StatusCode == http.StatusForbidden && (remaining == "0" || retry != ""))
	if !limited && !(response.StatusCode == http.StatusOK && remaining == "0") {
		return false
	}
	now := client.now()
	var until time.Time
	if seconds, err := strconv.ParseUint(retry, 10, 32); err == nil {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(retry); err == nil {
		until = date
	}
	if remaining == "0" {
		if reset, err := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if deadline := time.Unix(reset, 0); deadline.After(until) {
				until = deadline
			}
		}
	}
	if !until.After(now) {
		until = now.Add(time.Minute)
	}
	// 限制异常响应头的影响范围，过期后由下一次正常请求重新核对。
	if maximum := now.Add(24 * time.Hour); until.After(maximum) {
		until = maximum
	}
	client.limitMu.Lock()
	defer client.limitMu.Unlock()
	for origin, deadline := range client.retryAt {
		if !deadline.After(now) {
			delete(client.retryAt, origin)
		}
	}
	if client.retryAt == nil {
		client.retryAt = make(map[string]time.Time)
	}
	if until.After(client.retryAt[host]) {
		client.retryAt[host] = until
	}
	return limited
}

// cancelReadCloser 在响应体关闭后释放请求超时 context。
type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

// Close 关闭响应体并取消本次请求的时限。
func (body *cancelReadCloser) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()

	return err
}

// validateEndpoint 只允许 https；回环地址允许 http 以便本地测试与回调。
func validateEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	switch parsed.Scheme {
	case "https":
		if parsed.Host == "" {
			return fmt.Errorf("endpoint %q has no host", endpoint)
		}

		return nil
	case "http":
		host := parsed.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}

		return fmt.Errorf("endpoint %q must use https", endpoint)
	default:
		return fmt.Errorf("endpoint %q has unsupported scheme", endpoint)
	}
}

// assetURL 按 GitHub Release 路径拼接资产地址。
func (client *Client) assetURL(entry Entry) (string, error) {
	base := strings.TrimSuffix(client.ReleaseBaseURL, "/")
	if base == "" {
		base = "https://github.com"
	}
	return base + "/" + entry.Repository + "/releases/download/" +
		url.PathEscape(entry.Release.Tag) + "/" + url.PathEscape(entry.Release.Asset), nil
}

// stale 在有可读缓存时把缓存随错误一起返回，供界面展示缓存时间和过期提示。
func (client *Client) stale(cause error) (Snapshot, error) {
	if client.Cache != nil {
		if snapshot, err := client.Cache.Load(); err == nil {
			return snapshot, cause
		}
	}

	return Snapshot{}, cause
}

// readLimited 读取至多 limit 字节，超出时返回错误而不是截断成功。
func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %d bytes", errResponseTooLarge, limit)
	}

	return data, nil
}

// httpClient 返回调用方注入的客户端，未注入时使用标准库默认客户端。
func (client *Client) httpClient() HTTPClient {
	if client.HTTPClient != nil {
		return client.HTTPClient
	}

	return http.DefaultClient
}

// now 返回注入的时钟，未注入时使用系统时间。
func (client *Client) now() time.Time {
	if client.Now != nil {
		return client.Now()
	}

	return time.Now()
}

// maxCatalogBytes 返回目录响应上限。
func (client *Client) maxCatalogBytes() int64 {
	if client.MaxCatalogBytes > 0 {
		return client.MaxCatalogBytes
	}

	return defaultMaxCatalogBytes
}

// maxAssetBytes 返回单个资产上限。
func (client *Client) maxAssetBytes() int64 {
	if client.MaxAssetBytes > 0 {
		return client.MaxAssetBytes
	}

	return defaultMaxAssetBytes
}
