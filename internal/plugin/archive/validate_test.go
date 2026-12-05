package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
)

// makeZipEntry 构造只含文件头的最小 ZIP 条目，用于预检测试。
func makeZipEntry(name string, mode fs.FileMode) *zip.File {
	header := &zip.FileHeader{Name: name}
	header.SetMode(mode)

	return &zip.File{FileHeader: *header}
}

func TestValidateEntries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		entries         []*zip.File
		code            ErrorCode
		category        error
		conflictingPath string
	}{
		{
			name: "valid files and directories",
			entries: []*zip.File{
				makeZipEntry("manifest.json", 0o644),
				makeZipEntry("bundle.js", 0o644),
				makeZipEntry("assets/", fs.ModeDir|0o755),
				makeZipEntry("assets/icon.png", 0o644),
			},
		},
		{
			name: "empty mode treated as regular file",
			entries: []*zip.File{
				makeZipEntry("bundle.js", 0),
			},
		},
		{
			name: "exact duplicate",
			entries: []*zip.File{
				makeZipEntry("bundle.js", 0o644),
				makeZipEntry("bundle.js", 0o644),
			},
			code:     CodeDuplicatePath,
			category: ErrDuplicatePath,
		},
		{
			name: "duplicate after directory normalization",
			entries: []*zip.File{
				makeZipEntry("assets/", fs.ModeDir|0o755),
				makeZipEntry("assets", 0o644),
			},
			code:     CodeDuplicatePath,
			category: ErrDuplicatePath,
		},
		{
			name:            "file conflicts with nested child",
			conflictingPath: "a",
			entries: []*zip.File{
				makeZipEntry("a", 0o644),
				makeZipEntry("a/b.txt", 0o644),
			},
			code:     CodePathTypeConflict,
			category: ErrPathTypeConflict,
		},
		{
			name:            "file conflicts with earlier nested child",
			conflictingPath: "a/b.txt",
			entries: []*zip.File{
				makeZipEntry("a/b.txt", 0o644),
				makeZipEntry("a", 0o644),
			},
			code:     CodePathTypeConflict,
			category: ErrPathTypeConflict,
		},
		{
			name:            "case-insensitive file and child conflict",
			conflictingPath: "Assets",
			entries: []*zip.File{
				makeZipEntry("Assets", 0o644),
				makeZipEntry("assets/icon.png", 0o644),
			},
			code:     CodePathTypeConflict,
			category: ErrPathTypeConflict,
		},
		{
			name: "directory and child are compatible",
			entries: []*zip.File{
				makeZipEntry("assets/", fs.ModeDir|0o755),
				makeZipEntry("assets/icon.png", 0o644),
			},
		},
		{
			name: "implicit directory ancestors are compatible",
			entries: []*zip.File{
				makeZipEntry("assets/icons/icon.png", 0o644),
			},
		},
		{
			name: "case-insensitive collision",
			entries: []*zip.File{
				makeZipEntry("Assets/Icon.png", 0o644),
				makeZipEntry("assets/icon.png", 0o644),
			},
			code:     CodeCaseCollision,
			category: ErrDuplicatePath,
		},
		{
			name: "case-insensitive directory collision",
			entries: []*zip.File{
				makeZipEntry("Assets/", fs.ModeDir|0o755),
				makeZipEntry("assets", 0o644),
			},
			code:     CodeCaseCollision,
			category: ErrDuplicatePath,
		},
		{
			name: "symlink",
			entries: []*zip.File{
				makeZipEntry("link", fs.ModeSymlink|0o777),
			},
			code:     CodeSymlink,
			category: ErrUnsafeMode,
		},
		{
			name: "named pipe",
			entries: []*zip.File{
				makeZipEntry("pipe", fs.ModeNamedPipe|0o600),
			},
			code:     CodeSpecialFile,
			category: ErrUnsafeMode,
		},
		{
			name: "device",
			entries: []*zip.File{
				makeZipEntry("device", fs.ModeDevice|0o600),
			},
			code:     CodeSpecialFile,
			category: ErrUnsafeMode,
		},
		{
			name: "char device",
			entries: []*zip.File{
				makeZipEntry("chardev", fs.ModeDevice|fs.ModeCharDevice|0o600),
			},
			code:     CodeSpecialFile,
			category: ErrUnsafeMode,
		},
		{
			name: "socket",
			entries: []*zip.File{
				makeZipEntry("socket", fs.ModeSocket|0o600),
			},
			code:     CodeSpecialFile,
			category: ErrUnsafeMode,
		},
		{
			name: "path traversal",
			entries: []*zip.File{
				makeZipEntry("../evil.sh", 0o644),
			},
			code:     CodeParentSegment,
			category: ErrInvalidPath,
		},
		{
			name: "reserved device name",
			entries: []*zip.File{
				makeZipEntry("CON.txt", 0o644),
			},
			code:     CodeReservedName,
			category: ErrInvalidPath,
		},
		{
			name: "nil entries are ignored",
			entries: []*zip.File{
				nil,
				makeZipEntry("bundle.js", 0o644),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateEntries(tt.entries)

			if tt.code == "" {
				if err != nil {
					t.Fatalf("ValidateEntries() error = %v, want nil", err)
				}

				return
			}

			if err == nil {
				t.Fatalf("ValidateEntries() = nil, want error code %s", tt.code)
			}

			var entryErr *EntryError
			if !errors.As(err, &entryErr) {
				t.Fatalf("ValidateEntries() error type = %T, want *EntryError", err)
			}
			if entryErr.Code != tt.code {
				t.Fatalf("ValidateEntries() error code = %s, want %s", entryErr.Code, tt.code)
			}
			if !errors.Is(err, tt.category) {
				t.Fatalf("ValidateEntries() error = %v, want category %v", err, tt.category)
			}
			if tt.conflictingPath != "" && entryErr.ConflictingPath != tt.conflictingPath {
				t.Errorf("EntryError.ConflictingPath = %q, want %q", entryErr.ConflictingPath, tt.conflictingPath)
			}
		})
	}
}

func TestValidateEntriesPathTypeConflictErrorDetails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		entries         []*zip.File
		path            string
		conflictingPath string
	}{
		{
			name: "ancestor file appears first",
			entries: []*zip.File{
				makeZipEntry("a", 0o644),
				makeZipEntry("a/b.txt", 0o644),
			},
			path:            "a/b.txt",
			conflictingPath: "a",
		},
		{
			name: "descendant file appears first",
			entries: []*zip.File{
				makeZipEntry("a/b.txt", 0o644),
				makeZipEntry("a", 0o644),
			},
			path:            "a",
			conflictingPath: "a/b.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateEntries(tt.entries)
			var entryErr *EntryError
			if !errors.As(err, &entryErr) {
				t.Fatalf("ValidateEntries() error = %v, want *EntryError", err)
			}
			if entryErr.Path != tt.path {
				t.Errorf("EntryError.Path = %q, want %q", entryErr.Path, tt.path)
			}
			if entryErr.ConflictingPath != tt.conflictingPath {
				t.Errorf("EntryError.ConflictingPath = %q, want %q", entryErr.ConflictingPath, tt.conflictingPath)
			}
		})
	}
}

// newZipReader 用真实 ZIP 写入器生成内存归档，验证预检与标准库读取结果一致。
func newZipReader(t *testing.T, name string, mode fs.FileMode) *zip.Reader {
	t.Helper()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)

	header := &zip.FileHeader{Name: name}
	header.SetMode(mode)

	file, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatalf("CreateHeader(%q) error = %v", name, err)
	}
	if !strings.HasSuffix(name, "/") {
		if _, err := file.Write([]byte("payload")); err != nil {
			t.Fatalf("write %q error = %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	reader, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader() error = %v", err)
	}

	return reader
}

func TestValidateEntriesAppliesPathLimitsBeforeAncestors(t *testing.T) {
	t.Parallel()

	entry := makeZipEntry("a/b/c/d/e.txt", 0o644)
	if err := validateEntries(context.Background(), []*zip.File{entry}, 5, 10); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("validateEntries() error = %v, want ErrLimitExceeded for path bytes", err)
	}
	if err := validateEntries(context.Background(), []*zip.File{entry}, 512, 3); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("validateEntries() error = %v, want ErrLimitExceeded for depth", err)
	}
}

func TestValidateEntriesChecksCancellationDuringAncestors(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	entry := makeZipEntry("a/b/c.txt", 0o644)
	if err := validateEntries(ctx, []*zip.File{entry}, 512, 16); !errors.Is(err, context.Canceled) {
		t.Fatalf("validateEntries() error = %v, want context.Canceled", err)
	}
}

func TestValidateEntriesRoundTrip(t *testing.T) {
	t.Parallel()

	t.Run("regular file", func(t *testing.T) {
		t.Parallel()

		reader := newZipReader(t, "bundle.js", 0o644)
		if err := ValidateEntries(reader.File); err != nil {
			t.Fatalf("ValidateEntries() error = %v, want nil", err)
		}
	})

	t.Run("directory entry", func(t *testing.T) {
		t.Parallel()

		reader := newZipReader(t, "assets/", fs.ModeDir|0o755)
		if err := ValidateEntries(reader.File); err != nil {
			t.Fatalf("ValidateEntries() error = %v, want nil", err)
		}
	})

	t.Run("symlink entry", func(t *testing.T) {
		t.Parallel()

		reader := newZipReader(t, "link", fs.ModeSymlink|0o777)

		err := ValidateEntries(reader.File)
		if err == nil {
			t.Fatal("ValidateEntries() = nil, want symlink error")
		}

		var entryErr *EntryError
		if !errors.As(err, &entryErr) || entryErr.Code != CodeSymlink {
			t.Fatalf("ValidateEntries() error = %v, want code %s", err, CodeSymlink)
		}
		if !errors.Is(err, ErrUnsafeMode) {
			t.Fatalf("ValidateEntries() error = %v, want ErrUnsafeMode", err)
		}
	})
}
