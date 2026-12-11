package manifest

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// compilePattern 把入口匹配表达式编译为 Go RE2 正则。
//
// 支持两种写法：ZTools 风格的 `/表达式/标志` 和裸 RE2 表达式。分隔形式只按
// 最后一个斜杠切分，因此表达式内部的斜杠无需转义。i、m、s 映射为 Go 内联
// 标志；d、g、u、y 只影响 JavaScript 的匹配位置或 Unicode 模式，对单次
// “是否匹配”没有影响，接受但忽略。其它标志和无效表达式返回错误。
func compilePattern(raw string) (*regexp.Regexp, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty pattern")
	}

	expression, flags := raw, ""
	if strings.HasPrefix(raw, "/") {
		if end := strings.LastIndex(raw[1:], "/"); end >= 0 {
			expression, flags = raw[1:end+1], raw[end+2:]
		}
	}
	if expression == "" {
		return nil, errors.New("empty pattern")
	}

	var prefix strings.Builder
	for _, flag := range flags {
		switch flag {
		case 'i', 'm', 's':
			prefix.WriteRune(flag)
		case 'd', 'g', 'u', 'y':
			// JavaScript 的匹配位置/全局/Unicode 标志不影响单次匹配语义。
		default:
			return nil, fmt.Errorf("unsupported regex flag %q", flag)
		}
	}
	if prefix.Len() > 0 {
		expression = "(?" + prefix.String() + ")" + expression
	}

	pattern, err := regexp.Compile(expression)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression: %w", err)
	}

	return pattern, nil
}
