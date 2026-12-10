package search_test

import (
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/search"
)

func TestIndexMatchRanges(t *testing.T) {
	t.Parallel()
	ranges := search.MatchRanges(search.Entry{Title: "显示设置"}, "设置")
	if len(ranges) != 1 || ranges[0].Start != len("显示") || ranges[0].End != len("显示设置") {
		t.Fatalf("MatchRanges = %+v", ranges)
	}
	if got := search.MatchRanges(search.Entry{Title: "显示设置"}, "shezhi"); got != nil {
		t.Fatalf("pinyin MatchRanges = %+v, want nil", got)
	}
}

func TestIndexPinyinMatches(t *testing.T) {
	t.Parallel()

	const iconDataURI = "data:image/png;base64,AAAA"
	idx := search.NewIndex([]search.Entry{{
		ID:          "display",
		Title:       "显示设置",
		Target:      "ms-settings:display",
		Kind:        search.Setting,
		Icon:        "settings",
		IconDataURI: iconDataURI,
	}})

	tests := []struct {
		name  string
		query string
		want  bool
	}{
		{name: "Chinese literal", query: "设置", want: true},
		{name: "complete pinyin", query: "shezhi", want: true},
		{name: "incomplete pinyin", query: "shez", want: true},
		{name: "complete title pinyin", query: "xianshishezhi", want: true},
		{name: "incomplete title pinyin", query: "xianshishez", want: true},
		{name: "pinyin word at title tail", query: "shezhi", want: true},
		{name: "first syllable", query: "she", want: true},
		{name: "case insensitive", query: "ShEZhI", want: true},
		{name: "initials", query: "xssz", want: true},
		{name: "sub-syllable middle", query: "hez", want: false},
		{name: "cross-syllable middle", query: "ishe", want: false},
		{name: "skipped initials", query: "xsz", want: false},
		{name: "target is not searchable", query: "ms-settings:display", want: false},
		{name: "icon data uri is not searchable", query: "base64", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := idx.Match(tt.query)
			if (len(got) > 0) != tt.want {
				t.Fatalf("Match(%q) = %+v, want match %v", tt.query, got, tt.want)
			}
		})
	}

	got := idx.Match("设置")
	if len(got) != 1 || got[0].IconDataURI != iconDataURI {
		t.Fatalf("Match preserved entry = %+v, want IconDataURI %q", got, iconDataURI)
	}
}

func TestIndexPinyinKeyword(t *testing.T) {
	t.Parallel()

	idx := search.NewIndex([]search.Entry{{
		ID:       "control",
		Title:    "控制面板",
		Keywords: []string{"系统设置", "Display Settings"},
	}})

	for _, query := range []string{"shezhi", "shez", "xitong", "XITONG", "settings", "mianban"} {
		got := idx.Match(query)
		if len(got) != 1 || got[0].ID != "control" {
			t.Errorf("Match(%q) = %+v, want only entry control", query, got)
		}
	}
}

func TestIndexPinyinInTitleMiddleAndTail(t *testing.T) {
	t.Parallel()

	idx := search.NewIndex([]search.Entry{{ID: "middle", Title: "系统设置中心"}})

	for _, query := range []string{"xitong", "shezhi", "shez", "zhongxin"} {
		got := idx.Match(query)
		if len(got) != 1 || got[0].ID != "middle" {
			t.Errorf("Match(%q) = %+v, want only entry middle", query, got)
		}
	}

	for _, query := range []string{"ongzhi", "ngzhong"} {
		if got := idx.Match(query); got != nil {
			t.Errorf("Match(%q) = %+v, want nil for sub-syllable middle hit", query, got)
		}
	}
}

func TestIndexPinyinMixedChineseEnglish(t *testing.T) {
	t.Parallel()

	idx := search.NewIndex([]search.Entry{{ID: "wechat", Title: "微信WeChat"}})
	for _, query := range []string{"weixin", "wechat", "wx", "xinwechat"} {
		got := idx.Match(query)
		if len(got) != 1 || got[0].ID != "wechat" {
			t.Errorf("Match(%q) = %+v, want only entry wechat", query, got)
		}
	}
}

func TestIndexPinyinRanksAfterLiteralAndPreservesOrder(t *testing.T) {
	t.Parallel()

	entries := []search.Entry{
		{ID: "pinyin-a", Title: "设置一"},
		{ID: "literal", Title: "shezhi"},
		{ID: "pinyin-b", Title: "设置二"},
		{ID: "keyword", Title: "其它", Keywords: []string{"shezhi"}},
	}
	want := []string{"literal", "keyword", "pinyin-a", "pinyin-b"}

	got := matchIDs(search.Match(entries, "shezhi"))
	if !slices.Equal(got, want) {
		t.Errorf("Match result IDs = %v, want %v", got, want)
	}
}

func TestIndexSnapshotUnaffectedByLaterMutation(t *testing.T) {
	t.Parallel()

	keywords := []string{"系统设置"}
	entries := []search.Entry{{ID: "calc", Title: "计算器", Keywords: keywords}}
	idx := search.NewIndex(entries)

	entries[0].Title = "已修改"
	keywords[0] = "已修改"

	got := idx.Match("jisuanqi")
	if len(got) != 1 || got[0].Title != "计算器" {
		t.Fatalf("Match after title mutation = %+v, want original title", got)
	}
	got = idx.Match("xitong")
	if len(got) != 1 || got[0].Keywords[0] != "系统设置" {
		t.Fatalf("Match after keyword mutation = %+v, want original keyword", got)
	}

	got[0].Keywords[0] = "尝试修改索引"
	if fresh := idx.Match("xitong"); len(fresh) != 1 || fresh[0].Keywords[0] != "系统设置" {
		t.Fatalf("读取结果后索引的别名被修改: %+v", fresh)
	}
}

func TestIndexWhitespaceQuery(t *testing.T) {
	t.Parallel()

	idx := search.NewIndex([]search.Entry{{ID: "settings", Title: "设置"}})
	for _, query := range []string{"", " ", "\t\r\n", "　", "  　\t"} {
		if got := idx.Match(query); got != nil {
			t.Errorf("Match(%q) = %+v, want nil", query, got)
		}
	}
}

func TestMatchCompatibility(t *testing.T) {
	t.Parallel()

	entries := []search.Entry{
		{ID: "display", Title: "显示设置", Keywords: []string{"Display"}},
		{ID: "calculator", Title: "计算器"},
		{ID: "editor", Title: "Text Editor"},
	}
	for _, query := range []string{"设置", "shezhi", "shez", "xianshi", "editor", "", "  "} {
		want := matchIDs(search.NewIndex(entries).Match(query))
		got := matchIDs(search.Match(entries, query))
		if !slices.Equal(got, want) {
			t.Errorf("Match(%q) IDs = %v, want %v", query, got, want)
		}
	}
}

func matchIDs(entries []search.Entry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID
	}
	return ids
}
