// Package dynsearch 定义 mainPush 动态搜索的版本化 DTO、输入上限和过期请求守卫。
//
// 本包只处理协议数据：不打开插件、不发送事件、不合并搜索结果。宿主与运行时
// 共用这里的常量与校验，避免两端各自猜测方法名或上限。插件通过 NSGo 的
// host.on("plugin.search.query", …) 接收查询，并用
// host.call("plugin.search.results", …) 返回结果。
//
// 动态搜索是可选能力：查询失败、超时或返回非法数据只影响该入口，不改变静态
// 搜索结果，也不授予文件、网络或存储能力。
package dynsearch

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// Version 是当前动态搜索协议版本。
	Version = 1

	// QueryEvent 由宿主发给插件，包含一次查询的入口、类型、查询文本与请求 ID。
	QueryEvent = "plugin.search.query"
	// SelectEvent 由宿主发给插件，通知用户选中了产生该结果的请求中的一项。
	SelectEvent = "plugin.search.select"
	// ResultsMethod 由插件调用，用请求 ID 交回本次查询的结果。
	ResultsMethod = "plugin.search.results"
	// SelectResultMethod 由插件调用，说明选中后是否进入插件页面。
	SelectResultMethod = "plugin.search.selectResult"

	// InvalidRequestCode 表示请求结构、版本或字段边界不合法。
	InvalidRequestCode = "ERR_DYNAMIC_SEARCH_INVALID_REQUEST"
	// ClosedCode 表示会话已关闭或已被新查询取代，迟到结果不再接受。
	ClosedCode = "ERR_DYNAMIC_SEARCH_CLOSED"
)

const (
	// MaxQueryRunes 限制单次查询文本；与启动器输入上限一致。
	MaxQueryRunes = 4096
	// MaxResults 限制单次响应返回的结果数。
	MaxResults = 20
	// MaxRequestIDBytes 限制插件回显的请求 ID 长度。
	MaxRequestIDBytes = 64
	// MaxItemIDBytes 限制结果项稳定 ID 的长度。
	MaxItemIDBytes = 128
	// MaxTitleRunes 限制结果主标题长度。
	MaxTitleRunes = 256
	// MaxSubtitleRunes 限制结果副标题长度。
	MaxSubtitleRunes = 512
	// MaxResponseBytes 限制一次结果响应的 JSON 体积。
	MaxResponseBytes = 64 << 10
	// MaxCodeLength 限制入口 code 长度，与清单规则保持一致。
	MaxCodeLength = 64
)

// 错误类别；调用方可用 errors.Is 区分，错误码用于 JS 侧结构化回复。
var (
	// ErrInvalidRequest 表示请求结构、版本、上限或内容不合法。
	ErrInvalidRequest = errors.New("dynsearch: invalid request")
	// ErrClosed 表示查询已被取代或会话已关闭。
	ErrClosed = errors.New("dynsearch: query is no longer current")
)

// Query 是宿主发给插件的查询事件。
type Query struct {
	Version   int    `json:"version"`
	RequestID string `json:"requestId"`
	Code      string `json:"code,omitempty"`
	Type      string `json:"type"`
	Query     string `json:"query"`
}

// Select 是宿主发给插件的选择事件；Item 原样回传产生结果时的对象。
type Select struct {
	Version   int    `json:"version"`
	RequestID string `json:"requestId"`
	Code      string `json:"code,omitempty"`
	Item      Item   `json:"item"`
}

// Item 是插件返回的一条动态结果；ID 在同一次响应内唯一，可省略。
type Item struct {
	ID       string `json:"id,omitempty"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

// ResultsRequest 是插件交回的一次查询结果。
type ResultsRequest struct {
	Version   int    `json:"version"`
	RequestID string `json:"requestId"`
	Results   []Item `json:"results"`
}

// SelectResultRequest 是插件对选择事件的答复；Enter 为真时宿主打开插件页面。
type SelectResultRequest struct {
	Version   int    `json:"version"`
	RequestID string `json:"requestId"`
	Enter     bool   `json:"enter"`
}

// ResultsReply 是宿主接受结果后的应答；Accepted 为假表示请求已过期。
type ResultsReply struct {
	Version  int  `json:"version"`
	Accepted bool `json:"accepted"`
}

// SelectReply 是宿主接受选择答复后的应答；Accepted 为假表示请求已过期。
type SelectReply struct {
	Version  int  `json:"version"`
	Accepted bool `json:"accepted"`
}

// NewRequestID 生成不可猜测的请求 ID；插件只能回显，不能自行构造匹配。
func NewRequestID() string {
	return rand.Text()
}

// DecodeResults 严格校验插件返回的结果响应。
//
// data 是 NSGo Host 已解码的 JSON 值；这里重新编码以执行未知字段、类型、
// 长度和体积检查。标题去除首尾空白后必须非空，同一响应内的非空 ID 不得重复。
func DecodeResults(data any) (ResultsRequest, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return ResultsRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if len(raw) > MaxResponseBytes {
		return ResultsRequest{}, fmt.Errorf("%w: response exceeds %d bytes", ErrInvalidRequest, MaxResponseBytes)
	}

	schema, err := resolveResultsSchema()
	if err != nil {
		return ResultsRequest{}, fmt.Errorf("dynsearch: internal schema error: %w", err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return ResultsRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if err := schema.Validate(decoded); err != nil {
		return ResultsRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}

	var request ResultsRequest
	if err := json.Unmarshal(raw, &request, json.RejectUnknownMembers(true)); err != nil {
		return ResultsRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if request.Version != Version {
		return ResultsRequest{}, fmt.Errorf("%w: unsupported version %d", ErrInvalidRequest, request.Version)
	}
	seen := make(map[string]struct{}, len(request.Results))
	for index := range request.Results {
		item := &request.Results[index]
		item.Title = strings.TrimSpace(item.Title)
		item.Subtitle = strings.TrimSpace(item.Subtitle)
		if item.Title == "" || hasControlRunes(item.Title) || hasControlRunes(item.Subtitle) {
			return ResultsRequest{}, fmt.Errorf("%w: result %d has invalid title", ErrInvalidRequest, index)
		}
		if item.ID == "" {
			continue
		}
		if _, ok := seen[item.ID]; ok {
			return ResultsRequest{}, fmt.Errorf("%w: duplicate result id %q", ErrInvalidRequest, item.ID)
		}
		seen[item.ID] = struct{}{}
	}

	return request, nil
}

// DecodeSelectResult 严格校验插件对选择事件的答复。
func DecodeSelectResult(data any) (SelectResultRequest, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return SelectResultRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if len(raw) > MaxResponseBytes {
		return SelectResultRequest{}, fmt.Errorf("%w: response exceeds %d bytes", ErrInvalidRequest, MaxResponseBytes)
	}
	schema, err := resolveSelectResultSchema()
	if err != nil {
		return SelectResultRequest{}, fmt.Errorf("dynsearch: internal schema error: %w", err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return SelectResultRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if err := schema.Validate(decoded); err != nil {
		return SelectResultRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}

	var request SelectResultRequest
	if err := json.Unmarshal(raw, &request, json.RejectUnknownMembers(true)); err != nil {
		return SelectResultRequest{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if request.Version != Version {
		return SelectResultRequest{}, fmt.Errorf("%w: unsupported version %d", ErrInvalidRequest, request.Version)
	}

	return request, nil
}

// ValidQuery 报告查询文本是否在协议上限内。
func ValidQuery(text string) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= MaxQueryRunes
}

// ValidRequestID 报告请求 ID 是否为空或只含宿主生成时的安全字符。
func ValidRequestID(id string) bool {
	if id == "" || len(id) > MaxRequestIDBytes {
		return false
	}
	for index := 0; index < len(id); index++ {
		c := id[index]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// ValidCode 报告入口 code 是否为空或满足清单的入口 code 边界。
// 非空 code 必须以小写字母开头，后续只允许小写字母、数字、下划线和连字符。
func ValidCode(code string) bool {
	if code == "" {
		return true
	}
	if len(code) > MaxCodeLength {
		return false
	}
	for index := 0; index < len(code); index++ {
		c := code[index]
		allowed := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
		if !allowed || index == 0 && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// Guard 用单调序号让宿主丢弃已被新查询取代的迟到响应。
// 零值可用；Begin 与 Current 可并发调用。
type Guard struct {
	mu      sync.Mutex
	current uint64
}

// Begin 开始一次新查询并返回其序号；此前所有序号立即失效。
func (g *Guard) Begin() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.current++
	return g.current
}

// Current 报告序号是否仍是最近一次查询。
func (g *Guard) Current(sequence uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return sequence != 0 && sequence == g.current
}

// Reset 让所有未完成的序号失效，用于关闭会话或更换插件版本。
func (g *Guard) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.current++
}

// hasControlRunes 拒绝会破坏单行展示或隐藏格式的控制字符。
func hasControlRunes(text string) bool {
	return strings.ContainsFunc(text, unicode.IsControl)
}

// resultsSchema 只解析一次结果响应的 JSON Schema。
var resolveResultsSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	schema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version":   {Type: "integer", Minimum: jsonschema.Ptr(float64(Version)), Maximum: jsonschema.Ptr(float64(Version))},
			"requestId": requestIDSchema(),
			"results": {
				Type:     "array",
				MaxItems: jsonschema.Ptr(MaxResults),
				Items: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"id":       {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(MaxItemIDBytes), Pattern: idPattern},
						"title":    {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(MaxTitleRunes)},
						"subtitle": {Type: "string", MaxLength: jsonschema.Ptr(MaxSubtitleRunes)},
					},
					Required:             []string{"title"},
					AdditionalProperties: falseSchema(),
				},
			},
		},
		Required:             []string{"version", "requestId", "results"},
		AdditionalProperties: falseSchema(),
	}
	return schema.Resolve(nil)
})

// selectResultSchema 只解析一次选择答复的 JSON Schema。
var resolveSelectResultSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	schema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version":   {Type: "integer", Minimum: jsonschema.Ptr(float64(Version)), Maximum: jsonschema.Ptr(float64(Version))},
			"requestId": requestIDSchema(),
			"enter":     {Type: "boolean"},
		},
		Required:             []string{"version", "requestId", "enter"},
		AdditionalProperties: falseSchema(),
	}
	return schema.Resolve(nil)
})

// requestIDSchema 限制插件回显的请求 ID 为宿主生成的安全字符集。
func requestIDSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(MaxRequestIDBytes),
		Pattern: `^[A-Za-z0-9_-]+$`,
	}
}

// idPattern 约束结果项 ID 为可稳定放入搜索条目 ID 的可见字符。
const idPattern = `^[A-Za-z0-9._:-]+$`

// falseSchema 返回拒绝任意值的 schema，用于禁止额外字段。
func falseSchema() *jsonschema.Schema { return &jsonschema.Schema{Not: &jsonschema.Schema{}} }
