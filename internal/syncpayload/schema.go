package syncpayload

import "github.com/google/jsonschema-go/jsonschema"

func payloadSchema(version uint32) *jsonschema.Schema {
	nameSchema := func() *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(MaxNameBytes),
			Pattern: `^[^\x00-\x1f\x7f]+$`,
		}
	}
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"format":  {Const: jsonschema.Ptr(any(Format))},
			"version": {Const: jsonschema.Ptr(any(float64(version)))},
			"records": {
				Type: "object", MaxProperties: jsonschema.Ptr(MaxRecords), PropertyNames: nameSchema(),
				AdditionalProperties: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"tombstone": {Type: "boolean"},
						"fields":    {Type: "object", MaxProperties: jsonschema.Ptr(MaxFields), PropertyNames: nameSchema()},
					},
					Required: []string{"tombstone", "fields"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
					If:   &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"tombstone": {Const: jsonschema.Ptr(any(true))}}},
					Then: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"fields": {MaxProperties: jsonschema.Ptr(0)}}},
				},
			},
		},
		Required: []string{"format", "version", "records"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}
