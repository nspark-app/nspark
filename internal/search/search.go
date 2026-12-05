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
)

// Entry 是启动器可以展示并打开的一条本地搜索结果。
type Entry struct {
	ID       string   // ID 在多次扫描间保持稳定，用于去重。
	Title    string   // Title 是展示名称。
	Target   string   // Target 是打开条目时交给平台的路径或 URI。
	Kind     Kind     // Kind 区分程序入口与系统设置。
	Icon     string   // Icon 是内置图标名，空值使用来源类型的默认图标。
	Keywords []string // Keywords 是除 Title 外参与匹配的别名。
}

// Match 返回标题或关键词包含 query 的条目。
//
// query 为空或仅含空白时返回 nil。匹配不区分大小写；结果按匹配质量稳定排序：
// 标题完全匹配、标题前缀匹配、标题包含匹配，最后是仅关键词匹配。
// 同一级别保持输入顺序。
func Match(entries []Entry, query string) []Entry {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}

	q := strings.ToLower(query)
	matches := make([]ranked, 0, len(entries))
	for _, entry := range entries {
		rank := matchRank(entry, q)
		if rank < 0 {
			continue
		}
		matches = append(matches, ranked{entry: entry, rank: rank})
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
	}
	return result
}

// ranked 记录候选条目的匹配级别。
type ranked struct {
	entry Entry
	rank  int
}

// 匹配级别越小越靠前。
const (
	rankTitleExact = iota
	rankTitlePrefix
	rankTitleContains
	rankKeyword
)

// matchRank 返回 entry 相对 q 的匹配级别；不匹配时返回 -1。
func matchRank(entry Entry, q string) int {
	title := strings.ToLower(entry.Title)
	switch {
	case title == q:
		return rankTitleExact
	case strings.HasPrefix(title, q):
		return rankTitlePrefix
	case strings.Contains(title, q):
		return rankTitleContains
	}

	for _, keyword := range entry.Keywords {
		if strings.Contains(strings.ToLower(keyword), q) {
			return rankKeyword
		}
	}
	return -1
}
