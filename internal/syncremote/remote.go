// Package syncremote 提供远端同步对象的传输适配器，不实现加密或同步调度。
//
// 调用方必须在用户启用同步且本地加密成功后才调用 Write。本包不判断字节
// 是否为密文，不持久化凭据，不自动重试写入，也不绕过远端版本冲突。
package syncremote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	defaultRequestTimeout = 20 * time.Second
	maxWriteResponseBytes = 64 << 10
	maxCommitMessageChars = 256
)

var (
	ErrNotFound       = errors.New("syncremote: object not found")
	ErrUnauthorized   = errors.New("syncremote: unauthorized")
	ErrRateLimited    = errors.New("syncremote: rate limited")
	ErrConflict       = errors.New("syncremote: write conflict")
	ErrUnavailable    = errors.New("syncremote: unavailable")
	ErrInvalidRequest = errors.New("syncremote: invalid request")
	ErrResponse       = errors.New("syncremote: invalid response")
	ErrTooLarge       = errors.New("syncremote: object too large")
)

// HTTPStatusError 仅暴露 HTTP 状态码和经过筛选的 GitHub 请求 ID，不包含响应正文。
type HTTPStatusError struct {
	StatusCode int
	RequestID  string
	cause      error
}

func (statusError *HTTPStatusError) Error() string {
	if statusError == nil {
		return "syncremote: unexpected HTTP status"
	}
	cause := statusError.cause
	if cause == nil {
		cause = ErrResponse
	}
	if statusError.RequestID == "" {
		return fmt.Sprintf("syncremote: HTTP %d: %v", statusError.StatusCode, cause)
	}
	return fmt.Sprintf("syncremote: HTTP %d (request ID %s): %v",
		statusError.StatusCode, statusError.RequestID, cause)
}

func (statusError *HTTPStatusError) Unwrap() error {
	if statusError == nil {
		return nil
	}
	return statusError.cause
}

// Object 的 Version 是原样传回 Write 的不透明版本，不用于跨后端比较。
// Read 返回独立的 Data；Write 只返回新版本，不复制请求正文。
type Object struct {
	Data    []byte
	Version string
}

// WriteOptions 必须且只能指定一种条件：精确版本覆盖或对象不存在时创建。
// CommitMessage 只用于 GitHub，留空使用不包含用户数据的固定提交信息。
type WriteOptions struct {
	ExpectedVersion string `json:"expectedVersion"`
	RequireAbsent   bool   `json:"requireAbsent"`
	CommitMessage   string `json:"commitMessage"`
}

// remoteClient 复制客户端配置，不修改调用方客户端。即使同源也不跟随重定向，
// 防止认证或 PUT 正文被转发、降级，或 PUT 被转换为 GET 后误判为写入成功。
// 注入的 Transport 必须可信；超时通过每个请求的 context 独立施加。
func remoteClient(client *http.Client) *http.Client {
	cloned := http.Client{}
	if client != nil {
		cloned = *client
	}
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cloned
}

func parseEndpoint(value string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	unwantedParts := parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(value, "#")
	if parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Opaque != "" || unwantedParts {
		return nil, ErrInvalidRequest
	}
	if strings.ContainsAny(parsed.Path, "\\\x00\r\n") {
		return nil, ErrInvalidRequest
	}
	return parsed, nil
}

func newRequest(ctx context.Context, method, endpoint string, body io.Reader) (*http.Request, context.CancelFunc, error) {
	if ctx == nil {
		return nil, nil, ErrInvalidRequest
	}
	requestContext, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	request, err := http.NewRequestWithContext(requestContext, method, endpoint, body)
	if err != nil {
		cancel()
		return nil, nil, ErrInvalidRequest
	}
	return request, cancel, nil
}

func execute(client *http.Client, request *http.Request, limit int, acceptedStatuses ...int) ([]byte, http.Header, error) {
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, transportError(request.Context(), err)
	}
	defer response.Body.Close()
	if !slices.Contains(acceptedStatuses, response.StatusCode) {
		return nil, nil, statusError(response.StatusCode, response.Header)
	}
	if response.ContentLength > int64(limit) {
		return nil, nil, ErrTooLarge
	}
	body, err := readLimited(request.Context(), response.Body, limit)
	if err != nil {
		return nil, nil, err
	}
	return body, response.Header, nil
}

func statusError(status int, headers http.Header) error {
	category := ErrResponse
	switch {
	case status == http.StatusNotFound:
		category = ErrNotFound
	case status == http.StatusTooManyRequests || status == http.StatusForbidden &&
		(headers.Get("X-RateLimit-Remaining") == "0" || headers.Get("Retry-After") != ""):
		category = ErrRateLimited
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		category = ErrUnauthorized
	case status == http.StatusConflict || status == http.StatusPreconditionFailed:
		category = ErrConflict
	case status == http.StatusRequestTimeout || status >= 500:
		category = ErrUnavailable
	}
	return &HTTPStatusError{
		StatusCode: status,
		RequestID:  safeRequestID(headers.Get("X-GitHub-Request-Id")),
		cause:      category,
	}
}

func safeRequestID(value string) string {
	if value == "" || len(value) > 128 {
		return ""
	}
	for _, character := range value {
		isLowercaseLetter := character >= 'a' && character <= 'z'
		isUppercaseLetter := character >= 'A' && character <= 'Z'
		isDigit := character >= '0' && character <= '9'
		if !isLowercaseLetter && !isUppercaseLetter && !isDigit && character != '-' && character != ':' {
			return ""
		}
	}
	return value
}

func readLimited(ctx context.Context, reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil || ctx.Err() != nil {
		return nil, transportError(ctx, err)
	}
	if len(data) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// 只保留可供 errors.Is 检查的分类，不包装可能包含 URL、凭据或正文的原始错误。
func transportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var networkError net.Error
	timedOut := errors.As(err, &networkError) && networkError.Timeout()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || timedOut {
		return fmt.Errorf("%w: %w", ErrUnavailable, context.DeadlineExceeded)
	}
	return ErrUnavailable
}
