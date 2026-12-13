package dynsearch

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestDecodeResultsValid 验证合法响应、字段裁剪和可选 ID。
func TestDecodeResultsValid(t *testing.T) {
	response := map[string]any{
		"version":   float64(Version),
		"requestId": "ABC123",
		"results": []any{
			map[string]any{"id": "beijing", "title": " 北京 ", "subtitle": " 晴 "},
			map[string]any{"title": "上海"},
		},
	}
	got, err := DecodeResults(response)
	if err != nil {
		t.Fatalf("DecodeResults() error = %v", err)
	}
	if got.RequestID != "ABC123" || len(got.Results) != 2 {
		t.Fatalf("DecodeResults() = %+v", got)
	}
	if got.Results[0].Title != "北京" || got.Results[0].Subtitle != "晴" {
		t.Fatalf("untrimmed item = %+v", got.Results[0])
	}
	if got.Results[1].ID != "" {
		t.Fatalf("optional id = %q, want empty", got.Results[1].ID)
	}
}

// TestDecodeResultsRejectsInvalid 验证结构、版本、边界和内容规则。
func TestDecodeResultsRejectsInvalid(t *testing.T) {
	item := func(values map[string]any) []any { return []any{values} }
	longTitle := strings.Repeat("长", MaxTitleRunes+1)
	manyResults := make([]any, MaxResults+1)
	for index := range manyResults {
		manyResults[index] = map[string]any{"title": "结果"}
	}
	tests := []struct {
		name string
		data any
		want string
	}{
		{name: "非对象", data: "text", want: "invalid request"},
		{name: "未知字段", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": []any{}, "extra": true,
		}, want: "invalid request"},
		{name: "错误版本", data: map[string]any{
			"version": float64(2), "requestId": "A", "results": []any{},
		}, want: "invalid request"},
		{name: "请求 ID 非法字符", data: map[string]any{
			"version": float64(Version), "requestId": "bad id", "results": []any{},
		}, want: "invalid request"},
		{name: "结果过多", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": manyResults,
		}, want: "invalid request"},
		{name: "标题为空", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": item(map[string]any{"title": "   "}),
		}, want: "invalid title"},
		{name: "标题含控制字符", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": item(map[string]any{"title": "北\u0000京"}),
		}, want: "invalid title"},
		{name: "标题过长", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": item(map[string]any{"title": longTitle}),
		}, want: "invalid request"},
		{name: "重复 ID", data: map[string]any{
			"version": float64(Version), "requestId": "A",
			"results": []any{
				map[string]any{"id": "same", "title": "一"},
				map[string]any{"id": "same", "title": "二"},
			},
		}, want: "duplicate result id"},
		{name: "ID 非法字符", data: map[string]any{
			"version": float64(Version), "requestId": "A", "results": item(map[string]any{"id": "a b", "title": "一"}),
		}, want: "invalid request"},
		{name: "响应过大", data: map[string]any{
			"version": float64(Version), "requestId": "A",
			"results": item(map[string]any{"title": strings.Repeat("x", MaxResponseBytes)}),
		}, want: "exceeds"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeResults(tc.data)
			if err == nil {
				t.Fatal("DecodeResults() error = nil")
			}
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("DecodeResults() error = %v, want ErrInvalidRequest", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DecodeResults() error = %v, want contains %q", err, tc.want)
			}
		})
	}
}

// TestDecodeResultsAcceptsBoundary 验证标题与副标题按 Unicode 码点计数。
func TestDecodeResultsAcceptsBoundary(t *testing.T) {
	response := map[string]any{
		"version": float64(Version), "requestId": "A",
		"results": []any{map[string]any{
			"title": strings.Repeat("长", MaxTitleRunes), "subtitle": strings.Repeat("副", MaxSubtitleRunes),
		}},
	}
	if _, err := DecodeResults(response); err != nil {
		t.Fatalf("DecodeResults() error = %v", err)
	}
}

// TestDecodeSelectResult 验证选择答复的合法与非法结构。
func TestDecodeSelectResult(t *testing.T) {
	got, err := DecodeSelectResult(map[string]any{
		"version": float64(Version), "requestId": "A", "enter": true,
	})
	if err != nil || !got.Enter {
		t.Fatalf("DecodeSelectResult() = %+v, %v", got, err)
	}
	for name, data := range map[string]any{
		"缺少 enter": map[string]any{"version": float64(Version), "requestId": "A"},
		"未知字段":     map[string]any{"version": float64(Version), "requestId": "A", "enter": true, "extra": 1},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeSelectResult(data); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("DecodeSelectResult() error = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

// TestDecodeSelectResultRejectsOversizedPayload 验证选择答复也受动态搜索响应上限约束。
func TestDecodeSelectResultRejectsOversizedPayload(t *testing.T) {
	data := map[string]any{
		"version": Version, "requestId": "A", "enter": true,
		"extra": strings.Repeat("x", MaxResponseBytes),
	}
	_, err := DecodeSelectResult(data)
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("DecodeSelectResult() error = %v, want oversized invalid request", err)
	}
}

// TestValidQuery 验证查询文本必须是合法 UTF-8 且不超过码点上限。
func TestValidQuery(t *testing.T) {
	if !ValidQuery("") || !ValidQuery(strings.Repeat("字", MaxQueryRunes)) {
		t.Fatal("ValidQuery() rejected a value within limits")
	}
	if ValidQuery(strings.Repeat("字", MaxQueryRunes+1)) {
		t.Fatal("ValidQuery() accepted an overlong value")
	}
	if ValidQuery(string([]byte{0xff})) {
		t.Fatal("ValidQuery() accepted invalid UTF-8")
	}
	if utf8.RuneCountInString(strings.Repeat("字", MaxQueryRunes)) != MaxQueryRunes {
		t.Fatal("test fixture rune count mismatch")
	}
}

// TestValidCode 验证入口 code 与清单规则一致。
func TestValidCode(t *testing.T) {
	for _, code := range []string{"", "weather", "a1", "native-ocr", "code_x"} {
		if !ValidCode(code) {
			t.Fatalf("ValidCode(%q) = false", code)
		}
	}
	for _, code := range []string{"Weather", "1abc", "-abc", "a b", strings.Repeat("a", MaxCodeLength+1)} {
		if ValidCode(code) {
			t.Fatalf("ValidCode(%q) = true", code)
		}
	}
}

// TestGuardDropsStaleRequests 验证新查询立即让旧序号失效。
func TestGuardDropsStaleRequests(t *testing.T) {
	var guard Guard
	first := guard.Begin()
	if !guard.Current(first) {
		t.Fatal("first request is not current")
	}
	second := guard.Begin()
	if guard.Current(first) {
		t.Fatal("stale request is still current")
	}
	if !guard.Current(second) {
		t.Fatal("new request is not current")
	}
	guard.Reset()
	if guard.Current(second) {
		t.Fatal("reset did not invalidate the request")
	}
	if guard.Current(0) {
		t.Fatal("zero sequence is current")
	}
}

// TestRequestIDAndEvents 验证请求 ID 可用且事件结构按协议编码。
func TestRequestIDAndEvents(t *testing.T) {
	id := NewRequestID()
	if id == "" || len(id) > MaxRequestIDBytes || !ValidCode("") {
		t.Fatalf("NewRequestID() = %q", id)
	}
	raw, err := json.Marshal(Query{Version: Version, RequestID: id, Code: "weather", Type: "text", Query: "北京"})
	if err != nil {
		t.Fatalf("Marshal(Query) error = %v", err)
	}
	for _, want := range []string{`"version":1`, `"requestId":"` + id + `"`, `"code":"weather"`, `"query":"北京"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("Query JSON = %s, missing %s", raw, want)
		}
	}
}
