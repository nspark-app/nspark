package search_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/search"
)

func TestIndexWithKeywordsByID(t *testing.T) {
	t.Parallel()
	entry := search.Entry{
		ID: "plugin:dev.test.clock#time", Title: "Clock", Kind: search.Plugin,
		Keywords: []string{"当前时间"}, Icon: "apps", Singleton: true, RunWithoutUI: true,
	}
	base := search.NewIndex([]search.Entry{entry, {ID: "setting:test", Title: "Dial"}})
	aliases := map[string][]string{
		entry.ID:  {"闹钟", "DIAL", "dial"},
		"missing": {"missing-alias"},
	}
	index := base.WithKeywordsByID(aliases)
	aliases[entry.ID][0] = "changed"
	for _, query := range []string{"闹钟", "naozh", "nz", "当前时间", "Clock"} {
		if got := index.Match(query); !reflect.DeepEqual(got, []search.Entry{entry}) {
			t.Errorf("%q 命中条目 = %+v", query, got)
		}
	}
	if got := matchIDs(index.Match("dial")); !slices.Equal(got, []string{"setting:test", entry.ID}) {
		t.Fatalf("别名重复或改变标题优先级 = %v", got)
	}
	if len(base.Match("闹钟")) != 0 || len(index.Match("changed")) != 0 || len(index.Match("missing-alias")) != 0 {
		t.Fatal("别名污染了源索引、引用了可变输入或创建了孤立入口")
	}
	if index.Match(" ") != nil || base.WithKeywordsByID(nil) != base {
		t.Fatal("空查询或空别名改变了原有行为")
	}
}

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

// TestMergeIndexes 合并不可变快照时保持来源优先级与确定的同级顺序。
func TestMergeIndexes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		indexes []*search.Index
		want    []string
	}{
		{name: "empty"},
		{name: "nil and empty", indexes: []*search.Index{nil, search.NewIndex(nil), nil}},
		{
			name: "sort titles and ids",
			indexes: []*search.Index{
				search.NewIndex([]search.Entry{
					{ID: "z", Title: "Zulu", Keywords: []string{"shared"}},
					{ID: "b", Title: "Alpha", Keywords: []string{"shared"}},
				}),
				nil,
				search.NewIndex([]search.Entry{
					{ID: "a", Title: "alpha", Kind: search.Plugin, Keywords: []string{"shared"}},
				}),
			},
			want: []string{"a", "b", "z"},
		},
		{
			name: "first source wins duplicate id",
			indexes: []*search.Index{
				search.NewIndex([]search.Entry{{ID: "one", Title: "First", Keywords: []string{"shared"}}}),
				search.NewIndex([]search.Entry{
					{ID: "one", Title: "Ignored", Keywords: []string{"shared"}},
					{ID: "two", Title: "Second", Keywords: []string{"shared"}},
				}),
			},
			want: []string{"one", "two"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merged := search.MergeIndexes(tc.indexes...)
			if merged == nil {
				t.Fatal("even an empty merged snapshot must be usable")
			}
			if got := matchIDs(merged.Match("shared")); !slices.Equal(got, tc.want) {
				t.Fatalf("merged IDs = %v, want %v", got, tc.want)
			}
			if got := merged.Match("Ignored"); len(got) != 0 {
				t.Fatalf("duplicate ID replaced preferred source: %+v", got)
			}
			if got := merged.Match("  "); got != nil {
				t.Fatalf("merge changed empty query semantics: %+v", got)
			}
		})
	}
}

// TestMergeIndexesSnapshotIsolation 验证合并、重发和外部修改不会改写已有索引。
func TestMergeIndexesSnapshotIsolation(t *testing.T) {
	t.Parallel()
	entries := []search.Entry{{ID: "plugin:dev.test.tool", Title: "时间工具", Kind: search.Plugin, Keywords: []string{"日期"}}}
	plugins := search.NewIndex(entries)
	apps := search.NewIndex([]search.Entry{{ID: "app:editor", Title: "Editor"}})
	merged := search.MergeIndexes(apps, plugins)
	entries[0].Title = "changed"
	entries[0].Keywords[0] = "changed"

	got := merged.Match("riqi")
	if len(got) != 1 || got[0].Title != "时间工具" || got[0].Kind != search.Plugin {
		t.Fatalf("pinyin metadata lost after merge: %+v", got)
	}
	got[0].Keywords[0] = "external mutation"
	for _, idx := range []*search.Index{plugins, merged} {
		if fresh := idx.Match("日期"); len(fresh) != 1 || fresh[0].Keywords[0] != "日期" {
			t.Fatalf("returned keywords changed immutable source: %+v", fresh)
		}
	}

	newPlugins := search.NewIndex([]search.Entry{{ID: "plugin:dev.test.tool", Title: "新版工具", Kind: search.Plugin}})
	next := search.MergeIndexes(apps, newPlugins)
	if len(next.Match("新版")) != 1 || len(next.Match("日期")) != 0 || len(next.Match("Editor")) != 1 {
		t.Fatal("source replacement retained stale plugin or lost applications")
	}
	if len(merged.Match("日期")) != 1 || len(merged.Match("新版")) != 0 {
		t.Fatal("new merge modified prior snapshot")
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
