package syncpayload

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestNewRequiresLocalSchema(test *testing.T) {
	for name, scenario := range map[string]struct {
		version uint32
		schema  *jsonschema.Schema
	}{
		"zero version": {schema: testRecordsSchema()},
		"no schema":    {version: 1},
		"external ref": {version: 1, schema: &jsonschema.Schema{Ref: "https://example.invalid/schema"}},
	} {
		test.Run(name, func(subtest *testing.T) {
			codec, err := New(scenario.version, scenario.schema)
			if codec != nil || !errors.Is(err, ErrInvalidSchema) {
				subtest.Fatalf("New: %v", err)
			}
		})
	}
	for name, codec := range map[string]*Codec{"nil": nil, "zero": {}} {
		test.Run(name, func(subtest *testing.T) {
			if codec.Version() != 0 {
				subtest.Fatal("uninitialized codec claims support")
			}
			if data, err := codec.Encode(nil); data != nil || !errors.Is(err, ErrInvalidSchema) {
				subtest.Fatalf("Encode: %v", err)
			}
			if data, err := codec.Decode(nil); data != nil || !errors.Is(err, ErrInvalidSchema) {
				subtest.Fatalf("Decode: %v", err)
			}
		})
	}
}

func TestCodecRoundTripPreservesFieldsAndTombstones(test *testing.T) {
	codec := testCodec(test)
	snapshot := testSnapshot()
	before := snapshot.Clone()
	encoded, err := codec.Encode(snapshot)
	if err != nil {
		test.Fatal(err)
	}
	if codec.Version() != 1 || !reflect.DeepEqual(snapshot, before) {
		test.Fatal("encoding mutated snapshot or version")
	}
	decoded, err := codec.Decode(encoded)
	if err != nil || !reflect.DeepEqual(decoded, snapshot) {
		test.Fatalf("round trip: %v", err)
	}
	clear(encoded)
	if !reflect.DeepEqual(decoded, snapshot) {
		test.Fatal("decoded snapshot aliases input")
	}
	for range 10 {
		encoded, err = codec.Encode(decoded)
		if err != nil {
			test.Fatal(err)
		}
		comparison, err := codec.Encode(snapshot)
		if err != nil || !bytes.Equal(encoded, comparison) {
			test.Fatalf("encoding is not deterministic: %v", err)
		}
	}
}

func TestCodecOwnsItsDomainSchema(test *testing.T) {
	domain := testRecordsSchema()
	codec, err := New(1, domain)
	if err != nil {
		test.Fatal(err)
	}
	domain.AdditionalProperties = &jsonschema.Schema{}
	domain.Properties["preferences"] = &jsonschema.Schema{}
	snapshot := testSnapshot()
	snapshot["unknown"] = syncmerge.Record{ID: "unknown", Fields: map[string]jsontext.Value{}}
	if data, err := codec.Encode(snapshot); data != nil || !errors.Is(err, ErrInvalidPayload) {
		test.Fatalf("mutating constructor input changed codec policy: %v", err)
	}
}

func TestCodecPreservesLocalSchemaReferenceRoot(test *testing.T) {
	domain := testRecordsSchema()
	record := domain.Properties["preferences"]
	domain.Defs = map[string]*jsonschema.Schema{"record": record}
	domain.Properties["preferences"] = &jsonschema.Schema{Ref: "#/$defs/record"}
	domain.Properties["removed"] = &jsonschema.Schema{Ref: "#/$defs/record"}
	codec, err := New(1, domain)
	if err != nil {
		test.Fatalf("local reference must retain its domain root: %v", err)
	}
	data, err := codec.Encode(testSnapshot())
	if err != nil {
		test.Fatal(err)
	}
	if _, err := codec.Decode(data); err != nil {
		test.Fatal(err)
	}
	snapshot := testSnapshot()
	snapshot["preferences"].Fields["unknown"] = []byte(`"private-value"`)
	if _, err := codec.Encode(snapshot); !errors.Is(err, ErrInvalidPayload) {
		test.Fatalf("referenced whitelist was bypassed: %v", err)
	}
}

func TestCodecDoesNotRoundNumbersPastSchemaValidation(test *testing.T) {
	for name, scenario := range map[string]struct {
		value  string
		schema *jsonschema.Schema
		valid  bool
	}{
		"integer":            {value: "1", schema: &jsonschema.Schema{Type: "integer"}, valid: true},
		"integer exponent":   {value: "100e-2", schema: &jsonschema.Schema{Type: "integer"}, valid: true},
		"decimal":            {value: "0.1", schema: &jsonschema.Schema{Type: "number"}, valid: true},
		"rounds to integer":  {value: "1.00000000000000001", schema: &jsonschema.Schema{Type: "integer"}},
		"rounds to constant": {value: "9007199254740993", schema: &jsonschema.Schema{Const: jsonschema.Ptr(any(float64(9007199254740992)))}},
		"rounded decimal":    {value: "0.10000000000000001", schema: &jsonschema.Schema{Type: "number"}},
		"exponent overflow":  {value: "1e999999999", schema: &jsonschema.Schema{Type: "number"}},
		"exponent underflow": {value: "1e-999999999", schema: &jsonschema.Schema{Type: "number"}},
	} {
		test.Run(name, func(subtest *testing.T) {
			domain := &jsonschema.Schema{AdditionalProperties: &jsonschema.Schema{
				Properties: map[string]*jsonschema.Schema{"fields": {AdditionalProperties: scenario.schema}},
			}}
			codec, err := New(1, domain)
			if err != nil {
				subtest.Fatal(err)
			}
			snapshot := syncmerge.Snapshot{"record": {ID: "record", Fields: map[string]jsontext.Value{"value": []byte(scenario.value)}}}
			data, err := codec.Encode(snapshot)
			if (err == nil) != scenario.valid || err != nil && data != nil {
				subtest.Fatalf("numeric Encode: %v, valid=%v", err, scenario.valid)
			}
			wire := []byte(`{"format":"nspark.sync.payload","version":1,"records":{"record":{"tombstone":false,"fields":{"value":` + scenario.value + `}}}}`)
			decoded, err := codec.Decode(wire)
			if (err == nil) != scenario.valid || err != nil && decoded != nil {
				subtest.Fatalf("numeric Decode: %v, valid=%v", err, scenario.valid)
			}
			if scenario.valid && string(decoded["record"].Fields["value"]) != scenario.value {
				subtest.Fatal("numeric data silently changed")
			}
		})
	}
	for name, domain := range map[string]*jsonschema.Schema{
		"constant": {Const: jsonschema.Ptr(any(uint64(9007199254740993)))},
		"enum":     {Enum: []any{uint64(9007199254740993)}},
	} {
		test.Run("schema "+name, func(subtest *testing.T) {
			if codec, err := New(1, domain); codec != nil || !errors.Is(err, ErrInvalidSchema) {
				subtest.Fatalf("schema copy silently rounded a constant: %v", err)
			}
		})
	}
}

func TestEncodeRejectsInvalidSnapshots(test *testing.T) {
	codec := testCodec(test)
	for name, mutate := range map[string]func(syncmerge.Snapshot){
		"unknown record": func(snapshot syncmerge.Snapshot) { snapshot["unknown"] = syncmerge.Record{ID: "unknown"} },
		"unknown field": func(snapshot syncmerge.Snapshot) {
			snapshot["preferences"].Fields["clipboard"] = []byte(`"private-value"`)
		},
		"wrong type":            func(snapshot syncmerge.Snapshot) { snapshot["preferences"].Fields["theme"] = []byte(`3`) },
		"wrong enum":            func(snapshot syncmerge.Snapshot) { snapshot["preferences"].Fields["theme"] = []byte(`"private-value"`) },
		"duplicate field value": func(snapshot syncmerge.Snapshot) { snapshot["preferences"].Fields["theme"] = []byte(`{"x":1,"x":2}`) },
		"invalid JSON":          func(snapshot syncmerge.Snapshot) { snapshot["preferences"].Fields["theme"] = []byte(`"`) },
		"oversized value": func(snapshot syncmerge.Snapshot) {
			snapshot["preferences"].Fields["theme"] = bytes.Repeat([]byte(" "), MaxFieldBytes+1)
		},
		"tombstone data": func(snapshot syncmerge.Snapshot) { snapshot["removed"].Fields["theme"] = []byte(`"dark"`) },
		"mismatched id": func(snapshot syncmerge.Snapshot) {
			record := snapshot["preferences"]
			record.ID = "private-value"
			snapshot["preferences"] = record
		},
		"too many records": func(snapshot syncmerge.Snapshot) {
			for index := range MaxRecords + 1 {
				id := strings.Repeat("a", index+1)
				snapshot[id] = syncmerge.Record{ID: id}
			}
		},
		"long record name": func(snapshot syncmerge.Snapshot) {
			id := strings.Repeat("a", MaxNameBytes+1)
			snapshot[id] = syncmerge.Record{ID: id}
		},
	} {
		test.Run(name, func(subtest *testing.T) {
			snapshot := testSnapshot()
			mutate(snapshot)
			encoded, err := codec.Encode(snapshot)
			if encoded != nil || !errors.Is(err, ErrInvalidPayload) {
				subtest.Fatalf("Encode: %v", err)
			}
			if strings.Contains(err.Error(), "private-value") {
				subtest.Fatal("error exposes rejected input")
			}
		})
	}
}

func TestDecodeRequiresStrictDocument(test *testing.T) {
	codec := testCodec(test)
	encoded, err := codec.Encode(testSnapshot())
	if err != nil {
		test.Fatal(err)
	}
	cases := map[string][]byte{
		"empty": nil, "null": []byte(`null`), "array": []byte(`[]`), "oversized": make([]byte, MaxBytes+1),
		"duplicate":          []byte(strings.TrimSuffix(string(encoded), "}") + `,"version":1}`),
		"unknown":            []byte(strings.TrimSuffix(string(encoded), "}") + `,"private-value":"private-value"}`),
		"wrong version":      []byte(strings.Replace(string(encoded), `"version":1`, `"version":2`, 1)),
		"trailing":           append(bytes.Clone(encoded), []byte(`{}`)...),
		"unpaired surrogate": []byte(strings.Replace(string(encoded), `"dark"`, `"\ud800"`, 1)),
	}
	for name, data := range cases {
		test.Run(name, func(subtest *testing.T) {
			snapshot, err := codec.Decode(data)
			if snapshot != nil || !errors.Is(err, ErrInvalidPayload) {
				subtest.Fatalf("Decode: %v", err)
			}
			if strings.Contains(err.Error(), "private-value") {
				subtest.Fatal("error exposes rejected input")
			}
		})
	}
	var raw map[string]any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		test.Fatal(err)
	}
	for field := range raw {
		for _, mode := range []string{"missing", "null", "array"} {
			test.Run(field+"/"+mode, func(subtest *testing.T) {
				candidate := maps.Clone(raw)
				switch mode {
				case "missing":
					delete(candidate, field)
				case "null":
					candidate[field] = nil
				case "array":
					candidate[field] = []any{}
				}
				data, err := json.Marshal(candidate)
				if err != nil {
					subtest.Fatal(err)
				}
				if snapshot, err := codec.Decode(data); snapshot != nil || !errors.Is(err, ErrInvalidPayload) {
					subtest.Fatalf("Decode: %v", err)
				}
			})
		}
	}
}

func FuzzCodecRoundTrip(fuzz *testing.F) {
	codec, err := New(1, testRecordsSchema())
	if err != nil {
		fuzz.Fatal(err)
	}
	encoded, err := codec.Encode(testSnapshot())
	if err != nil {
		fuzz.Fatal(err)
	}
	fuzz.Add(encoded)
	fuzz.Add([]byte(`null`))
	fuzz.Fuzz(func(test *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		decoded, err := codec.Decode(data)
		if err != nil {
			if decoded != nil {
				test.Fatal("partial snapshot on failure")
			}
			return
		}
		encoded, err := codec.Encode(decoded)
		if err != nil {
			test.Fatal(err)
		}
		roundTrip, err := codec.Decode(encoded)
		if err != nil || !reflect.DeepEqual(decoded, roundTrip) {
			test.Fatalf("round trip changed payload: %v", err)
		}
	})
}

func testCodec(test *testing.T) *Codec {
	test.Helper()
	codec, err := New(1, testRecordsSchema())
	if err != nil {
		test.Fatal(err)
	}
	return codec
}

func testRecordsSchema() *jsonschema.Schema {
	record := &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
		"fields": {
			Properties:           map[string]*jsonschema.Schema{"theme": {Type: "string", Enum: []any{"system", "light", "dark"}}},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		},
	}}
	return &jsonschema.Schema{
		Properties:           map[string]*jsonschema.Schema{"preferences": record, "removed": record},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func testSnapshot() syncmerge.Snapshot {
	return syncmerge.Snapshot{
		"preferences": {ID: "preferences", Fields: map[string]jsontext.Value{"theme": []byte(`"dark"`)}},
		"removed":     {ID: "removed", Tombstone: true, Fields: map[string]jsontext.Value{}},
	}
}
