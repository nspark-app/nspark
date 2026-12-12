//go:build windows && integration

package synccredential

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const credentialTestIDEnv = "NSPARK_CREDENTIAL_TEST_ID"

func TestNativeCredentialStoreLifecycle(test *testing.T) {
	store := New()
	id := "test" + NewID()
	otherID := "test" + NewID()
	for _, candidate := range []string{id, otherID} {
		if _, err := store.Get(candidate); !errors.Is(err, ErrNotFound) {
			test.Fatalf("test requires a previously absent random target: %v", err)
		}
		test.Cleanup(func() {
			if err := store.Delete(candidate); err != nil {
				test.Errorf("remove owned test credential: %v", err)
			}
		})
	}
	secret := []byte("NSpark-credential-test-only\x00中文")
	before := bytes.Clone(secret)
	if err := store.Set(id, secret); err != nil {
		test.Fatal(err)
	}
	if err := store.Set(otherID, []byte("other-test-credential")); err != nil {
		test.Fatal(err)
	}
	if !bytes.Equal(secret, before) {
		test.Fatal("native write changed caller buffer")
	}
	read, err := New().Get(id)
	if err != nil || !bytes.Equal(read, secret) {
		test.Fatalf("native round trip: %v", err)
	}
	clear(read)

	command := exec.CommandContext(test.Context(), os.Args[0], "-test.run=^TestNativeCredentialReadHelper$", "-test.count=1")
	command.Env = append(command.Environ(), credentialTestIDEnv+"="+id)
	if output, err := command.CombinedOutput(); err != nil {
		test.Fatalf("cross-process credential read: %v\n%s", err, output)
	}
	maximum := bytes.Repeat([]byte{0xff}, MaxSecretBytes)
	if err := store.Set(id, maximum); err != nil {
		test.Fatal(err)
	}
	if err := store.Set(id, make([]byte, MaxSecretBytes+1)); !errors.Is(err, ErrInvalidInput) {
		test.Fatalf("oversized write: %v", err)
	}
	read, err = New().Get(id)
	if err != nil || !bytes.Equal(read, maximum) {
		test.Fatalf("invalid replacement changed old secret: %v", err)
	}
	clear(read)
	if err := store.Delete(id); err != nil {
		test.Fatal(err)
	}
	if _, err := store.Get(id); !errors.Is(err, ErrNotFound) {
		test.Fatalf("deleted credential remains: %v", err)
	}
	read, err = store.Get(otherID)
	if err != nil || string(read) != "other-test-credential" {
		test.Fatalf("delete affected another credential: %v", err)
	}
	clear(read)
}

func TestNativeCredentialReadHelper(test *testing.T) {
	id := os.Getenv(credentialTestIDEnv)
	if id == "" {
		test.Skip("only run as the owned credential test subprocess")
	}
	if !strings.HasPrefix(id, "test") {
		test.Fatal("helper only accepts test targets")
	}
	secret, err := New().Get(id)
	if err != nil {
		test.Fatal(err)
	}
	defer clear(secret)
	if !bytes.Equal(secret, []byte("NSpark-credential-test-only\x00中文")) {
		test.Fatal("cross-process credential content mismatch")
	}
}
