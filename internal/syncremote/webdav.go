package syncremote

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

// MaxWebDAVObjectBytes 匹配当前单个加密 envelope 上限，不代表服务端配额。
const MaxWebDAVObjectBytes = syncproto.MaxSealedBytes

var strongETag = regexp.MustCompile(strongETagPattern)

// WebDAV 使用 GET/PUT 操作一个对象。服务端必须正确实现强 ETag 和条件写入；
// 本包拒绝缺失、弱或非 ASCII ETag，但不能保证不遵守 HTTP 规范的服务端安全。
type WebDAV struct {
	client   *http.Client
	endpoint *url.URL
	username string
	pw       string
}

// NewWebDAV 要求 HTTPS 对象 URL，无用户信息、查询串或片段；不创建远端目录。
// client 可注入可信 Transport（例如本地 TLS 测试），重定向策略总是禁用。
func NewWebDAV(endpoint, username, pw string, client *http.Client) (*WebDAV, error) {
	parsed, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if strings.Contains(username, ":") {
		return nil, ErrInvalidRequest
	}
	return &WebDAV{client: remoteClient(client), endpoint: parsed, username: username, pw: pw}, nil
}

func (store *WebDAV) Read(ctx context.Context) (Object, error) {
	if store == nil || store.client == nil || store.endpoint == nil {
		return Object{}, ErrInvalidRequest
	}
	request, cancel, err := newRequest(ctx, http.MethodGet, store.endpoint.String(), nil)
	if err != nil {
		return Object{}, err
	}
	defer cancel()
	store.authorize(request)
	body, header, err := execute(store.client, request, MaxWebDAVObjectBytes, http.StatusOK)
	if err != nil {
		return Object{}, err
	}
	version, err := webDAVVersion(header)
	if err != nil {
		return Object{}, err
	}
	return Object{Data: body, Version: version}, nil
}

// Write 失败时远端可能已经写入（例如响应丢失）；调用方必须重新读取并核对，
// 不可去掉版本条件自动重试。成功响应也必须提供下一次条件写入可用的强 ETag。
func (store *WebDAV) Write(ctx context.Context, data []byte, options WriteOptions) (Object, error) {
	if store == nil || store.client == nil || store.endpoint == nil {
		return Object{}, ErrInvalidRequest
	}
	schema, err := webDAVWriteSchema()
	if err != nil {
		return Object{}, ErrInvalidRequest
	}
	if err := validateWrite(data, options, MaxWebDAVObjectBytes, schema); err != nil {
		return Object{}, err
	}
	request, cancel, err := newRequest(ctx, http.MethodPut, store.endpoint.String(), bytes.NewReader(data))
	if err != nil {
		return Object{}, err
	}
	defer cancel()
	request.Header.Set("Content-Type", "application/octet-stream")
	if options.RequireAbsent {
		request.Header.Set("If-None-Match", "*")
	} else {
		request.Header.Set("If-Match", options.ExpectedVersion)
	}
	store.authorize(request)
	_, header, err := execute(store.client, request, maxWriteResponseBytes,
		http.StatusOK, http.StatusCreated, http.StatusNoContent)
	if err != nil {
		return Object{}, err
	}
	version, err := webDAVVersion(header)
	if err != nil {
		return Object{}, err
	}
	return Object{Version: version}, nil
}

func (store *WebDAV) authorize(request *http.Request) {
	if store.username != "" || store.pw != "" {
		request.SetBasicAuth(store.username, store.pw)
	}
}

func webDAVVersion(header http.Header) (string, error) {
	versions := header.Values("ETag")
	if len(versions) != 1 || len(versions[0]) > 1024 || !strongETag.MatchString(versions[0]) {
		return "", ErrResponse
	}
	return versions[0], nil
}
