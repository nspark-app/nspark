//go:build !windows

package syncprofile

import (
	"errors"
	"os"
	"testing"
)

func TestUnsupportedPlatformDoesNotCreateProfile(test *testing.T) {
	directory := test.TempDir()
	if profile, err := Create(test.Context(), directory, webDAVTarget()); !errors.Is(err, ErrUnsupportedPlatform) || profile != nil {
		test.Fatalf("unsupported creation = %v", err)
	}
	if profile, err := Open(test.Context(), directory); !errors.Is(err, ErrUnsupportedPlatform) || profile != nil {
		test.Fatalf("unsupported open = %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		test.Fatal("unsupported platform changed directory")
	}
}
