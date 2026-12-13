package manifest

import (
	"math"

	"github.com/google/jsonschema-go/jsonschema"
)

// buildManifestSchema 构造 manifest.json 的 JSON Schema。
//
// schema 负责结构、必需字段、字段类型、字符串/数组边界和 ID 形态；
// 格式标识、精确版本、路径可映射性和语义化版本等业务语义仍由 Parse 中的
// 显式检查处理，以便返回可区分的哨兵错误。
func buildManifestSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"format":             boundedString(1, 64),
			"formatVersion":      uint32Schema(0),
			"target":             boundedString(1, 64),
			"id":                 idSchema(),
			"name":               boundedString(1, maxNameLength),
			"version":            boundedString(1, 64),
			"entry":              boundedString(1, maxPathLength),
			"description":        boundedString(0, maxDescriptionLen),
			"category":           boundedString(0, maxCategoryLength),
			"icon":               boundedString(1, maxPathLength),
			"keywords":           stringArray(1, maxKeywordLength, maxKeywords),
			"hostApiVersion":     uint32Schema(1),
			"runtime":            runtimeSchema(),
			"dataSchemaVersion":  uint32Schema(0),
			"dataMigrationEntry": boundedString(1, 64),
			// 能力名格式尚未定稿，只限制非空、长度、数量和唯一性，不冻结字符集。
			"capabilities": stringArray(1, maxCapabilityLength, maxCapabilities),
			"singleton":    {Type: "boolean"},
			"entries": {
				Type:     "array",
				MaxItems: jsonschema.Ptr(maxEntries),
				Items: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"code":     boundedString(1, 64),
						"title":    boundedString(1, maxEntryTitleLength),
						"mode":     boundedString(0, 16),
						"type":     boundedString(0, 16),
						"keywords": stringArray(1, maxKeywordLength, maxKeywords),
						"params": {
							Type:                 "object",
							MaxProperties:        jsonschema.Ptr(maxEntryParams),
							AdditionalProperties: boundedString(0, maxParamValueLength),
						},
						"mainPush":   {Type: "boolean"},
						"extensions": stringArray(1, maxExtensionLength, maxExtensions),
						"match":      boundedString(1, maxRegexLength),
						"fileType":   boundedString(0, 16),
						"minLength":  uint32Schema(0),
						"maxLength":  uint32Schema(0),
						"exclude":    boundedString(0, maxExcludeLength),
						"regex":      boundedString(0, maxRegexLength),
					},
					Required:             []string{"code", "title"},
					AdditionalProperties: falseSchema(),
				},
			},
			"processes": {
				Type:     "array",
				MaxItems: jsonschema.Ptr(maxProcesses),
				Items: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"id":               boundedString(1, maxProcessIDLength),
						"path":             boundedString(1, maxPathLength),
						"workingDirectory": boundedString(0, maxPathLength),
					},
					Required:             []string{"id", "path"},
					AdditionalProperties: falseSchema(),
				},
			},
		},
		Required:             []string{"format", "formatVersion", "target", "id", "name", "version", "entry", "hostApiVersion", "runtime"},
		AdditionalProperties: falseSchema(),
	}
}

// idSchema 声明插件 ID 的文本边界与形态。
func idSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(minIDLength),
		MaxLength: jsonschema.Ptr(maxIDLength),
		Pattern:   idPattern,
	}
}

// runtimeSchema 声明 NSGo 运行时要求对象，只允许 nsgo 一个字段。
func runtimeSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"nsgo": boundedString(1, 64),
		},
		Required:             []string{"nsgo"},
		AdditionalProperties: falseSchema(),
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

// stringArray 返回带条目边界、唯一性约束的字符串数组 schema。
func stringArray(minItemLength, maxItemLength, maxItems int) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "array",
		Items:       boundedString(minItemLength, maxItemLength),
		MaxItems:    jsonschema.Ptr(maxItems),
		UniqueItems: true,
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
