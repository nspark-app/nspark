package syncproto

import (
	"encoding/base64"
	"fmt"
	"math"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

var resolveEnvelopeSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	version := func() *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "integer", Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(float64(math.MaxUint32)),
		}
	}
	identifier := func(limit int) *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(limit), Pattern: `^[A-Za-z0-9._:-]+$`,
		}
	}
	encodedBytes := func(decodedLimit int) *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(base64.StdEncoding.EncodedLen(decodedLimit)),
		}
	}
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"protocol":      {Const: jsonschema.Ptr(any(ProtocolName))},
			"version":       version(),
			"schemaVersion": version(),
			"kdf":           identifier(maxAlgorithmChars),
			"aead":          identifier(maxAlgorithmChars),
			"generation":    identifier(maxGenerationChars),
			"salt":          encodedBytes(maxSaltDecodedBytes),
			"nonce":         encodedBytes(maxNonceDecodedBytes),
			"ciphertext":    encodedBytes(maxCiphertextDecodedBytes),
		},
		Required:             []string{"protocol", "version", "schemaVersion", "kdf", "aead", "generation", "salt", "nonce", "ciphertext"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

var resolvePlaintextSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"generation": {
				Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(maxGenerationChars),
				Pattern: `^[A-Za-z0-9._:-]+$`,
			},
			"dataBytes": {Type: "integer", Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(float64(MaxPlaintextBytes))},
		},
		Required: []string{"generation", "dataBytes"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

func validatePlaintext(payload Plaintext) error {
	schema, err := resolvePlaintextSchema()
	if err != nil {
		return ErrInvalidPlaintext
	}
	// 只向校验器提交长度，不复制或字符串化秘密载荷。
	if err := schema.Validate(map[string]any{
		"generation": payload.Generation, "dataBytes": float64(len(payload.Data)),
	}); err != nil {
		return ErrInvalidPlaintext
	}
	return nil
}

func validateShape(raw any) error {
	schema, err := resolveEnvelopeSchema()
	if err != nil {
		return fmt.Errorf("%w: internal schema", ErrInvalidEnvelope)
	}
	if err := schema.Validate(raw); err != nil {
		return fmt.Errorf("%w: shape", ErrInvalidEnvelope)
	}
	return nil
}
