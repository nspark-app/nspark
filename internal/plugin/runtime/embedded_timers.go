package runtime

import (
	_ "embed"
	"slices"
	"strconv"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

// NSGo 0.5.0 没有暂停单个 ViewRuntime 的接口。只在内嵌正文的独立 VM 中
// 安装调度适配层，保留原始 bundle 供子窗口使用，不改变宿主图的时钟。
//
//go:embed embedded_timers.js
var embeddedTimers string

func withEmbeddedTimers(source string, hidden bool, limit int) string {
	return embeddedTimers + "(globalThis, " + strconv.FormatBool(hidden) + ", " + strconv.Itoa(limit) + ");\n" + source
}

// 只有启动器正文绑定标题栏桥。调用方持有会话锁，授权以该实例的快照为准。
func (session *Session) managesEmbeddedTimers() bool {
	return session.titleSearch != nil && !slices.Contains(session.capabilities, capability.BackgroundRunning)
}

// SetEmbeddedHidden 在图线程通知当前正文进入或离开隐藏恢复期。
// 已授权实例与未绑定正文的任务沿用 NSGo 调度，恢复期限始终由宿主管理。
func (session *Session) SetEmbeddedHidden(hidden bool) {
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.managesEmbeddedTimers() || session.embeddedHidden == hidden ||
		session.state.Phase == PhaseClosing || session.state.Phase == PhaseClosed {
		return
	}
	session.embeddedHidden = hidden
	if session.view != nil {
		// Send 只将布尔值排入本会话的队列，不调用 JS，也不开放反向 Host 方法。
		_ = session.titleSearch.host.Send("nspark.embedded.hidden", hidden)
	}
}
