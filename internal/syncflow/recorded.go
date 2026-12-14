package syncflow

import (
	"context"
	"errors"
	"time"

	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

var (
	ErrRecoveryRequired = errors.New("syncflow: local recovery requires inspection")
	ErrStageNotSaved    = errors.New("syncflow: candidate was not staged")
	ErrJournal          = errors.New("syncflow: recovery storage operation failed")
)

// Journal 由宿主按同步目标固定绑定；正式文件实现为 syncjournal.Store。
// Stage/Confirm 必须持久化成功才返回新修订号，失败可能已生效，不能自动重试。
// 实现须复制要保留的输入；返回状态中的字节由调用方独占。
// 普通远端提交不包含 Complete；宿主确认本地应用后才使用独立的 AppliedJournal。
type Journal interface {
	Load(context.Context) (syncjournal.State, error)
	Stage(context.Context, string, syncjournal.Pending) (syncjournal.State, error)
	Confirm(context.Context, string, string) (syncjournal.State, error)
}

// RecordedRequest 的共同基线只能从已应用日志认证读取，不接受 UI 提供的替代值。
type RecordedRequest struct {
	Enabled bool
	Local   syncmerge.Snapshot
	// AppliedRevision 必须来自捕获本机配置前的 ReadApplied；检查点领域强制核对它。
	AppliedRevision string
}

type recordedPlan struct {
	journal  Journal
	revision string
	before   []byte
}

// PrepareRecorded 读取并认证已应用基线，再准备普通合并计划及提交前本地密文。
// 本方法不写日志或远端；返回的计划在 Commit 时强制先 Stage，再写远端与 Confirm。
// 宿主须确保 journal 属于当前目标，并在准备到本地应用期间锁定或检测本地编辑。
func (client *Client) PrepareRecorded(
	ctx context.Context,
	passphrase []byte,
	request RecordedRequest,
	journal Journal,
) (*Plan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !request.Enabled {
		return nil, ErrDisabled
	}
	if client == nil || client.cipher == nil || journal == nil {
		return nil, ErrInvalidConfig
	}
	local, err := client.copySnapshot(request.Local)
	if err != nil {
		return nil, err
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return nil, journalError(err)
	}
	if state.Pending != nil {
		return nil, ErrRecoveryRequired
	}
	var baseline *Baseline
	if _, paired := client.codec.(CheckpointCodec); paired {
		appliedJournal, ok := journal.(AppliedJournal)
		if !ok {
			return nil, ErrInvalidConfig
		}
		if request.AppliedRevision != state.Revision {
			return nil, syncjournal.ErrConflict
		}
		applied, err := client.openAppliedState(ctx, passphrase, appliedJournal.Profile(), state)
		if err != nil {
			return nil, err
		}
		baseline = applied.Baseline
		clear(applied.Checkpoint)
	} else if len(state.Checkpoint) != 0 {
		return nil, ErrInvalidCheckpoint
	} else if len(state.Baseline) != 0 {
		plain, err := client.cipher.Open(ctx, passphrase, state.Baseline)
		if err != nil {
			return nil, err
		}
		snapshot, err := client.codec.Decode(plain.Data)
		clear(plain.Data)
		if err != nil {
			return nil, ErrInvalidBaseline
		}
		baseline = &Baseline{Generation: plain.Generation, Snapshot: snapshot}
	}
	plan, err := client.Prepare(ctx, passphrase, Request{Enabled: true, Local: local, Baseline: baseline})
	if err != nil {
		return nil, err
	}
	plain, err := client.codec.Encode(local)
	defer clear(plain)
	if err != nil {
		plan.Discard()
		return nil, ErrInvalidSnapshot
	}
	before, err := client.cipher.Seal(ctx, passphrase, syncproto.Plaintext{Generation: plan.generation, Data: plain})
	if err != nil {
		plan.Discard()
		return nil, err
	}
	plan.recorded = &recordedPlan{journal: journal, revision: state.Revision, before: before}
	return plan, nil
}

func (plan *Plan) stage(ctx context.Context, sealed []byte) (string, error) {
	state, err := plan.recorded.journal.Stage(ctx, plan.recorded.revision, syncjournal.Pending{
		Before: plan.recorded.before, Candidate: sealed,
		ExpectedVersion: plan.condition.ExpectedVersion, RequireAbsent: plan.condition.RequireAbsent,
	})
	if err != nil {
		// 替换可能已生效。仅在重新读到原修订且没有候选时，才允许重新预览。
		verify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		actual, loadErr := plan.recorded.journal.Load(verify)
		if loadErr == nil && actual.Revision == plan.recorded.revision && actual.Pending == nil {
			return "", errors.Join(ErrStageNotSaved, journalError(err))
		}
		return "", errors.Join(ErrRecoveryRequired, journalError(err))
	}
	return state.Revision, nil
}

func (plan *Plan) confirm(ctx context.Context, revision, version string) (string, error) {
	// 远端已确认后，晚到取消不能抹掉这一事实。同步尝试一次本地登记，不另起任务；
	// 新超时约束等待和检查点，但不能中断正在执行的文件系统调用。
	confirmContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	state, err := plan.recorded.journal.Confirm(confirmContext, revision, version)
	if err != nil {
		return "", errors.Join(ErrRecoveryRequired, journalError(err))
	}
	return state.Revision, nil
}

func (plan *Plan) writeError(err error) error {
	if plan.recorded != nil {
		return errors.Join(ErrRecoveryRequired, ErrCommitUncertain, err)
	}
	return errors.Join(ErrCommitUncertain, err)
}

func (plan *Plan) clearRecorded() {
	if plan.recorded != nil {
		clear(plan.recorded.before)
		plan.recorded = nil
	}
}

func journalError(err error) error {
	for _, category := range []error{
		context.Canceled, context.DeadlineExceeded, syncjournal.ErrInvalidState, syncjournal.ErrClosed,
		syncjournal.ErrConflict, syncjournal.ErrPending, syncjournal.ErrNotConfirmed, syncjournal.ErrIO,
		syncjournal.ErrCheckpointRequired,
	} {
		if errors.Is(err, category) {
			return category
		}
	}
	return ErrJournal
}
