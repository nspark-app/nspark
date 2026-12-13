package manifest

import (
	"encoding/json/v2"
	"reflect"
	"testing"
)

// FuzzParse 验证任意清单字节都不会让解析器返回半份结果或触发异常。
// 模糊输入只在测试中限长，避免把 fuzz 运行本身变成无界资源消耗。
func FuzzParse(fuzz *testing.F) {
	for _, seed := range []string{
		minimalManifestJSON,
		fullManifestJSON,
		`{}`,
		`{"format":"nspark-plugin","id":"private-value"}`,
		`not-json`,
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}

		parsed, err := Parse(data)
		if err != nil {
			if !reflect.DeepEqual(parsed, Manifest{}) {
				test.Fatal("解析失败时返回了半份清单")
			}
			return
		}

		cloned := parsed.Clone()
		encoded, err := json.Marshal(cloned)
		if err != nil {
			test.Fatalf("编码已解析清单失败: %v", err)
		}
		roundTripped, err := Parse(encoded)
		if err != nil || !reflect.DeepEqual(roundTripped, cloned) {
			test.Fatalf("清单往返改变结果: %v", err)
		}
	})
}
