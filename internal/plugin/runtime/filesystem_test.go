package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

func TestDecodeFilesystemReadRequest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file.bin")
	for _, tc := range []struct {
		name  string
		data  any
		valid bool
		want  error
	}{
		{name: "default limit", data: map[string]any{"version": 1, "path": path}, valid: true},
		{name: "explicit limit", data: map[string]any{"version": 1, "path": path, "maxBytes": 10}, valid: true},
		{name: "zero limit selects default", data: map[string]any{"version": 1, "path": path, "maxBytes": 0}, valid: true},
		{name: "nil payload", data: nil, want: ErrFilesystemInvalidRequest},
		{name: "unknown field", data: map[string]any{"version": 1, "path": path, "pluginID": "forged"}, want: ErrFilesystemInvalidRequest},
		{name: "wrong version", data: map[string]any{"version": 2, "path": path}, want: ErrFilesystemInvalidRequest},
		{name: "relative path", data: map[string]any{"version": 1, "path": "relative.txt"}, want: ErrFilesystemInvalidRequest},
		{name: "negative limit", data: map[string]any{"version": 1, "path": path, "maxBytes": -1}, want: ErrFilesystemTooLarge},
		{name: "over limit", data: map[string]any{"version": 1, "path": path, "maxBytes": FilesystemMaxBytes + 1}, want: ErrFilesystemTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeFilesystemReadRequest(tc.data)
			if tc.valid {
				if err != nil || got.Path != path {
					t.Fatalf("decode = %+v, %v", got, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("decode error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecodeFilesystemPickRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		data  any
		valid bool
		want  error
	}{
		{name: "default aggregate limit", data: map[string]any{"version": 1}, valid: true},
		{name: "bounded picker", data: map[string]any{"version": 1, "multiple": true, "maxBytes": 8 << 20}, valid: true},
		{name: "zero selects default", data: map[string]any{"version": 1, "maxBytes": 0}, valid: true},
		{name: "wrong version", data: map[string]any{"version": 2}, want: ErrFilesystemInvalidRequest},
		{name: "unknown field", data: map[string]any{"version": 1, "path": "forged"}, want: ErrFilesystemInvalidRequest},
		{name: "negative byte limit", data: map[string]any{"version": 1, "maxBytes": -1}, want: ErrFilesystemTooLarge},
		{name: "oversize byte limit", data: map[string]any{"version": 1, "maxBytes": FilesystemMaxBytes + 1}, want: ErrFilesystemTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := decodeFilesystemPickRequest(tc.data)
			if tc.valid {
				if err != nil {
					t.Fatalf("decode error = %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("decode error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecodeFilesystemWriteRequest(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file.bin")
	for _, tc := range []struct {
		name  string
		data  any
		valid bool
	}{
		{name: "utf8 default", data: map[string]any{"version": 1, "path": path, "data": "你好"}, valid: true},
		{name: "base64", data: map[string]any{
			"version": 1, "path": path, "data": base64.StdEncoding.EncodeToString([]byte{0, 0xff}), "encoding": "base64",
		}, valid: true},
		{name: "empty data", data: map[string]any{"version": 1, "path": path, "data": ""}, valid: true},
		{name: "unknown field", data: map[string]any{"version": 1, "path": path, "data": "x", "pluginID": "forged"}},
		{name: "bad encoding", data: map[string]any{"version": 1, "path": path, "data": "x", "encoding": "hex"}},
		{name: "base64 content is decoded after schema validation", data: map[string]any{
			"version": 1, "path": path, "data": "%%%", "encoding": "base64",
		}, valid: true},
		{name: "wrong version", data: map[string]any{"version": 2, "path": path, "data": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeFilesystemWriteRequest(tc.data)
			if (err == nil) != tc.valid {
				t.Fatalf("decode = %+v, %v; valid=%v", got, err, tc.valid)
			}
		})
	}
}

func TestDecodeFilesystemData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		data     string
		encoding string
		want     []byte
		valid    bool
	}{
		{name: "utf8", data: "你好", encoding: "utf8", want: []byte("你好"), valid: true},
		{name: "binary", data: "AAH//g==", encoding: "base64", want: []byte{0, 1, 0xff, 0xfe}, valid: true},
		{name: "empty base64", data: "", encoding: "base64", want: []byte{}, valid: true},
		{name: "bad base64", data: "%%%", encoding: "base64"},
		{name: "unsupported encoding", data: "x", encoding: "hex"},
		{name: "invalid utf8", data: "\xff", encoding: "utf8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeFilesystemData(tc.data, tc.encoding)
			if (err == nil) != tc.valid || (tc.valid && !bytes.Equal(got, tc.want)) {
				t.Fatalf("decodeFilesystemData = %v, %v; want %v, valid=%v", got, err, tc.want, tc.valid)
			}
		})
	}
}

func TestValidateFilesystemPath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file.txt")
	if got, err := validateFilesystemPath(path); err != nil || got != path {
		t.Fatalf("valid path = %q, %v", got, err)
	}
	for _, invalid := range []string{"", "relative.txt", "bad\x00path", strings.Repeat("😀", FilesystemMaxPathUTF16Units/2+1)} {
		if _, err := validateFilesystemPath(invalid); !errors.Is(err, ErrFilesystemInvalidRequest) {
			t.Errorf("validateFilesystemPath(%q) = %v", invalid, err)
		}
	}
}

func TestFilesystemReadWriteRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "data.bin")
	bridge := newFilesystemBridge(t.Context(), []string{capability.FilesystemRead, capability.FilesystemWrite})
	defer bridge.close()
	for _, data := range [][]byte{nil, {}, {0, 0xff, 0xfe, '\n'}} {
		if err := bridge.writeFile(t.Context(), path, data); err != nil {
			t.Fatalf("write %v: %v", data, err)
		}
		got, err := bridge.readFile(t.Context(), path, 0)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("round trip = %v, %v; want %v", got, err, data)
		}
	}
}

func TestFilesystemWriteCancellationPreservesTarget(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "existing.txt")
	original := []byte("keep old content")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	bridge := newFilesystemBridge(ctx, []string{capability.FilesystemWrite})
	defer bridge.close()
	if err := bridge.writeFile(ctx, path, []byte("replacement")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write error = %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("target after canceled write = %q, %v", got, err)
	}
}

func TestFilesystemWriteRejectsDirectoriesWithoutSideEffects(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	marker := filepath.Join(directory, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := newFilesystemBridge(t.Context(), []string{capability.FilesystemWrite})
	defer bridge.close()
	if err := bridge.writeFile(t.Context(), directory, []byte("replacement")); err == nil {
		t.Fatal("write to directory succeeded")
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "keep" {
		t.Fatalf("directory contents changed: %q, %v", got, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.txt" {
		t.Fatalf("temporary files remain: %v, %v", entries, err)
	}
}

func TestFilesystemConcurrentWritesRemainAtomic(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "concurrent.bin")
	bridge := newFilesystemBridge(t.Context(), []string{capability.FilesystemWrite})
	defer bridge.close()
	values := [][]byte{bytes.Repeat([]byte("a"), 128<<10), bytes.Repeat([]byte("b"), 128<<10)}
	var group sync.WaitGroup
	for _, value := range values {
		value := value
		group.Go(func() {
			if err := bridge.writeFile(t.Context(), path, value); err != nil {
				t.Errorf("write: %v", err)
			}
		})
	}
	group.Wait()
	got, err := os.ReadFile(path)
	if err != nil || (!reflect.DeepEqual(got, values[0]) && !reflect.DeepEqual(got, values[1])) {
		t.Fatalf("concurrent result is partial or mixed: %d bytes, %v", len(got), err)
	}
}

func TestFilesystemCapabilityMethodsAreSessionBound(t *testing.T) {
	for _, tc := range []struct {
		name         string
		capabilities []string
		want         []string
	}{
		{name: "none", capabilities: []string{}, want: []string{}},
		{name: "read only", capabilities: []string{capability.FilesystemRead}, want: []string{FilesystemReadMethod, FilesystemPickMethod}},
		{name: "write only", capabilities: []string{capability.FilesystemWrite}, want: []string{FilesystemWriteMethod, FilesystemSaveMethod}},
		{name: "both", capabilities: []string{capability.FilesystemRead, capability.FilesystemWrite},
			want: []string{FilesystemReadMethod, FilesystemPickMethod, FilesystemWriteMethod, FilesystemSaveMethod}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &Session{
				identity:     Identity{PluginID: "dev.example.files"},
				capabilities: tc.capabilities,
				filesystem:   newFilesystemBridge(t.Context(), tc.capabilities),
			}
			sandbox := session.sandbox()
			defer session.filesystem.close()
			if !slices.Equal(sandbox.Capabilities.Host, tc.want) || !slices.Equal(sandbox.Grant.Host, tc.want) {
				t.Fatalf("Host methods = %v, %v; want %v", sandbox.Capabilities.Host, sandbox.Grant.Host, tc.want)
			}
			if sandbox.Host == nil && len(tc.want) != 0 {
				t.Fatal("authorized filesystem capability has no host bridge")
			}
		})
	}
}

func TestFilesystemOperationErrorsDoNotRevealPaths(t *testing.T) {
	t.Parallel()
	secretPath := `C:\Users\private\secret.txt`
	err := filesystemOperationError(errors.New("failed to open " + secretPath))
	if strings.Contains(err.Error(), secretPath) || err.Error() != "filesystem operation failed" {
		t.Fatalf("filesystem error reveals input: %v", err)
	}
}
