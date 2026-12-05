//go:build ignore

// gen_pinyin 从 Unicode 17.0.0 Unihan_Readings.txt 的 kMandarin 字段生成 pinyin_data.txt。
//
// 多音字只取 kMandarin 的第一个读音；读音去除声调，ü 记作 v。
// 输出只包含字符到主读音的映射，用于离线拼音匹配。
//
// 可复现生成步骤（务必在新建的空临时目录下载和解压）：
//
//	curl -fsSL -o Unihan.zip https://www.unicode.org/Public/17.0.0/ucd/Unihan.zip
//	unzip -p Unihan.zip Unihan_Readings.txt > Unihan_Readings.txt
//
// 回到仓库根目录，再传入提取文件的绝对路径：
//
//	go run internal/search/gen_pinyin.go -in <临时目录>/Unihan_Readings.txt -out internal/search/pinyin_data.txt
//
// 生成器只读取传入的数据文件，不执行下载内容中的任何代码。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// kMandarinField 是 Unihan 主读音字段名。
const kMandarinField = "kMandarin"

// toneReplacer 去除拼音声调，并把韵母 ü 规范为 v。
var toneReplacer = strings.NewReplacer(
	"ā", "a", "á", "a", "ǎ", "a", "à", "a",
	"ē", "e", "é", "e", "ě", "e", "è", "e",
	"ī", "i", "í", "i", "ǐ", "i", "ì", "i",
	"ō", "o", "ó", "o", "ǒ", "o", "ò", "o",
	"ū", "u", "ú", "u", "ǔ", "u", "ù", "u",
	"ǖ", "v", "ǘ", "v", "ǚ", "v", "ǜ", "v", "ü", "v",
	"ń", "n", "ň", "n", "ǹ", "n", "ḿ", "m",
)

func main() {
	in := flag.String("in", "", "Unihan_Readings.txt 路径")
	out := flag.String("out", "pinyin_data.txt", "输出文件路径")
	flag.Parse()

	if *in == "" {
		fmt.Fprintln(os.Stderr, "-in 必填")
		os.Exit(2)
	}

	readings, err := readReadings(*in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := writeReadings(*out, readings); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "已生成 %d 条主读音: %s\n", len(readings), *out)
}

// readReadings 读取 kMandarin 字段并保留每个字符的第一个读音。
func readReadings(path string) (map[rune]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	readings := make(map[rune]string, 45000)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || line[0] == '#' {
			continue
		}

		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || fields[1] != kMandarinField {
			continue
		}
		if !strings.HasPrefix(fields[0], "U+") {
			continue
		}

		code, err := strconv.ParseUint(fields[0][2:], 16, 32)
		if err != nil {
			continue
		}

		syllable, _, _ := strings.Cut(fields[2], " ")
		syllable = normalizeSyllable(syllable)
		if syllable == "" {
			continue
		}
		readings[rune(code)] = syllable
	}
	return readings, scanner.Err()
}

// normalizeSyllable 去除声调并只保留 ASCII 小写字母。
func normalizeSyllable(s string) string {
	s = toneReplacer.Replace(strings.ToLower(s))

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if 'a' <= r && r <= 'z' {
			b.WriteByte(byte(r))
		}
	}
	return b.String()
}

// writeReadings 按码点排序写出数据，保证生成结果可复现。
func writeReadings(path string, readings map[rune]string) error {
	runes := make([]rune, 0, len(readings))
	for r := range readings {
		runes = append(runes, r)
	}
	slices.Sort(runes)

	var b strings.Builder
	b.Grow(len(runes) * 8)
	for _, r := range runes {
		b.WriteRune(r)
		b.WriteByte('\t')
		b.WriteString(readings[r])
		b.WriteByte('\n')
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
