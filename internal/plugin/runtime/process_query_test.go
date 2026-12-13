package runtime

import (
	"testing"
)

func TestProcessQueryOutputLimit(t *testing.T) {
	t.Parallel()

	var output processQueryOutput
	if _, err := output.Write(make([]byte, processQueryMaxOutput-1)); err != nil {
		t.Fatalf("write within limit: %v", err)
	}
	if written, err := output.Write([]byte("ab")); err == nil || written != 0 {
		t.Fatalf("write beyond limit = %d, %v; want no bytes and an error", written, err)
	}
	if output.Len() != processQueryMaxOutput-1 {
		t.Fatalf("output length = %d, want %d", output.Len(), processQueryMaxOutput-1)
	}
}
