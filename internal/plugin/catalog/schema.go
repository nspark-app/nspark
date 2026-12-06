package catalog

import (
	"math"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// resolveRecordSchema 只构建并解析一次记录 schema。
var resolveRecordSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return buildRecordSchema().Resolve(nil)
})

// buildRecordSchema 构造安装记录的 JSON Schema。
//
// schema 负责对象形状、必需字段、字段类型、字符串边界和事务 ID 形态；
// 记录版本、来源种类、文件名、目录身份和清单语义仍由 Parse/validateFields
// 处理，以便返回可区分的哨兵错误。
func buildRecordSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"formatVersion": uint32Schema(0),
			"transactionId": transactionIDSchema(),
			"directory":     boundedString(0, maxDirectoryLength),
			"enabled":       {Type: "boolean"},
			"source":        sourceSchema(),
			// 清单结构由 manifest.Parse 负责；这里只要求它是对象。
			"manifest": {Type: "object"},
		},
		Required: []string{
			"formatVersion",
			"transactionId",
			"directory",
			"enabled",
			"source",
			"manifest",
		},
		AdditionalProperties: falseSchema(),
	}
}

// sourceSchema 声明来源对象的形状，只允许 kind 与 name 两个字段。
func sourceSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"kind": boundedString(0, maxSourceKindLength),
			"name": boundedString(0, maxSourceNameLength),
		},
		Required:             []string{"kind", "name"},
		AdditionalProperties: falseSchema(),
	}
}

// transactionIDSchema 声明 26 位大写 Base32 事务 ID。
func transactionIDSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(transactionIDLength),
		MaxLength: jsonschema.Ptr(transactionIDLength),
		Pattern:   `^[A-Z2-7]{26}$`,
	}
}

// boundedString 返回限制最小/最大字符数的字符串 schema。
func boundedString(minLength, maxLength int) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(minLength),
		MaxLength: jsonschema.Ptr(maxLength),
	}
}

// uint32Schema 返回限定在 uint32 范围且不小于 minValue 的整数 schema。
func uint32Schema(minValue uint32) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:    "integer",
		Minimum: jsonschema.Ptr(float64(minValue)),
		Maximum: jsonschema.Ptr(float64(math.MaxUint32)),
	}
}

// falseSchema 返回拒绝任意值的 schema，用于禁止额外字段。
func falseSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}
