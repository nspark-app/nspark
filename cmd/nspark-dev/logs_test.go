package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTailLines 验证只保留末尾指定行数并保留换行结构。
func TestTailLines(t *testing.T) {
	text := "a\nb\nc\n"
	for _, tc := range []struct {
		name  string
		count int
		want  string
	}{
		{name: "全部", count: 10, want: "a\nb\nc\n"},
		{name: "末尾两行", count: 2, want: "b\nc\n"},
		{name: "一行", count: 1, want: "c\n"},
		{name: "零行", count: 0, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tailLines(text, tc.count); got != tc.want {
				t.Fatalf("tailLines() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestRunLogsReadsTail 验证读取预览日志末尾、-n 限制与 -path 输出。
func TestRunLogsReadsTail(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, devLogDirname), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, devLogDirname, devLogFilename)
	if err := os.WriteFile(logPath, []byte("first\nsecond\nthird\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"logs", "-n", "2", dir}, &stdout, &stderr); code != exitOK {
		t.Fatalf("run(logs) = %d，stderr=%q", code, stderr.String())
	}
	if got := stdout.String(); got != "second\nthird\n" {
		t.Fatalf("日志末尾 = %q", got)
	}

	stdout.Reset()
	if code := run(context.Background(), []string{"logs", "-path", dir}, &stdout, &stderr); code != exitOK {
		t.Fatalf("run(logs -path) = %d", code)
	}
	if got := strings.TrimSpace(stdout.String()); got != logPath {
		t.Fatalf("日志路径 = %q，期望 %q", got, logPath)
	}
}

// TestRunLogsMissingFileIsHonest 验证没有日志时不编造内容。
func TestRunLogsMissingFileIsHonest(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"logs", t.TempDir()}, &stdout, &stderr); code != exitOK {
		t.Fatalf("run(logs) = %d", code)
	}
	if !strings.Contains(stdout.String(), "尚无预览日志") {
		t.Fatalf("缺少无日志提示：%q", stdout.String())
	}
}

// TestPreviewLogWriterTeesToFile 验证预览日志同时写入 stderr 与项目日志文件。
func TestPreviewLogWriterTeesToFile(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	writer, closeLog := previewLogWriter(dir, &stderr)
	if _, err := writer.Write([]byte("line\n")); err != nil {
		t.Fatal(err)
	}
	closeLog()

	data, err := os.ReadFile(filepath.Join(dir, devLogDirname, devLogFilename))
	if err != nil || string(data) != "line\n" {
		t.Fatalf("日志文件 = %q, %v", data, err)
	}
	if stderr.String() != "line\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
