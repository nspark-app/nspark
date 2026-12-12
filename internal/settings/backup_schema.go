package settings

import (
	"encoding/base64"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

var resolveBackupEnvelopeSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"format":     {Const: jsonschema.Ptr(any(backupFormat))},
			"version":    {Const: jsonschema.Ptr(any(float64(backupVersion)))},
			"cipher":     {Const: jsonschema.Ptr(any("aes-256-gcm"))},
			"kdf":        {Const: jsonschema.Ptr(any("argon2id"))},
			"time":       {Const: jsonschema.Ptr(any(float64(backupArgonTime)))},
			"memory":     {Const: jsonschema.Ptr(any(float64(backupArgonMemory)))},
			"threads":    {Const: jsonschema.Ptr(any(float64(backupArgonThreads)))},
			"salt":       base64String(backupSaltBytes),
			"nonce":      base64String(backupNonceBytes),
			"ciphertext": base64String(backupMaxCiphertextBytes),
		},
		Required:             []string{"format", "version", "cipher", "kdf", "time", "memory", "threads", "salt", "nonce", "ciphertext"},
		AdditionalProperties: backupFalseSchema(),
	}).Resolve(nil)
})

var resolveBackupPayloadSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	properties := make(map[string]*jsonschema.Schema, len(backupKeys))
	for _, key := range backupKeys {
		properties[key] = &jsonschema.Schema{
			Type: "string", MaxLength: jsonschema.Ptr(backupValueMaxRunes),
		}
	}
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"format":  {Const: jsonschema.Ptr(any(backupFormat))},
			"version": {Const: jsonschema.Ptr(any(float64(backupVersion)))},
			"values": {
				Type: "object", MaxProperties: jsonschema.Ptr(len(backupKeys)),
				Properties: properties, AdditionalProperties: backupFalseSchema(),
			},
		},
		Required:             []string{"format", "version", "values"},
		AdditionalProperties: backupFalseSchema(),
	}).Resolve(nil)
})

func base64String(decodedLimit int) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string", MinLength: jsonschema.Ptr(1),
		MaxLength: jsonschema.Ptr(base64.StdEncoding.EncodedLen(decodedLimit)),
		Pattern:   backupBase64Pattern,
	}
}

func backupFalseSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}
