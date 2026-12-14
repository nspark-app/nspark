package installflow

import (
	"errors"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// Phase 仅表示本地插件登记及状态更改流程，不表示插件已授权或正在运行。
type Phase string

const (
	Idle            Phase = "idle"
	Opening         Phase = "opening"
	Preparing       Phase = "preparing"
	Previewing      Phase = "preview"
	Committing      Phase = "committing"
	ChangingEnabled Phase = "changing_enabled"
	ClearingData    Phase = "clearing_data"
	Removing        Phase = "removing"
	Cleaning        Phase = "cleaning"
	CleanupFailed   Phase = "cleanup_failed"
	Complete        Phase = "complete"
	Unavailable     Phase = "unavailable"
	Closed          Phase = "closed"
)

var (
	ErrBusy        = errors.New("app: finish or cancel the current plugin installation first")
	ErrUnavailable = errors.New("app: local plugin installation is unavailable")
	ErrNoPreview   = errors.New("app: no plugin preview to confirm")
	ErrManyFiles   = errors.New("app: import one plugin package at a time")
	ErrFile        = errors.New("app: select one local .nspp package")
	// ErrIdentityMismatch 表示包内清单的 ID 或版本与市场目录条目不一致。
	ErrIdentityMismatch = errors.New("app: plugin package identity does not match the market entry")
)

// State 是后台发布给图线程的独立展示快照，不含 Store/Session owner。
// Revision 单调递增，让多个 goroutine 的 Post 到达顺序不影响最新状态。
type State struct {
	Revision uint64
	Phase    Phase
	Records  []catalog.Record
	Preview  *install.Preview
	// MissingResource 只供恢复页提示与确认卸载，不进入可运行清单。
	MissingResource *catalog.Record
	// EnabledResult 只包含本次启用动作已确认的精确记录，不表示能力已授权或插件已运行。
	// 同值成功也会设置；未提交失败或结果不确定时保持 nil。
	EnabledResult     *catalog.Record
	Message           string
	Error             bool
	RecoveryRequired  bool
	uninstallRevision uint64
}

// ConfirmedUninstallSnapshot 仅对已提交卸载或刷新已核实清单的当次快照生效。
// 即使清理失败，搜索仍应使用这份清单。后续操作不能沿用旧的确认。
func (state State) ConfirmedUninstallSnapshot() bool {
	return state.Revision != 0 && state.uninstallRevision == state.Revision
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
	if s.EnabledResult != nil {
		record := s.EnabledResult.Clone()
		s.EnabledResult = &record
	}
	if s.MissingResource != nil {
		record := s.MissingResource.Clone()
		s.MissingResource = &record
	}

	return s
}

// busy 对应有界后台操作，预览仍允许风险弹层和取消，但不能接收另一包。
func (s State) Busy() bool {
	switch s.Phase {
	case Opening, Preparing, Committing, ChangingEnabled, ClearingData, Removing, Cleaning:
		return true
	default:
		return false
	}
}
