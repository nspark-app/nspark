package settings

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsBackupFileBounds(test *testing.T) {
	test.Parallel()
	for _, testCase := range []struct {
		name string
		size int
	}{
		{name: "empty", size: 0},
		{name: "small", size: 20},
		{name: "limit", size: backupMaxFileBytes},
		{name: "oversized", size: backupMaxFileBytes + 1},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "backup.json")
			if err := os.WriteFile(path, make([]byte, testCase.size), 0o600); err != nil {
				test.Fatal(err)
			}
			data, err := readBackupFile(test.Context(), path)
			if testCase.size > backupMaxFileBytes {
				if !errors.Is(err, ErrBackupFormat) || data != nil {
					test.Fatalf("oversized file = %d bytes, %v", len(data), err)
				}
				return
			}
			if err != nil || len(data) != testCase.size {
				test.Fatalf("file = %d bytes, %v", len(data), err)
			}
		})
	}
	if _, err := readBackupFile(test.Context(), test.TempDir()); !errors.Is(err, ErrBackupFormat) {
		test.Fatalf("directory error = %v", err)
	}
	if _, err := readBackupFile(test.Context(), filepath.Join(test.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		test.Fatalf("missing file error = %v", err)
	}
}

func TestSettingsBackupReadStopsAtLimitEvenWithoutFileSize(test *testing.T) {
	test.Parallel()
	reader := bytes.NewReader(make([]byte, backupMaxFileBytes+100))
	data, err := readBackupData(test.Context(), reader)
	if !errors.Is(err, ErrBackupFormat) || data != nil || reader.Len() != 99 {
		test.Fatalf("read limit = %d bytes, %v, unread=%d", len(data), err, reader.Len())
	}
}

type backupReaderFunc func([]byte) (int, error)

func (read backupReaderFunc) Read(buffer []byte) (int, error) { return read(buffer) }

func TestSettingsBackupReadCancellationAndFailure(test *testing.T) {
	test.Parallel()
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := readBackupFile(ctx, "not-opened"); !errors.Is(err, context.Canceled) {
		test.Fatalf("cancelled open = %v", err)
	}
	if _, err := readBackupData(ctx, nil); !errors.Is(err, context.Canceled) {
		test.Fatalf("cancelled read = %v", err)
	}
	ctx, cancel = context.WithCancel(test.Context())
	defer cancel()
	data, err := readBackupData(ctx, backupReaderFunc(func(buffer []byte) (int, error) {
		cancel()
		return copy(buffer, "partial"), io.EOF
	}))
	if !errors.Is(err, context.Canceled) || data != nil {
		test.Fatalf("cancelled result = %q, %v", data, err)
	}
	data, err = readBackupData(test.Context(), backupReaderFunc(func([]byte) (int, error) {
		return 0, io.ErrUnexpectedEOF
	}))
	if !errors.Is(err, io.ErrUnexpectedEOF) || data != nil {
		test.Fatalf("read failure = %q, %v", data, err)
	}
}
