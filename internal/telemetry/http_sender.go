package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultHTTPSenderTimeout = 15 * time.Second
	maxSenderResponseBytes   = 4 << 10
)

var (
	// ErrInvalidEndpoint 表示统计端点不是固定的 HTTPS 服务地址。
	ErrInvalidEndpoint = errors.New("telemetry: invalid sender endpoint")
	// ErrSenderResponse 表示 Worker 没有接受该事件。
	ErrSenderResponse = errors.New("telemetry: sender rejected event")
)

// HTTPSender 将最小匿名报告发送到独立 Worker。
//
// endpoint 必须是 HTTPS URL，且不能携带用户信息、查询参数或片段；令牌只放在
// Authorization 请求头，不进入 JSON、URL 或错误文本。localhost 的 HTTP 测试地址
// 不在生产构造器中放宽，测试使用自定义 RoundTripper 截获 HTTPS 请求。
type HTTPSender struct {
	endpoint string
	token    string
	client   *http.Client
}

type senderPayload struct {
	InstallID     string    `json:"install_id"`
	OS            string    `json:"os"`
	OSVersion     string    `json:"os_version"`
	Architecture  string    `json:"architecture"`
	Type          EventType `json:"type"`
	PluginID      string    `json:"plugin_id"`
	PluginVersion string    `json:"plugin_version"`
}

// NewHTTPSender 创建生产环境的 HTTPS 统计适配器。
func NewHTTPSender(endpoint, token string, client *http.Client) (*HTTPSender, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(endpoint, "#") {
		return nil, ErrInvalidEndpoint
	}
	if token == "" || strings.TrimSpace(token) != token || strings.IndexFunc(token, func(character rune) bool {
		return character < 0x20 || character == 0x7f
	}) >= 0 {
		return nil, ErrInvalidEndpoint
	}
	var transport http.Client
	if client != nil {
		transport = *client
	}
	if transport.Timeout <= 0 {
		transport.Timeout = defaultHTTPSenderTimeout
	}
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPSender{endpoint: parsed.String(), token: token, client: &transport}, nil
}

// Send 只发送当前报告的白名单字段；发送失败由上层 Worker 丢弃。
func (sender *HTTPSender) Send(ctx context.Context, report Report) error {
	if sender == nil || sender.client == nil || ctx == nil {
		return ErrInvalidEndpoint
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	payload, err := json.Marshal(senderPayload{
		InstallID: report.InstallID, OS: report.OS, OSVersion: report.OSVersion,
		Architecture: report.Architecture, Type: report.Type,
		PluginID: report.PluginID, PluginVersion: report.PluginVersion,
	})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, sender.endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+sender.token)
	response, err := sender.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.CopyN(io.Discard, response.Body, maxSenderResponseBytes)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return ErrSenderResponse
	}
	return nil
}
