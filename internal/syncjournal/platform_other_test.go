//go:build !windows

package syncjournal

import (
	"errors"
	"os"
	"testing"
)

func TestUnsupportedPlatformDoesNotCreateFiles(test *testing.T) {
	directory := test.TempDir()
	if store, err := Open(directory, testProfile); !errors.Is(err, ErrUnsupportedPlatform) {
		store.Close()
		test.Fatal(err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		test.Fatalf("unsupported Open changed directory: %v, %v", entries, err)
	}
}
