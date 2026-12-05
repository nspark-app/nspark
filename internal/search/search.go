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
)

// Entry 是启动器可以展示并打开的一条本地搜索结果。
type Entry struct {
	ID          string   // ID 在多次扫描间保持稳定，用于去重。
	Title       string   // Title 是展示名称。
	Target      string   // Target 是平台入口的路径或 URI，不参与匹配。
	Kind        Kind     // Kind 决定由平台还是由 NSpark 处理入口。
	Icon        string   // Icon 是内置图标名，空值使用来源类型的默认图标。
	IconDataURI string   // IconDataURI 是 Windows 适配器生成的不可变 data:image/png URL；为空时回退到 Icon。
	Keywords    []string // Keywords 是除 Title 外参与匹配的别名。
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
