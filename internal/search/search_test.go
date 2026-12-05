package search_test

import (
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/search"
)

func TestMatch(t *testing.T) {
	t.Parallel()

	entries := []search.Entry{
		{ID: "editor", Title: "Text Editor", Kind: search.Application},
		{ID: "calculator", Title: "计算器", Kind: search.Application},
		{
			ID:       "screen",
			Title:    "显示设置",
			Target:   "ms-settings:display",
			Kind:     search.Setting,
			Keywords: []string{"Display", "屏幕分辨率"},
		},
	}
	tests := []struct {
		name   string
		query  string
		wantID string
	}{
		{name: "English title with surrounding whitespace", query: "  eDiToR\t", wantID: "editor"},
		{name: "Chinese title", query: "计算", wantID: "calculator"},
		{name: "English keyword substring", query: "iSpLaY", wantID: "screen"},
		{name: "Chinese keyword substring", query: "分辨率", wantID: "screen"},
		{name: "empty query", query: ""},
		{name: "whitespace only", query: " \t\r\n　"},
		{name: "no match", query: "bluetooth"},
		{name: "target is not searchable", query: "ms-settings:"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := search.Match(entries, tt.query)
			if tt.wantID == "" {
				if got != nil {
					t.Errorf("Match(%q) = %+v, want nil", tt.query, got)
				}
				return
			}
			if len(got) != 1 || got[0].ID != tt.wantID {
				t.Errorf("Match result = %+v, want only entry %q", got, tt.wantID)
			}
		})
	}
}

func TestMatchRanksAndPreservesInputOrder(t *testing.T) {
	t.Parallel()

	// 交错放置四个匹配级别，同级输入故意不按标题或 ID 的字典序排列。
	entries := []search.Entry{
		{ID: "keyword-z", Title: "Zulu Player", Keywords: []string{"High Definition Audio"}},
		{ID: "contains-z", Title: "Zulu Audio"},
		{ID: "prefix-z", Title: "Audio Zulu", Keywords: []string{"audio"}},
		{ID: "exact-z", Title: "AUDIO"},
		{ID: "keyword-t", Title: "Tango Player", Keywords: []string{"audio"}},
		{ID: "contains-t", Title: "Tango Audio"},
		{ID: "prefix-t", Title: "Audio Tango"},
		{ID: "exact-t", Title: "audio"},
		{ID: "keyword-b", Title: "Bravo Player", Keywords: []string{"audio"}},
		{ID: "contains-b", Title: "Bravo Audio"},
		{ID: "prefix-b", Title: "Audio Bravo"},
		{ID: "exact-b", Title: "Audio"},
		{ID: "keyword-a", Title: "Alpha Player", Keywords: []string{"audio"}},
		{ID: "contains-a", Title: "Alpha Audio"},
		{ID: "prefix-a", Title: "Audio Alpha"},
		{ID: "exact-a", Title: "AuDiO"},
		{ID: "unrelated", Title: "Video"},
	}
	want := []string{
		"exact-z", "exact-t", "exact-b", "exact-a",
		"prefix-z", "prefix-t", "prefix-b", "prefix-a",
		"contains-z", "contains-t", "contains-b", "contains-a",
		"keyword-z", "keyword-t", "keyword-b", "keyword-a",
	}

	matches := search.Match(entries, "AuDiO")
	got := make([]string, 0, len(matches))
	for _, entry := range matches {
		got = append(got, entry.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("Match result IDs = %v, want %v", got, want)
	}
}
