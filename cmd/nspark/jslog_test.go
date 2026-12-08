package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

const jsTestPrefix = "2026/12/08 15:04:05 "

func TestJSLogWriterPassesThroughHostLogs(t *testing.T) {
	var out bytes.Buffer
	writer := newJSLogWriter(&out)
	line := []byte(jsTestPrefix + "ERROR 本地插件安装资源未能完全关闭\n")
	if _, err := writer.Write(line); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != string(line) {
		t.Fatalf("host log = %q, want %q", got, line)
	}

	// 没有默认日期时间前缀的普通输出不能被当作插件日志处理。
	out.Reset()
	plain := []byte("js log: 这行不是标准日志格式\n")
	writer.Write(plain)
	if got := out.String(); got != string(plain) {
		t.Fatalf("plain output = %q", got)
	}
}

func TestJSLogWriterTruncatesLongLines(t *testing.T) {
	var out bytes.Buffer
	writer := newJSLogWriter(&out)
	line := []byte(jsTestPrefix + "js log: " + strings.Repeat("长", jsLogLineBytes) + "\n")
	if _, err := writer.Write(line); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "…[插件日志已截断]") {
		t.Fatalf("oversized line was not marked: %q", got)
	}
	// 截断保留量加上固定标记与换行，不能继续无界增长。
	if len(got) > jsLogLineBytes+len("…[插件日志已截断]\n") {
		t.Fatalf("truncated line still %d bytes", len(got))
	}
}

func TestJSLogWriterRateLimitsWithinWindow(t *testing.T) {
	var out bytes.Buffer
	writer := newJSLogWriter(&out)
	now := time.Date(2026, 12, 8, 15, 4, 5, 0, time.UTC)
	writer.now = func() time.Time { return now }

	line := []byte(jsTestPrefix + "js log: " + strings.Repeat("x", 4<<10) + "\n")
	written := jsLogWindowBytes/len(line) + 1
	for range written {
		if _, err := writer.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	got := out.String()
	if strings.Count(got, "插件日志超过速率上限") != 1 {
		t.Fatalf("window summary count = %d in %q", strings.Count(got, "插件日志超过速率上限"), got)
	}
	if strings.Count(got, "js log:") != written-1 {
		t.Fatalf("kept lines = %d, want %d", strings.Count(got, "js log:"), written-1)
	}

	// 新窗口恢复配额并再次允许写出。
	now = now.Add(jsLogWindow)
	out.Reset()
	if _, err := writer.Write(line); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Count(got, "js log:") != 1 {
		t.Fatalf("next window output = %q", got)
	}
}
