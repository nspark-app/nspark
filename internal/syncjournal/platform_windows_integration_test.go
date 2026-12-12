//go:build windows && integration

package syncjournal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

func TestJournalLockHelper(test *testing.T) {
	mode := os.Getenv("NSPARK_JOURNAL_LOCK_HELPER")
	if mode == "" {
		return
	}
	store, err := Open(os.Getenv("NSPARK_JOURNAL_LOCK_DIRECTORY"), testProfile)
	if mode == "contend" {
		if !errors.Is(err, ErrLocked) {
			store.Close()
			test.Fatalf("child contention = %v", err)
		}
		return
	}
	if err != nil {
		test.Fatal(err)
	}
	defer store.Close()
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		test.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		test.Fatal(err)
	}
}

func TestJournalLockAcrossProcesses(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestStore(test, directory)
	executable, err := os.Executable()
	if err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(test.Context(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestJournalLockHelper$")
	command.Env = append(os.Environ(), "NSPARK_JOURNAL_LOCK_HELPER=contend", "NSPARK_JOURNAL_LOCK_DIRECTORY="+directory)
	if output, err := command.CombinedOutput(); err != nil {
		test.Fatalf("child failed: %v, %s", err, output)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	command = exec.CommandContext(ctx, executable, "-test.run=^TestJournalLockHelper$")
	command.Env = append(os.Environ(), "NSPARK_JOURNAL_LOCK_HELPER=hold", "NSPARK_JOURNAL_LOCK_DIRECTORY="+directory)
	stdin, err := command.StdinPipe()
	if err != nil {
		test.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := command.StdoutPipe()
	if err != nil {
		test.Fatal(err)
	}
	if err := command.Start(); err != nil {
		test.Fatal(err)
	}
	defer func() {
		stdin.Close()
		command.Wait()
	}()
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || ready != "ready\n" {
		test.Fatalf("child readiness = %q, %v", ready, err)
	}
	if other, err := Open(directory, testProfile); !errors.Is(err, ErrLocked) {
		other.Close()
		test.Fatalf("parent contention = %v", err)
	}
	if err := stdin.Close(); err != nil {
		test.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		test.Fatal(err)
	}
	openTestStore(test, directory)
}

func TestJournalRejectsLinks(test *testing.T) {
	test.Parallel()
	for _, name := range []string{stateFilename, lockFilename, "root"} {
		test.Run(name, func(test *testing.T) {
			directory := test.TempDir()
			target := filepath.Join(test.TempDir(), "target")
			if name == "root" {
				if err := os.Mkdir(target, 0o700); err != nil {
					test.Fatal(err)
				}
			} else if err := os.WriteFile(target, []byte("outside"), 0o600); err != nil {
				test.Fatal(err)
			}
			link := filepath.Join(directory, name)
			if err := os.Symlink(target, link); err != nil {
				test.Skipf("Windows symlink unavailable: %v", err)
			}
			if name == "root" {
				directory = link
			}
			if store, err := Open(directory, testProfile); err == nil {
				store.Close()
				test.Fatal("accepted link")
			}
			if name != "root" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != "outside" {
					test.Fatal("modified external link target")
				}
			}
		})
	}
}

func TestJournalEncryptedRestart(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	store := openTestStore(test, directory)
	cipher, err := syncproto.NewCipher(2)
	if err != nil {
		test.Fatal(err)
	}
	passphrase := []byte("journal-test-passphrase")
	defer clear(passphrase)
	before, err := cipher.Seal(test.Context(), passphrase, syncproto.Plaintext{
		Generation: "generation-1", Data: []byte(`{"old":"local-secret"}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	candidate, err := cipher.Seal(test.Context(), passphrase, syncproto.Plaintext{
		Generation: "generation-1", Data: []byte(`{"new":"remote-secret"}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	staged, err := store.Stage(test.Context(), "", Pending{Before: before, Candidate: candidate, RequireAbsent: true})
	if err != nil {
		test.Fatal(err)
	}
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(directory, stateFilename))
	if err != nil || bytes.Contains(data, passphrase) || bytes.Contains(data, []byte("local-secret")) || bytes.Contains(data, []byte("remote-secret")) {
		test.Fatal("state contains plaintext or cannot be read")
	}
	store = openTestStore(test, directory)
	requireState(test, store, staged)
	loaded, err := store.Load(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	for _, sealed := range [][]byte{loaded.Pending.Before, loaded.Pending.Candidate} {
		if _, err := cipher.Open(test.Context(), passphrase, sealed); err != nil {
			test.Fatal(err)
		}
	}
}
