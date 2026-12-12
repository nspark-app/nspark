package syncremote

import (
	"encoding/json/v2"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	strongETagPattern = `^"[\x21\x23-\x7e]*"$`
	blobSHAPattern    = `^[0-9a-f]{40}$`
)

var webDAVWriteSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return writeSchema(strongETagPattern).Resolve(nil)
})

var githubWriteSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return writeSchema(blobSHAPattern).Resolve(nil)
})

var githubRepositorySchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	part := func() *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "string", MaxLength: jsonschema.Ptr(100), Pattern: `^[A-Za-z0-9][A-Za-z0-9._-]*$`,
		}
	}
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"owner": part(), "repository": part(),
			"path": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(1024), Pattern: `^[^\x00-\x1f\x7f\\]+$`},
		},
		Required: []string{"owner", "repository", "path"},
	}).Resolve(nil)
})

var githubReadSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"type":     {Const: jsonschema.Ptr(any("file"))},
			"encoding": {Const: jsonschema.Ptr(any("base64"))},
			"content":  {Type: "string", MaxLength: jsonschema.Ptr(maxGitHubResponseBytes)},
			"sha":      {Type: "string", Pattern: blobSHAPattern},
			"size":     {Type: "integer", Minimum: jsonschema.Ptr(0.0), Maximum: jsonschema.Ptr(float64(MaxGitHubFileBytes))},
		},
		Required: []string{"type", "encoding", "content", "sha", "size"},
	}).Resolve(nil)
})

var githubWriteResponseSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"content": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"sha": {Type: "string", Pattern: blobSHAPattern},
				},
				Required: []string{"sha"},
			},
		},
		Required: []string{"content"},
	}).Resolve(nil)
})

func writeSchema(versionPattern string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"expectedVersion": {Type: "string", MaxLength: jsonschema.Ptr(1024)},
			"requireAbsent":   {Type: "boolean"},
			"commitMessage": {
				Type: "string", MaxLength: jsonschema.Ptr(maxCommitMessageChars), Pattern: `^[^\x00-\x1f\x7f]*$`,
			},
		},
		Required: []string{"expectedVersion", "requireAbsent", "commitMessage"},
		OneOf: []*jsonschema.Schema{
			{Properties: map[string]*jsonschema.Schema{
				"requireAbsent":   {Const: jsonschema.Ptr(any(true))},
				"expectedVersion": {Const: jsonschema.Ptr(any(""))},
			}},
			{Properties: map[string]*jsonschema.Schema{
				"requireAbsent":   {Const: jsonschema.Ptr(any(false))},
				"expectedVersion": {Pattern: versionPattern},
			}},
		},
	}
}

func validateWrite(data []byte, options WriteOptions, limit int, schema *jsonschema.Resolved) error {
	if len(data) > limit {
		return ErrTooLarge
	}
	encoded, err := json.Marshal(options)
	if err != nil {
		return ErrInvalidRequest
	}
	var raw any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return ErrInvalidRequest
	}
	if err := schema.Validate(raw); err != nil {
		return ErrInvalidRequest
	}
	return nil
}

func decodeResponse(data []byte, schema *jsonschema.Resolved, target any) error {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return ErrResponse
	}
	if err := schema.Validate(raw); err != nil {
		return ErrResponse
	}
	if err := json.Unmarshal(data, target); err != nil {
		return ErrResponse
	}
	return nil
}
