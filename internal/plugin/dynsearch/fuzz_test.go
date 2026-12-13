package dynsearch

import (
	"encoding/json/v2"
	"reflect"
	"testing"
)

// FuzzDecodeResults 验证任意 JSON 响应都不会让结果解码器返回半份数据或触发异常。
// 输入上限只约束 fuzz 测试本身，协议校验仍由 DecodeResults 执行。
func FuzzDecodeResults(fuzz *testing.F) {
	for _, seed := range []string{
		`{"version":1,"requestId":"seed","results":[]}`,
		`{"version":1,"requestId":"seed","results":[{"id":"weather","title":"北京","subtitle":"晴"}]}`,
		`{"version":1,"requestId":"seed","results":[{"title":"  标题  "}]}`,
		`{"version":2,"requestId":"seed","results":[]}`,
		`not-json`,
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > MaxResponseBytes {
			return
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return
		}

		decoded, err := DecodeResults(value)
		if err != nil {
			if !reflect.DeepEqual(decoded, ResultsRequest{}) {
				test.Fatal("解码失败时返回了半份动态搜索结果")
			}
			return
		}

		encoded, err := json.Marshal(decoded)
		if err != nil {
			test.Fatalf("编码已解码结果失败: %v", err)
		}
		var roundValue any
		if err := json.Unmarshal(encoded, &roundValue); err != nil {
			test.Fatalf("重新解析已编码结果失败: %v", err)
		}
		roundTripped, err := DecodeResults(roundValue)
		if err != nil || !reflect.DeepEqual(roundTripped, decoded) {
			test.Fatalf("动态搜索结果往返改变结果: %v", err)
		}
	})
}

// FuzzDecodeSelectResult 验证选择答复的任意 JSON 输入都能安全拒绝或完整解码。
func FuzzDecodeSelectResult(fuzz *testing.F) {
	for _, seed := range []string{
		`{"version":1,"requestId":"seed","enter":true}`,
		`{"version":1,"requestId":"seed","enter":false}`,
		`{"version":1,"requestId":"seed"}`,
		`{"version":2,"requestId":"seed","enter":true}`,
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > MaxResponseBytes {
			return
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return
		}

		decoded, err := DecodeSelectResult(value)
		if err != nil {
			if !reflect.DeepEqual(decoded, SelectResultRequest{}) {
				test.Fatal("选择答复解码失败时返回了半份数据")
			}
			return
		}

		encoded, err := json.Marshal(decoded)
		if err != nil {
			test.Fatalf("编码已解码选择答复失败: %v", err)
		}
		var roundValue any
		if err := json.Unmarshal(encoded, &roundValue); err != nil {
			test.Fatalf("重新解析已编码选择答复失败: %v", err)
		}
		roundTripped, err := DecodeSelectResult(roundValue)
		if err != nil || !reflect.DeepEqual(roundTripped, decoded) {
			test.Fatalf("选择答复往返改变结果: %v", err)
		}
	})
}
