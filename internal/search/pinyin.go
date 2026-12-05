package search

import (
	_ "embed"
	"strings"
	"unicode"
	"unicode/utf8"
)

// pinyinData 由 gen_pinyin.go 从 Unicode 17.0.0 Unihan kMandarin 字段生成。
//
//go:embed pinyin_data.txt
var pinyinData string

// mainReadings 保存每个汉字在 Unihan 主读音字段中的第一读音。
//
// 多音字只保留第一读音；声调已去除，ü 记作 v。
var mainReadings = loadMainReadings()

// pinyinSep 分隔无法参与拼音匹配的字符，避免跨词、跨标点拼接产生误命中。
const pinyinSep = '\x00'

// pinyinText 保存一段文本的预计算拼音形式与音节边界。
type pinyinText struct {
	full          string // 连续主读音，例如“显示设置”为 xianshishezhi。
	fullStarts    []int  // full 中允许作为匹配起点的字节位置。
	initial       string // 首字母形式，例如“显示设置”为 xssz。
	initialStarts []int  // initial 中允许作为匹配起点的字节位置。
}

// newPinyinText 预计算文本的完整拼音和首字母形式。
//
// 每个汉字的读音和每段连续 ASCII 字母数字都作为独立片段；
// 其他字符写入分隔符，使查询不能跨片段拼接。
func newPinyinText(text string) pinyinText {
	if !strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		// 纯字母数字标题已经有字面索引，不重复存储。
		return pinyinText{}
	}
	var full, initial strings.Builder
	var fullStarts, initialStarts []int

	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])

		// 汉字按主读音整体作为一个音节。
		if unicode.Is(unicode.Han, r) {
			syllable, ok := mainReadings[r]
			if !ok {
				full.WriteByte(pinyinSep)
				initial.WriteByte(pinyinSep)
				i += size
				continue
			}
			fullStarts = append(fullStarts, full.Len())
			full.WriteString(syllable)
			initialStarts = append(initialStarts, initial.Len())
			initial.WriteByte(syllable[0])
			i += size
			continue
		}

		// 连续 ASCII 字母数字保留为一段，支持中英文混合查询。
		if isASCIIAlnum(r) {
			start := i
			for i < len(text) {
				next, nextSize := utf8.DecodeRuneInString(text[i:])
				if !isASCIIAlnum(next) {
					break
				}
				i += nextSize
			}
			token := strings.ToLower(text[start:i])
			fullStarts = append(fullStarts, full.Len())
			full.WriteString(token)

			// 首字母形式用分隔符隔开完整英文片段，避免与相邻汉字首字母误拼接。
			initial.WriteByte(pinyinSep)
			initialStarts = append(initialStarts, initial.Len())
			initial.WriteString(token)
			continue
		}

		// 其他字符作为硬边界，只允许从其后重新开始匹配。
		full.WriteByte(pinyinSep)
		initial.WriteByte(pinyinSep)
		i += size
	}

	return pinyinText{
		full:          full.String(),
		fullStarts:    fullStarts,
		initial:       initial.String(),
		initialStarts: initialStarts,
	}
}

// match 判断 q 是否能从某个音节或片段边界开始匹配。
//
// 起点必须落在边界上，终点可以停在音节内部，以支持 “shez” 这类未完成查询；
// 这样既能命中标题中间/结尾的词，也不会在音节中部产生无关命中。
func (p pinyinText) match(q string) bool {
	for _, start := range p.fullStarts {
		if strings.HasPrefix(p.full[start:], q) {
			return true
		}
	}
	for _, start := range p.initialStarts {
		if strings.HasPrefix(p.initial[start:], q) {
			return true
		}
	}
	return false
}

// normalizePinyinQuery 把全 ASCII 查询规范为小写拼音查询。
//
// 含非 ASCII 字符或标点的查询不做拼音匹配，交给字面匹配处理。
func normalizePinyinQuery(query string) (string, bool) {
	var b strings.Builder
	b.Grow(len(query))
	for _, r := range query {
		switch {
		case 'A' <= r && r <= 'Z':
			b.WriteByte(byte(r + 'a' - 'A'))
		case 'a' <= r && r <= 'z', '0' <= r && r <= '9':
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	if b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}

// isASCIIAlnum 判断 r 是否为 ASCII 字母或数字。
func isASCIIAlnum(r rune) bool {
	return 'A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9'
}

// loadMainReadings 解析内嵌的主读音数据。
//
// 数据每行形如“一\tyi”，在包初始化时一次性载入，查询阶段不再解析或访问文件。
func loadMainReadings() map[rune]string {
	readings := make(map[rune]string, 45000)
	for line := range strings.SplitSeq(pinyinData, "\n") {
		char, syllable, ok := strings.Cut(line, "\t")
		if !ok || char == "" || syllable == "" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(char)
		if r != utf8.RuneError {
			readings[r] = syllable
		}
	}
	return readings
}
