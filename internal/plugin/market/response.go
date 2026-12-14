package market

import (
	"encoding/json/v2"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// 完整空数组可以更新缓存。缺失、null 或 GitHub 明确标记不完整的响应须保留旧快照。
var catalogResponse = responseSchema(&jsonschema.Schema{
	Type: "object", Required: []string{"plugins"},
	Properties: map[string]*jsonschema.Schema{"plugins": {Type: "array"}},
})

var searchResponse = responseSchema(&jsonschema.Schema{
	Type: "object", Required: []string{"items"},
	Properties: map[string]*jsonschema.Schema{
		"incomplete_results": {Const: jsonschema.Ptr(any(false))},
		"items": {Type: "array", Items: &jsonschema.Schema{
			Type: "object", Required: []string{"full_name"},
			Properties: map[string]*jsonschema.Schema{"full_name": {Type: "string", MinLength: jsonschema.Ptr(1)}},
		}},
	},
})

var releasesResponse = responseSchema(&jsonschema.Schema{
	Type: "array", Items: &jsonschema.Schema{Type: "object"},
})

// 只检查列表完整性，条目仍按各自来源的元数据和版本规则筛选。
func responseSchema(schema *jsonschema.Schema) func([]byte) error {
	resolve := sync.OnceValues(func() (*jsonschema.Resolved, error) { return schema.Resolve(nil) })
	return func(data []byte) error {
		resolved, err := resolve()
		if err != nil {
			return err
		}
		var raw any
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		return resolved.Validate(raw)
	}
}
