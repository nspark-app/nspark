package syncprofile

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

func createProfile(test *testing.T, directory string) *Profile {
	test.Helper()
	profile, err := Create(test.Context(), directory, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { _ = profile.Close() })
	return profile
}

func TestProfileCreateOpenAndLock(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	profile := createProfile(test, directory)
	id := profile.ID()
	if id == "" || id != profile.journal.Profile() || profile.Target() != webDAVTarget() {
		test.Fatal("target, credential ID and journal are not paired")
	}
	if duplicate, err := Create(test.Context(), directory, githubTarget()); !errors.Is(err, ErrExists) || duplicate != nil {
		test.Fatalf("replaced existing profile: %v", err)
	}
	if duplicate, err := Open(test.Context(), directory); !errors.Is(err, syncjournal.ErrLocked) || duplicate != nil {
		test.Fatalf("opened profile twice: %v", err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	reopened, err := Open(test.Context(), directory)
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	if reopened.ID() != id || reopened.Target() != profile.Target() {
		test.Fatal("reopening changed immutable target")
	}
	state, err := reopened.journal.Load(test.Context())
	if err != nil || state.Revision != "" || state.Pending != nil {
		test.Fatal("creating/opening profile staged a sync transaction")
	}
	other := createProfile(test, test.TempDir())
	if other.ID() == id {
		test.Fatal("new profile reused old credential identity")
	}
}

func TestProfileRejectsMissingCorruptOrNonregularFile(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name      string
		directory bool
		data      []byte
	}{
		{name: "missing"},
		{name: "empty", data: []byte{}},
		{name: "corrupt", data: []byte(`{"password":"private"}`)},
		{name: "oversized", data: bytes.Repeat([]byte(" "), maxProfileBytes+1)},
		{name: "directory", directory: true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			directory := test.TempDir()
			filename := filepath.Join(directory, profileFilename)
			if testCase.directory {
				if err := os.Mkdir(filename, 0o700); err != nil {
					test.Fatal(err)
				}
			} else if testCase.data != nil {
				if err := os.WriteFile(filename, testCase.data, 0o600); err != nil {
					test.Fatal(err)
				}
			}
			want := ErrInvalidProfile
			if testCase.name == "missing" {
				want = ErrNotConfigured
			}
			if profile, err := Open(test.Context(), directory); !errors.Is(err, want) || profile != nil {
				test.Fatalf("invalid/missing file result = %v", err)
			}
			if testCase.data != nil {
				data, err := os.ReadFile(filename)
				if err != nil || !bytes.Equal(data, testCase.data) {
					test.Fatal("failed open changed evidence")
				}
			}
		})
	}
}

func TestProfileRevalidatesBeforeOperations(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	profile := createProfile(test, directory)
	other, data := testDocument(test)
	if other.ID == profile.ID() {
		test.Fatal("fixture identities collided")
	}
	if err := os.WriteFile(filepath.Join(directory, profileFilename), data, 0o600); err != nil {
		test.Fatal(err)
	}
	if _, finish, err := profile.begin(test.Context()); !errors.Is(err, ErrChanged) || finish != nil {
		test.Fatalf("changed identity accepted: %v", err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
}

func TestProfileRejectsJournalFromAnotherTarget(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	profile := createProfile(test, directory)
	cipher, err := syncproto.NewCipher(2)
	if err != nil {
		test.Fatal(err)
	}
	sealed, err := cipher.Seal(test.Context(), []byte("test-only-passphrase"), syncproto.Plaintext{
		Generation: "test-generation", Data: []byte(`{"value":true}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	if _, err := profile.journal.Stage(test.Context(), "", syncjournal.Pending{
		Before: sealed, Candidate: sealed, RequireAbsent: true,
	}); err != nil {
		test.Fatal(err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	_, replacement := testDocument(test)
	if err := os.WriteFile(filepath.Join(directory, profileFilename), replacement, 0o600); err != nil {
		test.Fatal(err)
	}
	if reopened, err := Open(test.Context(), directory); !errors.Is(err, syncjournal.ErrInvalidState) || reopened != nil {
		test.Fatalf("unrelated journal adopted: %v", err)
	}
	if err := os.Remove(filepath.Join(directory, profileFilename)); err != nil {
		test.Fatal(err)
	}
	if replacement, err := Create(test.Context(), directory, githubTarget()); !errors.Is(err, syncjournal.ErrInvalidState) || replacement != nil {
		test.Fatalf("new identity adopted orphaned journal: %v", err)
	}
}

func TestProfileReportsPendingRecovery(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	profile := createProfile(test, directory)
	cipher, err := syncproto.NewCipher(2)
	if err != nil {
		test.Fatal(err)
	}
	sealed, err := cipher.Seal(test.Context(), []byte("test-only-passphrase"), syncproto.Plaintext{
		Generation: "test-generation", Data: []byte(`{"value":true}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	if _, err := profile.journal.Stage(test.Context(), "", syncjournal.Pending{
		Before: sealed, Candidate: sealed, RequireAbsent: true,
	}); err != nil {
		test.Fatal(err)
	}
	pending, err := profile.HasPendingRecovery(test.Context())
	if err != nil || !pending {
		test.Fatalf("HasPendingRecovery() = %v, %v", pending, err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
}

func TestProfileCancellationAndInvalidRoots(test *testing.T) {
	test.Parallel()
	for _, directory := range []string{"", ".", filepath.Join(test.TempDir(), "missing")} {
		if profile, err := Create(test.Context(), directory, webDAVTarget()); !errors.Is(err, ErrInvalidProfile) || profile != nil {
			test.Fatalf("invalid root accepted: %v", err)
		}
	}
	directory := test.TempDir()
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if profile, err := Create(ctx, directory, webDAVTarget()); !errors.Is(err, context.Canceled) || profile != nil {
		test.Fatalf("canceled creation = %v", err)
	}
	if profile, err := Open(ctx, directory); !errors.Is(err, context.Canceled) || profile != nil {
		test.Fatalf("canceled open = %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		test.Fatal("canceled operation changed directory")
	}
	profile := createProfile(test, directory)
	ctx, cancel = context.WithCancel(test.Context())
	owned, err := newOwnedFixture(ctx, profile)
	if err != nil {
		test.Fatal(err)
	}
	cancel()
	if _, finish, err := owned.begin(test.Context()); !errors.Is(err, ErrClosed) || finish != nil {
		test.Fatalf("expired lifetime accepted work: %v", err)
	}
	_ = owned.Close()
	var absent *Profile
	if absent.ID() != "" || absent.Target() != (Target{}) || absent.Close() != nil {
		test.Fatal("nil profile cleanup failed")
	}
}

func TestEnsureDirectoryCreatesOnlyFixedChild(test *testing.T) {
	test.Parallel()
	parent := test.TempDir()
	for _, name := range []string{"", ".", "..", "child/../escape", `child\\escape`} {
		if path, err := EnsureDirectory(test.Context(), parent, name); !errors.Is(err, ErrInvalidProfile) || path != "" {
			test.Fatalf("invalid child %q accepted: %v", name, err)
		}
	}
	path, err := EnsureDirectory(test.Context(), parent, "sync")
	if err != nil || path != filepath.Join(parent, "sync") {
		test.Fatalf("create fixed child: %q, %v", path, err)
	}
	marker := filepath.Join(path, "retain")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}
	if again, err := EnsureDirectory(test.Context(), parent, "sync"); err != nil || again != path {
		test.Fatalf("reuse fixed child: %q, %v", again, err)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "keep" {
		test.Fatal("reusing the directory modified existing data")
	}
}

func newOwnedFixture(ctx context.Context, profile *Profile) (*Profile, error) {
	directory := profile.root.Name()
	if err := profile.Close(); err != nil {
		return nil, err
	}
	return Open(ctx, directory)
}

func TestProfileTargetChangesCannotRetainIdentity(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	profile := createProfile(test, directory)
	data := profile.document
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	data.Target.Endpoint = "https://other.example.test/data.enc"
	encoded, err := json.Marshal(data)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, profileFilename), encoded, 0o600); err != nil {
		test.Fatal(err)
	}
	if opened, err := Open(test.Context(), directory); !errors.Is(err, ErrInvalidProfile) || opened != nil {
		test.Fatalf("retargeted credential/journal identity accepted: %v", err)
	}
}
