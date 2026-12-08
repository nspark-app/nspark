package main

import (
	"bytes"
	"io"
	"sync"
	"time"
)

const (
	// jsLogPrefixBytes 是标准库日志默认日期时间前缀的固定字节数。
	jsLogPrefixBytes = len("2006/01/02 15:04:05 ")
	// jsLogLineBytes 是单行插件日志保留的最大字节数，超出部分截断。
	jsLogLineBytes = 8 << 10
	// jsLogWindowBytes 是一个限速窗口内允许写出的插件日志总量。
	jsLogWindowBytes = 256 << 10
	// jsLogWindow 是限速窗口长度；窗口内超限的行整行丢弃。
	jsLogWindow = time.Second
)

// jsLogWriter 只约束 NSGo 0.5.0 转发的 js console 日志，普通宿主日志原样通过。
//
// 沙箱包可以无限制调用 console.*，NSGo 直接以标准日志输出；入口层在此截断
// 单行并限制每秒总量，超限时每个窗口只写一条汇总，避免插件刷爆日志文件。
// 这是可用性保护，不改变插件可信度，也不构成内容审计或安全边界。
type jsLogWriter struct {
	out io.Writer
	now func() time.Time

	mu      sync.Mutex
	window  time.Time
	used    int
	dropped int
}

// newJSLogWriter 包装进程标准错误输出。
func newJSLogWriter(out io.Writer) *jsLogWriter {
	return &jsLogWriter{out: out, now: time.Now}
}

// Write 实现 io.Writer；被主动丢弃的行仍报告完整写入，避免日志包重复报错。
func (w *jsLogWriter) Write(p []byte) (int, error) {
	if !isJSLogLine(p) {
		_, err := w.out.Write(p)

		return len(p), err
	}

	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rollWindow(now)

	line := p
	if len(line) > jsLogLineBytes {
		// 截断可能落在多字节字符中间，先清理再补固定标记。
		text := bytes.ToValidUTF8(line[:jsLogLineBytes], nil)
		line = append(bytes.Clone(text), []byte("…[插件日志已截断]\n")...)
	}
	if w.used+len(line) > jsLogWindowBytes {
		w.dropped++
		if w.dropped == 1 {
			_, err := io.WriteString(w.out, "nspark: 插件日志超过速率上限，本窗口其余日志已丢弃\n")
			return len(p), err
		}
		return len(p), nil
	}
	w.used += len(line)
	if _, err := w.out.Write(line); err != nil {
		return len(p), err
	}

	return len(p), nil
}

// rollWindow 在进入新窗口时重置配额；dropped 用于本轮只写一次汇总。
func (w *jsLogWriter) rollWindow(now time.Time) {
	if !w.window.IsZero() && now.Sub(w.window) < jsLogWindow {
		return
	}
	w.window = now
	w.used = 0
	w.dropped = 0
}

// isJSLogLine 识别默认日期时间前缀后的 "js " 标记，不解析普通日志内容。
func isJSLogLine(line []byte) bool {
	if len(line) < jsLogPrefixBytes+3 {
		return false
	}
	return line[4] == '/' && line[7] == '/' && line[10] == ' ' &&
		line[13] == ':' && line[16] == ':' && line[19] == ' ' &&
		line[20] == 'j' && line[21] == 's' && line[22] == ' '
}
