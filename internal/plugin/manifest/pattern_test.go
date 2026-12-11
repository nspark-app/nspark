package manifest

import (
	"sync"
	"testing"
)

// TestCompilePattern 验证裸表达式与 /表达式/标志 两种写法及标志映射。
func TestCompilePattern(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		text    string
		matches bool
		wantErr bool
	}{
		{name: "裸表达式", raw: `^https?://`, text: "https://example.com", matches: true},
		{name: "裸表达式不匹配", raw: `^https?://`, text: "example.com", matches: false},
		{name: "分隔表达式", raw: `/^\d+$/`, text: "12345", matches: true},
		{name: "分隔表达式带忽略大小写", raw: `/^abc$/i`, text: "ABC", matches: true},
		{name: "分隔表达式带多行", raw: `/^b$/m`, text: "a\nb", matches: true},
		{name: "表达式内斜杠", raw: `/^a\/b$/`, text: "a/b", matches: true},
		{name: "忽略 JavaScript 匹配位置标志", raw: `/abc/gu`, text: "abc", matches: true},
		{name: "空表达式", raw: "  ", wantErr: true},
		{name: "分隔空表达式", raw: "//i", wantErr: true},
		{name: "未知标志", raw: `/abc/x`, wantErr: true},
		{name: "无效表达式", raw: `(`, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pattern, err := compilePattern(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("compilePattern(%q) 未返回错误", tc.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("compilePattern(%q) error = %v", tc.raw, err)
			}
			if got := pattern.MatchString(tc.text); got != tc.matches {
				t.Fatalf("MatchString(%q) = %v，期望 %v", tc.text, got, tc.matches)
			}
		})
	}
}

// TestEntryMatchesRegex 验证 regex 入口只在文本满足表达式时命中。
func TestEntryMatchesRegex(t *testing.T) {
	t.Parallel()

	entry := Entry{Type: "regex", Regex: `/^https?:\/\//i`}
	if !entry.MatchesRegex("HTTPS://example.com") {
		t.Fatal("正则入口应命中 HTTPS 地址")
	}
	if entry.MatchesRegex("example.com") {
		t.Fatal("正则入口不应命中普通文本")
	}
	if entry.MatchesRegex("   ") {
		t.Fatal("空白文本不应命中正则入口")
	}
	if (Entry{Type: "regex", Regex: `(`, MainPush: true}).MatchesRegex("x") {
		t.Fatal("mainPush 或无效表达式不应命中")
	}
	if (Entry{Type: "text", Regex: `.+`}).MatchesRegex("x") {
		t.Fatal("非 regex 类型不应命中")
	}
}

// TestEntryMatchesTextWithPattern 验证 over 入口的排除表达式支持同一语法。
func TestEntryMatchesTextWithPattern(t *testing.T) {
	t.Parallel()

	entry := Entry{Type: "over", Exclude: `/(密码|token)/i`}
	if entry.MatchesText("我的 Token 是 abc") {
		t.Fatal("排除表达式应按忽略大小写生效")
	}
	if !entry.MatchesText("普通文本") {
		t.Fatal("未命中排除表达式的文本应被接受")
	}
}

// TestCompilePatternReusesCompiledResult 验证同一模式（含首尾空白）复用已编译
// 正则，避免每次输入都重复编译。
func TestCompilePatternReusesCompiledResult(t *testing.T) {
	t.Parallel()

	first, err := compilePattern(`/cache-reuse/i`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := compilePattern(" /cache-reuse/i ")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("相同模式应复用已编译的正则")
	}
}

// TestCompilePatternConcurrent 验证并发首次编译同一模式仍返回可用结果，
// 缓存读写受互斥保护。
func TestCompilePatternConcurrent(t *testing.T) {
	t.Parallel()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 64 {
				pattern, err := compilePattern(`/concurrent-\d+/i`)
				if err != nil || !pattern.MatchString("CONCURRENT-42") {
					t.Errorf("并发编译结果异常: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// BenchmarkEntryMatchesRegexCached 衡量实际入口匹配路径的重复调用开销。
func BenchmarkEntryMatchesRegexCached(b *testing.B) {
	entry := Entry{Type: "regex", Regex: `/^https?:\/\/[^\s/]+/i`}
	text := "HTTPS://example.com/path"
	for b.Loop() {
		if !entry.MatchesRegex(text) {
			b.Fatal("regex entry should match")
		}
	}
}

// BenchmarkParsePattern 衡量不经过缓存的完整编译开销，作为对照。
func BenchmarkParsePattern(b *testing.B) {
	for b.Loop() {
		if _, err := parsePattern(`/^https?:\/\/[^\s/]+/i`); err != nil {
			b.Fatal(err)
		}
	}
}
