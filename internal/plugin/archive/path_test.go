package archive

import (
	"errors"
	"testing"
)

func TestNormalizePath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		entry string
		want  string
		code  ErrorCode
	}{
		// 合法路径
		{name: "simple file", entry: "manifest.json", want: "manifest.json"},
		{name: "nested file", entry: "assets/icon.png", want: "assets/icon.png"},
		{name: "directory entry drops trailing slash", entry: "assets/", want: "assets"},
		{name: "nested directory entry", entry: "assets/icons/", want: "assets/icons"},
		{name: "hidden file", entry: ".env", want: ".env"},
		{name: "hidden directory", entry: ".config/settings.json", want: ".config/settings.json"},
		{name: "dot inside name", entry: "bundle.min.js", want: "bundle.min.js"},
		{name: "multiple dots inside name", entry: "a...b", want: "a...b"},
		{name: "space inside segment", entry: "my assets/icon.png", want: "my assets/icon.png"},
		{name: "leading space in segment", entry: " leading.txt", want: " leading.txt"},
		{name: "unicode name", entry: "资源/图标.png", want: "资源/图标.png"},
		{name: "device-like but not reserved", entry: "COM10.txt", want: "COM10.txt"},
		{name: "reserved prefix but not reserved", entry: "console.log", want: "console.log"},

		// 非法路径
		{name: "empty path", entry: "", code: CodeEmptyPath},
		{name: "absolute path", entry: "/etc/passwd", code: CodeAbsolutePath},
		{name: "unc path with forward slashes", entry: "//server/share/file", code: CodeUNCPath},
		{name: "unc path with backslashes", entry: `\\server\share\file`, code: CodeUNCPath},
		{name: "drive path", entry: "C:/Windows/system32", code: CodeDrivePath},
		{name: "drive-relative path", entry: "c:evil.txt", code: CodeDrivePath},
		{name: "single-letter drive-relative path", entry: "a:b", code: CodeDrivePath},
		{name: "drive path with backslash", entry: `C:\Windows\evil.txt`, code: CodeDrivePath},
		{name: "single leading backslash", entry: `\evil.txt`, code: CodeBackslashSeparator},
		{name: "backslash separator", entry: `assets\icon.png`, code: CodeBackslashSeparator},
		{name: "empty internal segment", entry: "assets//icon.png", code: CodeEmptySegment},
		{name: "empty trailing segments", entry: "assets//", code: CodeEmptySegment},
		{name: "dot segment", entry: "assets/./icon.png", code: CodeDotSegment},
		{name: "lone dot", entry: ".", code: CodeDotSegment},
		{name: "parent segment", entry: "assets/../evil.txt", code: CodeParentSegment},
		{name: "lone parent", entry: "..", code: CodeParentSegment},
		{name: "leading parent", entry: "../evil.txt", code: CodeParentSegment},
		{name: "trailing parent", entry: "assets/..", code: CodeParentSegment},
		{name: "trailing space", entry: "assets/evil.txt ", code: CodeTrailingSpaceOrDot},
		{name: "trailing dot", entry: "assets/evil.", code: CodeTrailingSpaceOrDot},
		{name: "trailing dots", entry: "assets/...", code: CodeTrailingSpaceOrDot},
		{name: "reserved con", entry: "CON", code: CodeReservedName},
		{name: "reserved con with extension", entry: "con.txt", code: CodeReservedName},
		{name: "reserved con with space before extension", entry: "CON .txt", code: CodeReservedName},
		{name: "reserved nul with multi-part extension", entry: "NUL .tar.gz", code: CodeReservedName},
		{name: "reserved aux in subdirectory", entry: "assets/aux.cfg", code: CodeReservedName},
		{name: "reserved nul", entry: "NUL", code: CodeReservedName},
		{name: "reserved com port", entry: "COM1.log", code: CodeReservedName},
		{name: "reserved lpt port", entry: "lpt9", code: CodeReservedName},
		{name: "reserved conin", entry: "conin$", code: CodeReservedName},
		{name: "nul byte", entry: "a\x00b", code: CodeInvalidCharacter},
		{name: "tab character", entry: "a\tb", code: CodeInvalidCharacter},
		{name: "colon in segment", entry: "ab:c", code: CodeInvalidCharacter},
		{name: "less-than character", entry: "a<b", code: CodeInvalidCharacter},
		{name: "quote character", entry: `a"b`, code: CodeInvalidCharacter},
		{name: "pipe character", entry: "a|b", code: CodeInvalidCharacter},
		{name: "question mark", entry: "a?b", code: CodeInvalidCharacter},
		{name: "asterisk", entry: "a*b", code: CodeInvalidCharacter},
		{name: "invalid utf-8", entry: string([]byte{0xff, 0xfe}), code: CodeInvalidCharacter},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := NormalizePath(tt.entry)

			if tt.code == "" {
				if err != nil {
					t.Fatalf("NormalizePath(%q) error = %v, want nil", tt.entry, err)
				}
				if got != tt.want {
					t.Fatalf("NormalizePath(%q) = %q, want %q", tt.entry, got, tt.want)
				}

				return
			}

			if err == nil {
				t.Fatalf("NormalizePath(%q) = %q, want error code %s", tt.entry, got, tt.code)
			}

			var entryErr *EntryError
			if !errors.As(err, &entryErr) {
				t.Fatalf("NormalizePath(%q) error type = %T, want *EntryError", tt.entry, err)
			}
			if entryErr.Code != tt.code {
				t.Fatalf("NormalizePath(%q) error code = %s, want %s", tt.entry, entryErr.Code, tt.code)
			}
			if entryErr.Entry != tt.entry {
				t.Fatalf("NormalizePath(%q) error entry = %q, want %q", tt.entry, entryErr.Entry, tt.entry)
			}
			if !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("NormalizePath(%q) error = %v, want ErrInvalidPath", tt.entry, err)
			}
		})
	}
}

// TestNormalizePathRejectsSuperscriptReservedNames 覆盖 Windows 将上标数字
// 视作端口号的保留名变体，包括裸名、带扩展名以及大小写混写形式。
func TestNormalizePathRejectsSuperscriptReservedNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		entry string
	}{
		{name: "COM superscript one bare", entry: "COM¹"},
		{name: "COM superscript one lowercase", entry: "com¹"},
		{name: "COM superscript one mixed case with extension", entry: "Com¹.txt"},
		{name: "COM superscript two bare", entry: "COM²"},
		{name: "COM superscript two lowercase with extension", entry: "com².log"},
		{name: "COM superscript three mixed case bare", entry: "Com³"},
		{name: "COM superscript three uppercase with extension", entry: "COM³.txt"},
		{name: "LPT superscript one bare", entry: "LPT¹"},
		{name: "LPT superscript one lowercase", entry: "lpt¹"},
		{name: "LPT superscript one mixed case with extension", entry: "Lpt¹.txt"},
		{name: "LPT superscript two bare", entry: "LPT²"},
		{name: "LPT superscript two lowercase with extension", entry: "lpt².log"},
		{name: "LPT superscript three mixed case bare", entry: "Lpt³"},
		{name: "LPT superscript three uppercase with extension", entry: "LPT³.txt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := NormalizePath(tt.entry)
			if err == nil {
				t.Fatalf("NormalizePath(%q) = %q, want error code %s", tt.entry, got, CodeReservedName)
			}

			var entryErr *EntryError
			if !errors.As(err, &entryErr) {
				t.Fatalf("NormalizePath(%q) error type = %T, want *EntryError", tt.entry, err)
			}
			if entryErr.Code != CodeReservedName {
				t.Fatalf("NormalizePath(%q) error code = %s, want %s", tt.entry, entryErr.Code, CodeReservedName)
			}
			if !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("NormalizePath(%q) error = %v, want ErrInvalidPath", tt.entry, err)
			}
		})
	}
}
