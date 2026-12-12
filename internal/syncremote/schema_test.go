package syncremote

import (
	"errors"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestSchemasResolve(t *testing.T) {
	for name, resolve := range map[string]func() (*jsonschema.Resolved, error){
		"webdav write": webDAVWriteSchema, "github write": githubWriteSchema,
		"github repository": githubRepositorySchema, "github read": githubReadSchema,
		"github write response": githubWriteResponseSchema,
	} {
		t.Run(name, func(test *testing.T) {
			if _, err := resolve(); err != nil {
				test.Fatal(err)
			}
		})
	}
}

func TestWriteObjectSizeBoundary(t *testing.T) {
	schema, err := webDAVWriteSchema()
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name string
		size int
		want error
	}{
		{name: "empty"}, {name: "at limit", size: 8}, {name: "over limit", size: 9, want: ErrTooLarge},
	} {
		t.Run(testCase.name, func(test *testing.T) {
			err := validateWrite(make([]byte, testCase.size), WriteOptions{RequireAbsent: true}, 8, schema)
			if !errors.Is(err, testCase.want) {
				test.Fatalf("validateWrite() = %v, want %v", err, testCase.want)
			}
		})
	}
}
