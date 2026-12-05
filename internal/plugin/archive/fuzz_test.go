package archive

import (
	"errors"
	"strings"
	"testing"
)

func FuzzNormalizePath(f *testing.F) {
	seeds := []string{
		"manifest.json",
		"assets/icon.png",
		"assets/",
		"",
		"../evil",
		"/absolute",
		`C:\evil`,
		"assets//icon.png",
		"CON.txt",
		"evil.",
		"资源/图标.png",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, name string) {
		got, err := NormalizePath(name)

		if err != nil {
			var entryErr *EntryError
			if !errors.As(err, &entryErr) {
				t.Fatalf("NormalizePath(%q) error type = %T, want *EntryError", name, err)
			}

			return
		}

		if got == "" {
			t.Fatalf("NormalizePath(%q) returned an empty path without error", name)
		}
		if strings.HasPrefix(got, "/") || strings.HasSuffix(got, "/") {
			t.Fatalf("NormalizePath(%q) = %q, want no leading or trailing slash", name, got)
		}
		if strings.ContainsRune(got, '\\') {
			t.Fatalf("NormalizePath(%q) = %q, want no backslash", name, got)
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("NormalizePath(%q) = %q, contains control character %U", name, got, r)
			}
		}
		for _, segment := range strings.Split(got, "/") {
			switch segment {
			case "", ".", "..":
				t.Fatalf("NormalizePath(%q) = %q, contains invalid segment %q", name, got, segment)
			}
		}
	})
}
