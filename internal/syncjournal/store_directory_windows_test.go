package syncjournal

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestStoreChecksOpenedDirectoryIdentity(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestStore(test, directory)
	root, err := os.OpenRoot(directory)
	if err != nil {
		test.Fatal(err)
	}
	defer root.Close()
	if err := store.CheckDirectory(test.Context(), root); err != nil {
		test.Fatal(err)
	}
	other, err := os.OpenRoot(test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	defer other.Close()
	if err := store.CheckDirectory(test.Context(), other); !errors.Is(err, ErrInvalidRoot) {
		test.Fatal("accepted unrelated directory handle")
	}
	if err := store.CheckDirectory(test.Context(), nil); !errors.Is(err, ErrInvalidRoot) {
		test.Fatal(err)
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if err := store.CheckDirectory(ctx, root); !errors.Is(err, context.Canceled) {
		test.Fatal(err)
	}
	if err := other.Close(); err != nil {
		test.Fatal(err)
	}
	if err := store.CheckDirectory(test.Context(), other); !errors.Is(err, ErrInvalidRoot) {
		test.Fatal(err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	if err := store.CheckDirectory(test.Context(), root); !errors.Is(err, ErrClosed) {
		test.Fatal(err)
	}
}
