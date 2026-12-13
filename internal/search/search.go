// Package search 定义本地搜索条目和启动器共用的匹配规则。
package search

import (
	"cmp"
	"slices"
	"strings"
)

// Kind 表示搜索条目的来源类型。
type Kind uint8

const (
	// Application 是可执行程序入口，通常来自开始菜单快捷方式。
	Application Kind = iota
	// Setting 是操作系统设置入口。
	Setting
	// HostSetting 是由 NSpark 自己处理的设置入口。
	HostSetting
	// Plugin 是仅可静态发现的已安装插件，不表示插件可运行。
	Plugin
)

// Entry 是启动器可以展示的本地搜索候选项；静态发现不保证入口可运行。
type Entry struct {
	ID          string   // ID 在多次扫描间保持稳定，用于去重。
	Title       string   // Title 是展示名称。
	Target      string   // Target 是平台入口的路径或 URI，不参与匹配；插件发现项保持为空。
	Kind        Kind     // Kind 决定入口来源与宿主处理方式。
	Icon        string   // Icon 是内置图标名，空值使用来源类型的默认图标。
	IconDataURI string   // IconDataURI 是 Windows 适配器生成的不可变 data:image/png URL；为空时回退到 Icon。
	Keywords    []string // Keywords 是除 Title 外参与匹配的别名。
	// Singleton 表示插件清单显式声明的单例入口；宿主据此复用已有实例。
	// 其他来源的条目保持 false，默认多实例。
	Singleton bool
	// RunWithoutUI 标识需要由宿主的一次性无界面任务管理器执行的插件入口。
	RunWithoutUI bool
	// Input 是打开该入口时交给插件的内容上下文（图片/文件/文本）；不参与匹配，
	// 只为剪贴板内容结果携带最小载荷。普通搜索条目为 nil。
	Input *Input
	// Subtitle 是结果卡片的次要说明，只用于展示，不参与匹配或拼音索引。
	// 动态搜索结果用它显示插件返回的补充文本；普通条目保持空值。
	Subtitle string
	// Dynamic 是 mainPush 动态结果的选择载荷；只由宿主设置和读取。
	Dynamic *DynamicResult
}

// DynamicResult 标识产生一条动态结果的插件请求与结果项，供宿主在选中时
// 通知原隐藏会话。它不是插件可见的持久身份，也不参与搜索匹配。
type DynamicResult struct {
	PluginID  string
	EntryCode string
	RequestID string
	ItemID    string
	Title     string
	Subtitle  string
}

// Input 是随入口打开交给插件的内容上下文；ImagePNG 可为空。
type Input struct {
	Text     string
	ImagePNG []byte
	Files    []InputFile
	// Dynamic 是动态搜索结果进入插件页面时携带的选中项；其他打开路径为 nil。
	Dynamic *DynamicResult
}

// InputFile 是文件上下文中的一个文件或目录。
type InputFile struct {
	Name      string
	Path      string
	Directory bool
}

// Match 返回标题、关键词或拼音匹配 query 的条目。
//
// 该函数是兼容入口，每次调用都会临时建立索引；对同一快照反复查询时应使用 Index。
func Match(entries []Entry, query string) []Entry {
	return NewIndex(entries).Match(query)
}

// Index 是某一快照下预先计算好的搜索索引。
//
// 索引建立后不再修改，可安全地重复查询；查询阶段不做拼音转写或文件 IO。
type Index struct {
	items []indexedEntry
}

// indexedEntry 保存条目本身及其预计算的匹配形式。
type indexedEntry struct {
	entry         Entry
	title         string
	keywords      []string
	titlePinyin   pinyinText
	keywordPinyin []pinyinText
}

// NewIndex 为 entries 建立索引。
//
// 标题和别名的字面形式、拼音与首字母都在这里一次性计算完成；
// 调用方之后修改 entries 或其关键词切片不会影响已建立的索引。
func NewIndex(entries []Entry) *Index {
	items := make([]indexedEntry, len(entries))
	for i, entry := range entries {
		// 复制关键词切片，保证索引持有的是建立时的快照。
		entry.Keywords = slices.Clone(entry.Keywords)

		keywords := make([]string, len(entry.Keywords))
		keywordPinyin := make([]pinyinText, len(entry.Keywords))
		for j, keyword := range entry.Keywords {
			keywords[j] = strings.ToLower(keyword)
			keywordPinyin[j] = newPinyinText(keyword)
		}

		items[i] = indexedEntry{
			entry:         entry,
			title:         strings.ToLower(entry.Title),
			keywords:      keywords,
			titlePinyin:   newPinyinText(entry.Title),
			keywordPinyin: keywordPinyin,
		}
	}
	return &Index{items: items}
}

// MergeIndexes 合并已有不可变索引，不重新计算标题、关键词或拼音。
//
// 前面的索引优先保留重复 ID；结果按标题小写和 ID 稳定排序。返回值始终
// 是独立索引，来源索引和其后的查询结果不会被合并操作改写。
func MergeIndexes(indexes ...*Index) *Index {
	items := make([]indexedEntry, 0)
	seen := make(map[string]struct{})
	for _, index := range indexes {
		if index == nil {
			continue
		}
		for _, item := range index.items {
			if _, ok := seen[item.entry.ID]; ok {
				continue
			}
			seen[item.entry.ID] = struct{}{}
			// 内部匹配数据不可变，可共享；只复制 items，避免排序改写来源索引。
			items = append(items, item)
		}
	}

	slices.SortFunc(items, func(a, b indexedEntry) int {
		if c := cmp.Compare(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.entry.ID, b.entry.ID)
	})
	return &Index{items: items}
}

// WithKeywordsByID 仅扩展已有条目的匹配形式，避免将用户别名传给打开器或最近使用。
// 未命中的 ID 不产生条目，原始索引及其预计算的拼音保持不变。
func (idx *Index) WithKeywordsByID(keywords map[string][]string) *Index {
	if idx == nil || len(keywords) == 0 {
		return idx
	}

	items := slices.Clone(idx.items)
	for index := range items {
		item := &items[index]
		extra := keywords[item.entry.ID]
		if len(extra) == 0 || item.entry.ID == "" {
			continue
		}
		item.keywords = slices.Grow(slices.Clip(item.keywords), len(extra))
		item.keywordPinyin = slices.Grow(slices.Clip(item.keywordPinyin), len(extra))
		for _, keyword := range extra {
			item.keywords = append(item.keywords, strings.ToLower(keyword))
			item.keywordPinyin = append(item.keywordPinyin, newPinyinText(keyword))
		}
	}
	return &Index{items: items}
}

// Range 描述一段文本中与查询匹配的 UTF-8 字节范围。
type Range struct {
	Start int
	End   int
}

// MatchRanges 返回标题中的字面命中范围；拼音查询没有可靠的一对一字符映射时返回 nil。
func MatchRanges(entry Entry, query string) []Range {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	q := strings.ToLower(query)
	lower := strings.ToLower(entry.Title)
	// Unicode lowercase mappings may change UTF-8 byte length; such a range cannot
	// be applied to the original text safely, so omit highlighting for that case.
	if len(q) != len(query) || len(lower) != len(entry.Title) {
		return nil
	}
	for from := 0; from < len(lower); {
		at := strings.Index(lower[from:], q)
		if at < 0 {
			break
		}
		start := from + at
		return []Range{{Start: start, End: start + len(q)}}
	}
	return nil
}

// Match 返回索引中匹配 query 的条目。
//
// query 为空或仅含空白时返回 nil。匹配不区分大小写，结果按匹配质量稳定排序：
// 标题完全匹配、标题前缀匹配、标题包含匹配、仅关键词匹配，最后是拼音匹配。
// 同一级别保持建立索引时的输入顺序。
func (idx *Index) Match(query string) []Entry {
	query = strings.TrimSpace(query)
	if query == "" || idx == nil {
		return nil
	}

	q := strings.ToLower(query)
	pinyinQuery, pinyinable := normalizePinyinQuery(query)

	matches := make([]ranked, 0, len(idx.items))
	for _, item := range idx.items {
		rank := item.literalRank(q)
		if rank < 0 && pinyinable && item.pinyinMatch(pinyinQuery) {
			rank = rankPinyin
		}
		if rank < 0 {
			continue
		}
		matches = append(matches, ranked{entry: item.entry, rank: rank})
	}
	if len(matches) == 0 {
		return nil
	}

	slices.SortStableFunc(matches, func(a, b ranked) int {
		return cmp.Compare(a.rank, b.rank)
	})

	result := make([]Entry, len(matches))
	for i, match := range matches {
		result[i] = match.entry
		// 结果交给启动器等调用方，不能借由可变的别名切片改写索引。
		result[i].Keywords = slices.Clone(match.entry.Keywords)
	}
	return result
}

// literalRank 返回条目相对 q 的字面匹配级别；不匹配时返回 -1。
func (item indexedEntry) literalRank(q string) int {
	switch {
	case item.title == q:
		return rankTitleExact
	case strings.HasPrefix(item.title, q):
		return rankTitlePrefix
	case strings.Contains(item.title, q):
		return rankTitleContains
	}

	for _, keyword := range item.keywords {
		if strings.Contains(keyword, q) {
			return rankKeyword
		}
	}
	return -1
}

// pinyinMatch 判断标题或任一别名是否以 q 命中拼音或首字母。
func (item indexedEntry) pinyinMatch(q string) bool {
	if item.titlePinyin.match(q) {
		return true
	}
	for i := range item.keywordPinyin {
		if item.keywordPinyin[i].match(q) {
			return true
		}
	}
	return false
}

// ranked 记录候选条目的匹配级别。
type ranked struct {
	entry Entry
	rank  int
}

// 匹配级别越小越靠前；拼音匹配始终排在字面匹配和关键词匹配之后。
const (
	rankTitleExact = iota
	rankTitlePrefix
	rankTitleContains
	rankKeyword
	rankPinyin
)
