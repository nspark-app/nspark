package runtime

import (
	"io"
	"strings"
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
	if written, err := output.Write([]byte("a")); err == nil || written != 0 {
		t.Fatal("accepted more output after the limit was exceeded")
	}
	if output.buffer.Len() != processQueryMaxOutput-1 {
		t.Fatalf("output length = %d, want %d", output.buffer.Len(), processQueryMaxOutput-1)
	}
}

func TestProcessQueryOutputCopyLimit(t *testing.T) {
	t.Parallel()
	var output processQueryOutput
	source := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", processQueryMaxOutput+1))}
	if _, err := io.Copy(&output, source); err == nil || output.buffer.Len() > processQueryMaxOutput || !output.exceeded {
		t.Fatalf("copy beyond limit: size=%d, error=%v", output.buffer.Len(), err)
	}
}
