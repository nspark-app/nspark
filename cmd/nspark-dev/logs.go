package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// devLogDirname 与 NSGo 的工程内目录一致，预览日志固定写入其中。
	devLogDirname = ".nsgo"
	// devLogFilename 是 nspark-dev run 和 preview 的追加日志；不包含用户输入。
	devLogFilename = "preview.log"
	// devLogMaxBytes 限制单次读取，避免异常大日志占用终端与内存。
	devLogMaxBytes = 1 << 20
	// devLogDefaultLines 是未指定 -n 时显示的末尾行数。
	devLogDefaultLines = 200
)

// runLogs 打印预览日志末尾内容或日志路径，不启动插件、不联网。
func runLogs(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	lines := fs.Int("n", devLogDefaultLines, "显示的末尾行数")
	pathOnly := fs.Bool("path", false, "只输出日志文件路径")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printLogsUsage(stdout)

			return exitOK
		}
		fmt.Fprintf(stderr, "nspark-dev logs: %s\n\n", sanitizeTerminal(err.Error()))
		printLogsUsage(stderr)

		return exitUsage
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "nspark-dev logs: 最多提供一个项目目录")
		printLogsUsage(stderr)

		return exitUsage
	}
	if *lines <= 0 {
		fmt.Fprintln(stderr, "nspark-dev logs: -n 必须大于 0")
		printLogsUsage(stderr)

		return exitUsage
	}

	directory := "."
	if fs.NArg() == 1 {
		directory = fs.Arg(0)
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "nspark-dev logs: 项目目录不可用：%s\n", sanitizeTerminal(directory))

		return exitUsage
	}

	logPath := filepath.Join(directory, devLogDirname, devLogFilename)
	if *pathOnly {
		fmt.Fprintln(stdout, logPath)

		return exitOK
	}

	data, err := readLogTail(logPath, devLogMaxBytes)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stdout, "尚无预览日志：%s\n", logPath)

		return exitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev logs: 读取日志失败：%s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	fmt.Fprint(stdout, tailLines(string(data), *lines))

	return exitOK
}

// previewLogWriter 同时写入预览日志文件与 stderr，并返回关闭函数。
// 日志目录或文件不可用时回退为仅 stderr，不阻塞预览启动。
func previewLogWriter(directory string, stderr io.Writer) (io.Writer, func()) {
	if stderr == nil {
		stderr = io.Discard
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		return stderr, func() {}
	}
	if err := os.MkdirAll(filepath.Join(directory, devLogDirname), 0o700); err != nil {
		return stderr, func() {}
	}
	file, err := os.OpenFile(filepath.Join(directory, devLogDirname, devLogFilename),
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return stderr, func() {}
	}

	return io.MultiWriter(stderr, file), func() { _ = file.Close() }
}

// readLogTail 有界读取日志文件内容；超出上限时保留末尾部分。
func readLogTail(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	offset := int64(0)
	if info.Size() > limit {
		offset = info.Size() - limit
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}

	return io.ReadAll(io.LimitReader(file, limit))
}

// tailLines 返回文本末尾 count 行，保留换行结构。
func tailLines(text string, count int) string {
	if count <= 0 || text == "" {
		return ""
	}
	lines := strings.SplitAfter(text, "\n")
	// SplitAfter 可能产生末尾空元素；按实际行数从后截取。
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) <= count {
		return strings.Join(lines, "")
	}

	return strings.Join(lines[len(lines)-count:], "")
}

// printLogsUsage 输出 logs 子命令用法。
func printLogsUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev logs [选项] [项目目录]

读取 nspark-dev run 和 preview 写入 .nsgo/preview.log 的末尾内容，不启动预览、不联网。
  默认项目目录为当前目录。

选项:
  -n int     显示的末尾行数（默认 200）
  -path      只输出日志文件路径
`)
}
