package installflow

import (
	"errors"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// Phase 仅表示本地安装登记流程，不表示插件已授权或正在运行。
type Phase string

const (
	Idle          Phase = "idle"
	Opening       Phase = "opening"
	Preparing     Phase = "preparing"
	Previewing    Phase = "preview"
	Committing    Phase = "committing"
	Cleaning      Phase = "cleaning"
	CleanupFailed Phase = "cleanup_failed"
	Complete      Phase = "complete"
	Unavailable   Phase = "unavailable"
	Closed        Phase = "closed"
)

var (
	ErrBusy        = errors.New("app: finish or cancel the current plugin installation first")
	ErrUnavailable = errors.New("app: local plugin installation is unavailable")
	ErrNoPreview   = errors.New("app: no plugin preview to confirm")
	ErrManyFiles   = errors.New("app: import one plugin package at a time")
	ErrFile        = errors.New("app: select one local .nspark package")
)

// State 是后台发布给图线程的独立展示快照，不含 Store/Session owner。
// Revision 单调递增，让多个 goroutine 的 Post 到达顺序不影响最新状态。
type State struct {
	Revision         uint64
	Phase            Phase
	Records          []catalog.Record
	Preview          *install.Preview
	Message          string
	Error            bool
	RecoveryRequired bool
}

// Clone 不与来源共享清单切片或当前安装记录。
func (s State) Clone() State {
	s.Records = slices.Clone(s.Records)
	for i := range s.Records {
		s.Records[i] = s.Records[i].Clone()
	}
	if s.Preview != nil {
		preview := s.Preview.Clone()
		s.Preview = &preview
	}

	return s
}

// busy 对应有界后台操作，预览仍允许风险弹层和取消，但不能接收另一包。
func (s State) Busy() bool {
	switch s.Phase {
	case Opening, Preparing, Committing, Cleaning:
		return true
	default:
		return false
	}
}
