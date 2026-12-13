package market

import (
	"encoding/json/v2"
	"reflect"
	"testing"
)

// FuzzParseCatalog 验证任意目录 JSON 都不会返回半份目录或触发异常。
// 目录内容在真实网络入口已受字节上限约束，这里同样限制 fuzz 输入规模。
func FuzzParseCatalog(fuzz *testing.F) {
	for _, seed := range []string{
		`{"formatVersion":1,"plugins":[]}`,
		validCatalogJSON,
		`{"formatVersion":2,"plugins":[]}`,
		`{"formatVersion":1,"plugins":[{"id":"BAD"}]}`,
		`not-json`,
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if int64(len(data)) > defaultMaxCatalogBytes {
			return
		}
		catalog, err := ParseCatalog(data)
		if err != nil {
			if !reflect.DeepEqual(catalog, Catalog{}) {
				test.Fatal("目录解析失败时返回了半份目录")
			}
			return
		}

		encoded, err := json.Marshal(catalog)
		if err != nil {
			test.Fatalf("编码已解析目录失败: %v", err)
		}
		roundTripped, err := ParseCatalog(encoded)
		if err != nil || !reflect.DeepEqual(roundTripped, catalog) {
			test.Fatalf("目录往返改变结果: %v", err)
		}
	})
}

// FuzzParseThirdPartyManifest 验证 README 中的第三方元数据 fence 能安全拒绝任意文本。
func FuzzParseThirdPartyManifest(fuzz *testing.F) {
	for _, seed := range []string{
		"本文\n```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.example.plugin\",\"name\":\"示例\"}\n```\n",
		"```nspark-plugin\n{}\n```",
		"```nspark-plugin\nnot-json\n```",
		"no metadata",
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > maxThirdPartyManifestSize {
			return
		}
		metadata, err := parseThirdPartyManifest(data)
		if err != nil && !reflect.DeepEqual(metadata, ThirdPartyManifest{}) {
			test.Fatalf("第三方元数据解析失败时返回了半份数据: %+v", metadata)
		}
	})
}
