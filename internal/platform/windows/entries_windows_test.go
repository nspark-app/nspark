package windows

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/search"
)

func TestScanPrograms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files map[string]string // 相对路径映射到展示名称；空值表示不应产生条目。
	}{
		{
			name: "user programs root",
			files: map[string]string{
				"记事本 - 快捷方式.lnk":                       "记事本",
				"Tools.lnk/Text Editor - Shortcut.LNK": "Text Editor",
				"Browser.url":                          "",
				".lnk":                                 "",
			},
		},
		{
			name: "common programs root",
			files: map[string]string{
				"Paint.lnk":                   "Paint",
				"System/Resource Monitor.lnk": "Resource Monitor",
				"Old.lnk.bak":                 "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			wantTitles := make(map[string]string, len(tt.files))
			for rel, title := range tt.files {
				path := filepath.Join(root, rel)
				writeProgramFixture(t, path)
				if title != "" {
					wantTitles[path] = title
				}
			}

			got, err := scanPrograms(t.Context(), root)
			if err != nil {
				t.Fatalf("scanPrograms() error = %v", err)
			}
			if len(got) != len(wantTitles) {
				t.Fatalf("scanPrograms() = %+v, want %d entries", got, len(wantTitles))
			}

			gotTitles := make(map[string]string, len(got))
			for _, entry := range got {
				if entry.Kind != search.Application {
					t.Errorf("entry %q kind = %v, want Application", entry.Title, entry.Kind)
				}
				gotTitles[entry.Target] = entry.Title
			}
			if !maps.Equal(gotTitles, wantTitles) {
				t.Errorf("shortcut paths and titles = %v, want %v", gotTitles, wantTitles)
			}
		})
	}
}

func TestScanProgramsMissingRoot(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "missing")
	got, err := scanPrograms(t.Context(), root)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("scanPrograms() error = %v, want fs.ErrNotExist", err)
	}
	if len(got) != 0 {
		t.Errorf("scanPrograms() = %+v, want no entries", got)
	}
}

func TestScanProgramsCanceled(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProgramFixture(t, filepath.Join(root, "Paint.lnk"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := scanPrograms(ctx, root)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("scanPrograms() error = %v, want context.Canceled", err)
	}
	if len(got) != 0 {
		t.Errorf("scanPrograms() = %+v, want no entries after cancellation", got)
	}
}

func TestDedupeKeepsFirstEntryForEachID(t *testing.T) {
	t.Parallel()

	user := search.Entry{ID: "app:user", Title: "Paint", Target: `User\Paint.lnk`}
	common := search.Entry{ID: "app:common", Title: "Paint", Target: `Common\Paint.lnk`}
	duplicate := user
	duplicate.Target = `USER\PAINT.LNK`

	// 同名的不同快捷方式应保留，相同 ID 只保留第一次出现的条目。
	got := dedupe([]search.Entry{user, common, duplicate})
	if len(got) != 2 {
		t.Fatalf("dedupe() = %+v, want two entries", got)
	}
	if got[0].Target != user.Target || got[1].Target != common.Target {
		t.Errorf("dedupe() = %+v, want the original user entry followed by the common entry", got)
	}
}

func TestSettingsEntriesMatchKeywords(t *testing.T) {
	t.Parallel()

	entries := SettingsEntries()
	tests := []struct {
		name  string
		query string
	}{
		{name: "English keyword", query: "ScReEn"},
		{name: "Chinese keyword", query: "分辨率"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := search.Match(entries, tt.query)
			if !slices.ContainsFunc(got, func(entry search.Entry) bool {
				return entry.Kind == search.Setting && entry.Target == "ms-settings:display"
			}) {
				t.Errorf("Match(%q) = %+v, want the display setting among results", tt.query, got)
			}
		})
	}
}

func TestOpenRejectsInvalidEntries(t *testing.T) {
	t.Parallel()

	// 目标均含 NUL，无法转换为 ShellExecuteW 参数。检查错误原因，确保命中前置校验。
	tests := []struct {
		name    string
		kind    search.Kind
		target  string
		wantErr string
	}{
		{
			name:    "unsupported kind",
			kind:    search.Kind(255),
			target:  "\x00",
			wantErr: "unsupported entry kind",
		},
		{
			name:    "undeclared setting URI",
			kind:    search.Setting,
			target:  "ms-settings:nspark-unlisted\x00",
			wantErr: "setting uri is not declared",
		},
		{
			name:    "relative shortcut path",
			kind:    search.Application,
			target:  "Paint\x00.lnk",
			wantErr: "shortcut path is not absolute",
		},
		{
			name:    "non-shortcut target",
			kind:    search.Application,
			target:  filepath.Join(t.TempDir(), "Readme\x00.txt"),
			wantErr: "shortcut is not a .lnk file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			entry := search.Entry{Kind: tt.kind, Target: tt.target}
			err := Open(entry)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Open() error = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func writeProgramFixture(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// 扫描只依赖文件类型和名称，不需要生成可启动的快捷方式。
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
