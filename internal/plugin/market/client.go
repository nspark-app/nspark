package market

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HTTPClient 是目录与资产请求所需的最小 HTTP 接口，便于测试注入。
type HTTPClient interface {
	Do(request *http.Request) (*http.Response, error)
}

// Client 访问官方目录并下载所选 Release 资产。
//
// 所有请求都受调用方 context 约束；目录响应和资产各有字节上限。Client
// 不持有后台任务，刷新失败时只返回上一份可读缓存，不阻断宿主启动或搜索。
type Client struct {
	CatalogURL      string
	ReleaseBaseURL  string
	HTTPClient      HTTPClient
	Cache           *Cache
	MaxCatalogBytes int64
	MaxAssetBytes   int64
	Now             func() time.Time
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, client.CatalogURL, nil)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrFetch, err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "NSpark")
	response, err := client.httpClient().Do(request)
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDownload, err)
	}
	request.Header.Set("User-Agent", "NSpark")
	response, err := client.httpClient().Do(request)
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
	temp, err := os.CreateTemp(dir, ".nspark-*.tmp")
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
	final := filepath.Join(dir, entry.Release.Asset)
	if err := os.Rename(tempName, final); err != nil {
		return "", fmt.Errorf("%w: publish asset: %w", ErrDownload, err)
	}
	removeTemp = false

	return final, nil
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
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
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
