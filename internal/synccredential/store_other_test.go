//go:build !windows

package synccredential

import (
	"errors"
	"testing"
)

func TestUnsupportedPlatformNeverFallsBackToPlaintext(test *testing.T) {
	store := New()
	id := NewID()
	secret, err := store.Get(id)
	if secret != nil || !errors.Is(err, ErrUnsupportedPlatform) {
		test.Fatalf("Get: %v", err)
	}
	if err := store.Set(id, []byte("test-only-secret")); !errors.Is(err, ErrUnsupportedPlatform) {
		test.Fatalf("Set: %v", err)
	}
	if err := store.Delete(id); !errors.Is(err, ErrUnsupportedPlatform) {
		test.Fatalf("Delete: %v", err)
	}
}
