package synccredential

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestNewIDIsValidAndDistinct(test *testing.T) {
	store := &Store{backend: &memoryBackend{}}
	seen := make(map[string]bool)
	for range 100 {
		id := NewID()
		if seen[id] {
			test.Fatal("generated duplicate ID")
		}
		seen[id] = true
		target, err := store.target(id)
		if err != nil || target != targetPrefix+id {
			test.Fatalf("invalid generated ID: %v", err)
		}
	}
}

func TestStoreRoundTripAndNamespace(test *testing.T) {
	storage := &memoryBackend{values: make(map[string][]byte)}
	store := &Store{backend: storage}
	id := NewID()
	secret := []byte("test-only-secret\x00中文")
	if err := store.Set(id, secret); err != nil {
		test.Fatal(err)
	}
	if !bytes.Equal(storage.values[targetPrefix+id], secret) || len(storage.values) != 1 {
		test.Fatal("write escaped application namespace")
	}
	read, err := store.Get(id)
	if err != nil || !bytes.Equal(read, secret) {
		test.Fatalf("Get: %v", err)
	}
	clear(read)
	read, err = store.Get(id)
	if err != nil || !bytes.Equal(read, secret) {
		test.Fatalf("returned value aliases backend: %v", err)
	}
	if err := store.Set(id, []byte("replacement")); err != nil {
		test.Fatal(err)
	}
	read, err = store.Get(id)
	if err != nil || string(read) != "replacement" {
		test.Fatalf("replacement: %v", err)
	}
	if err := store.Delete(id); err != nil {
		test.Fatal(err)
	}
	read, err = store.Get(id)
	if read != nil || !errors.Is(err, ErrNotFound) {
		test.Fatalf("deleted credential: %v", err)
	}
	if err := store.Delete(id); err != nil {
		test.Fatalf("repeated delete: %v", err)
	}
}

func TestStoreRejectsInvalidInputWithoutBackendCalls(test *testing.T) {
	storage := &memoryBackend{}
	store := &Store{backend: storage}
	for name, id := range map[string]string{
		"empty": "", "short": "short", "long": strings.Repeat("a", 65),
		"too short base32": strings.Repeat("a", 25),
		"readable account": "john-smith-12345678", "digit outside base32": strings.Repeat("0", 26),
		"hyphen in long id": "john-smith-abcdefghijklmnopqrstu",
		"slash":             "valid-prefix/escape", "backslash": `valid-prefix\escape`,
		"colon": "valid-prefix:escape", "upper case": "INVALID-UPPER-CASE", "unicode": "invalid-中文-identifier",
		"newline": "valid-identifier\n", "nul": "valid-identifier\x00", "space": "invalid id value",
	} {
		test.Run(name, func(subtest *testing.T) {
			read, err := store.Get(id)
			if read != nil || !errors.Is(err, ErrInvalidInput) {
				subtest.Fatalf("Get: %v", err)
			}
			if err := store.Set(id, []byte("test-only-secret")); !errors.Is(err, ErrInvalidInput) {
				subtest.Fatalf("Set: %v", err)
			}
			if err := store.Delete(id); !errors.Is(err, ErrInvalidInput) {
				subtest.Fatalf("Delete: %v", err)
			}
		})
	}
	for name, secret := range map[string][]byte{"empty": nil, "oversized": make([]byte, MaxSecretBytes+1)} {
		test.Run(name, func(subtest *testing.T) {
			if err := store.Set(NewID(), secret); !errors.Is(err, ErrInvalidInput) {
				subtest.Fatalf("Set: %v", err)
			}
		})
	}
	if storage.calls != 0 {
		test.Fatal("invalid input reached credential backend")
	}
}

func TestStoreNilAndZeroValueFailClosed(test *testing.T) {
	for name, store := range map[string]*Store{"nil": nil, "zero": {}} {
		test.Run(name, func(subtest *testing.T) {
			id := NewID()
			read, err := store.Get(id)
			if read != nil || !errors.Is(err, ErrUnavailable) {
				subtest.Fatalf("Get: %v", err)
			}
			if err := store.Set(id, []byte("test-only-secret")); !errors.Is(err, ErrUnavailable) {
				subtest.Fatalf("Set: %v", err)
			}
			if err := store.Delete(id); !errors.Is(err, ErrUnavailable) {
				subtest.Fatalf("Delete: %v", err)
			}
		})
	}
}

func TestStoreSizeBoundaries(test *testing.T) {
	store := &Store{backend: &memoryBackend{values: make(map[string][]byte)}}
	for _, size := range []int{1, MaxSecretBytes} {
		id := NewID()
		value := bytes.Repeat([]byte{0xff}, size)
		if err := store.Set(id, value); err != nil {
			test.Fatal(err)
		}
		read, err := store.Get(id)
		if err != nil || !bytes.Equal(value, read) {
			test.Fatalf("boundary round trip: %v", err)
		}
	}
}

func TestStoreBackendFailuresReturnNoSecret(test *testing.T) {
	for name, scenario := range map[string]struct {
		secret []byte
		err    error
		want   error
	}{
		"unavailable": {secret: []byte("private-value"), err: ErrUnavailable, want: ErrUnavailable},
		"empty":       {secret: []byte{}, want: ErrInvalidCredential},
		"too large":   {secret: bytes.Repeat([]byte{0xff}, MaxSecretBytes+1), want: ErrInvalidCredential},
	} {
		test.Run(name, func(subtest *testing.T) {
			store := &Store{backend: &failingBackend{secret: scenario.secret, err: scenario.err}}
			read, err := store.Get(NewID())
			if read != nil || !errors.Is(err, scenario.want) {
				subtest.Fatalf("Get: %v", err)
			}
			if !bytes.Equal(scenario.secret, make([]byte, len(scenario.secret))) {
				subtest.Fatal("failed read left backend-owned secret uncleared")
			}
		})
	}
	store := &Store{backend: &failingBackend{err: ErrUnavailable}}
	if err := store.Set(NewID(), []byte("test-only-secret")); !errors.Is(err, ErrUnavailable) {
		test.Fatalf("Set: %v", err)
	}
	if err := store.Delete(NewID()); !errors.Is(err, ErrUnavailable) {
		test.Fatalf("Delete must not hide store failures: %v", err)
	}
}

type memoryBackend struct {
	values map[string][]byte
	calls  int
}

func (storage *memoryBackend) get(target string) ([]byte, error) {
	storage.calls++
	value, ok := storage.values[target]
	if !ok {
		return nil, ErrNotFound
	}
	return bytes.Clone(value), nil
}

func (storage *memoryBackend) set(target string, secret []byte) error {
	storage.calls++
	storage.values[target] = bytes.Clone(secret)
	return nil
}

func (storage *memoryBackend) delete(target string) error {
	storage.calls++
	if _, ok := storage.values[target]; !ok {
		return ErrNotFound
	}
	delete(storage.values, target)
	return nil
}

type failingBackend struct {
	secret []byte
	err    error
}

func (storage *failingBackend) get(string) ([]byte, error) {
	return storage.secret, storage.err
}

func (storage *failingBackend) set(string, []byte) error {
	return storage.err
}

func (storage *failingBackend) delete(string) error {
	return storage.err
}
