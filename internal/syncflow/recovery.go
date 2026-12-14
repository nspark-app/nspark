package syncflow

import (
	"context"
	"errors"

	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

var (
	ErrNoRecovery = errors.New("syncflow: no pending recovery")
	// ErrRecoveryStateChanged 表示恢复核对期间远端候选或本机恢复日志发生变化。
	ErrRecoveryStateChanged = errors.New("syncflow: recovery state changed during inspection")
)

type RecoveryRemoteState uint8

const (
	RecoveryRemoteUnknown RecoveryRemoteState = iota
	RecoveryRemoteMissing
	RecoveryRemoteDifferent
	RecoveryRemoteCandidate
)

type RecoveryRequest struct {
	Enabled bool
	Journal Journal
	// RemotePassphrase 只用于核对其他设备换钥后的远端，不替代本机认证口令。
	RemotePassphrase []byte
}

// RecoveryReport 只是一次经过认证的只读观察，不是应用或清理日志的授权。
// Before/Candidate/Remote 可能含秘密，不得直接记日志；返回值由调用方独占。
// RecoveryRemoteCandidate 表示观察时远端外壳与原始候选相同，不保证之后仍是最新版本。
type RecoveryReport struct {
	Generation      string
	JournalRevision string
	DataRevision    string
	RemoteState     RecoveryRemoteState
	RemoteVersion   string
	Discard         RecoveryDiscard
	Before          syncmerge.Snapshot
	Candidate       syncmerge.Snapshot
	Remote          syncmerge.Snapshot
}

// RecoveryDiscard 绑定只读核对时的本机日志和远端对象，不携带明文或口令。
type RecoveryDiscard struct {
	revision string
	version  string
	digest   string
}

func (discard RecoveryDiscard) Available() bool {
	return discard.revision != ""
}

type discardJournal interface {
	Journal
	DiscardUnconfirmed(context.Context, string) (syncjournal.State, error)
}

type checkpointRevisionReader interface {
	CheckpointDataRevision(syncmerge.Snapshot, []byte) (string, error)
}

// InspectRecovery 认证全部本地恢复快照，再重读远端核对原始候选。
// 即使日志已有 ConfirmedVersion 也不跳过网络和认证；不同或缺失时保留现场，
// 不自动重传、确认、覆盖本地或推进基线。宿主后续操作仍须使用返回的修订号作 CAS。
func (client *Client) InspectRecovery(
	ctx context.Context,
	passphrase []byte,
	request RecoveryRequest,
) (RecoveryReport, error) {
	if err := ctx.Err(); err != nil {
		return RecoveryReport{}, err
	}
	if !request.Enabled {
		return RecoveryReport{}, ErrDisabled
	}
	if client == nil || client.cipher == nil || request.Journal == nil {
		return RecoveryReport{}, ErrInvalidConfig
	}
	state, err := request.Journal.Load(ctx)
	if err != nil {
		return RecoveryReport{}, journalError(err)
	}
	if state.Pending == nil {
		return RecoveryReport{}, ErrNoRecovery
	}
	candidate, err := client.openSnapshot(ctx, passphrase, state.Pending.Candidate)
	if err != nil {
		return RecoveryReport{}, err
	}
	before, err := client.openSnapshot(ctx, passphrase, state.Pending.Before)
	if err != nil {
		return RecoveryReport{}, err
	}
	if before.Generation != candidate.Generation {
		return RecoveryReport{}, ErrGenerationChanged
	}
	var dataRevision string
	if _, paired := client.codec.(CheckpointCodec); paired {
		journal, ok := request.Journal.(AppliedJournal)
		if !ok {
			return RecoveryReport{}, ErrInvalidConfig
		}
		applied, err := client.openAppliedState(ctx, passphrase, journal.Profile(), state)
		if err != nil {
			return RecoveryReport{}, err
		}
		if reader, ok := client.codec.(checkpointRevisionReader); ok && applied.Baseline != nil {
			dataRevision, err = reader.CheckpointDataRevision(applied.Baseline.Snapshot, applied.Checkpoint)
			if err != nil {
				clear(applied.Checkpoint)
				return RecoveryReport{}, err
			}
		}
		clear(applied.Checkpoint)
		if applied.Baseline != nil && applied.Baseline.Generation != candidate.Generation {
			return RecoveryReport{}, ErrGenerationChanged
		}
	} else if len(state.Checkpoint) != 0 {
		return RecoveryReport{}, ErrInvalidCheckpoint
	} else if len(state.Baseline) != 0 {
		baseline, err := client.openSnapshot(ctx, passphrase, state.Baseline)
		if err != nil {
			return RecoveryReport{}, err
		}
		if baseline.Generation != candidate.Generation {
			return RecoveryReport{}, ErrGenerationChanged
		}
	}
	report := RecoveryReport{
		Generation: candidate.Generation, JournalRevision: state.Revision, DataRevision: dataRevision,
		Before: before.Snapshot, Candidate: candidate.Snapshot,
	}
	unconfirmed := state.Pending.ConfirmedVersion == ""
	creating := state.Pending.RequireAbsent && len(state.Baseline) == 0 && unconfirmed
	object, err := client.remote.Read(ctx)
	if err != nil && !errors.Is(err, syncremote.ErrNotFound) {
		return RecoveryReport{}, remoteError(err)
	}
	if errors.Is(err, syncremote.ErrNotFound) {
		report.RemoteState = RecoveryRemoteMissing
		if creating {
			report.Discard = RecoveryDiscard{revision: state.Revision}
		}
	} else {
		if object.Version == "" || len(object.Data) == 0 || len(object.Data) > syncproto.MaxSealedBytes {
			clear(object.Data)
			return RecoveryReport{}, ErrRemote
		}
		defer clear(object.Data)
		remotePassphrase := passphrase
		if len(request.RemotePassphrase) != 0 {
			remotePassphrase = request.RemotePassphrase
		}
		remote, err := client.openSnapshot(ctx, remotePassphrase, object.Data)
		if err != nil {
			return RecoveryReport{}, err
		}
		// 两台设备同时首次创建时各自生成代次。落败方只能放弃本机未确认候选，不能应用异代次数据。
		if remote.Generation != candidate.Generation && !creating {
			return RecoveryReport{}, ErrGenerationChanged
		}
		if remote.Generation == candidate.Generation {
			report.Remote = remote.Snapshot
		}
		report.RemoteVersion = object.Version
		report.RemoteState = RecoveryRemoteDifferent
		candidateEnvelope, err := syncproto.Decode(state.Pending.Candidate)
		if err != nil {
			return RecoveryReport{}, ErrInvalidSnapshot
		}
		remoteEnvelope, err := syncproto.Decode(object.Data)
		if err != nil {
			return RecoveryReport{}, ErrInvalidSnapshot
		}
		if candidateEnvelope == remoteEnvelope {
			report.RemoteState = RecoveryRemoteCandidate
		} else if unconfirmed {
			digest, err := checkpointBaselineDigest(object.Data)
			if err != nil {
				return RecoveryReport{}, ErrInvalidSnapshot
			}
			report.Discard = RecoveryDiscard{revision: state.Revision, version: object.Version, digest: digest}
		}
	}
	current, err := request.Journal.Load(ctx)
	if err != nil {
		return RecoveryReport{}, journalError(err)
	}
	if current.Revision != state.Revision {
		return RecoveryReport{}, errors.Join(ErrRecoveryStateChanged, syncjournal.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return RecoveryReport{}, err
	}
	return report, nil
}

// DiscardRecovery 经用户明确确认后重新认证两端。只撤销未确认候选，不改远端、配置或共同基线。
func (client *Client) DiscardRecovery(ctx context.Context, passphrase []byte, request RecoveryRequest, expected RecoveryDiscard) error {
	if !expected.Available() {
		return ErrRecoveryStateChanged
	}
	journal, ok := request.Journal.(discardJournal)
	if !ok {
		return ErrInvalidConfig
	}
	report, err := client.InspectRecovery(ctx, passphrase, request)
	if err != nil {
		return err
	}
	if report.Discard != expected {
		return ErrRecoveryStateChanged
	}
	if _, err := journal.DiscardUnconfirmed(ctx, expected.revision); err != nil {
		return errors.Join(ErrRecoveryRequired, journalError(err))
	}
	return nil
}

// ConfirmRecovery 仅在用户确认恢复时调用。重新认证远端原始候选后，补记丢失的写入回执。
// 已确认的日志不重复写入，返回的修订号只用于本轮 CompleteApplied。
func (client *Client) ConfirmRecovery(
	ctx context.Context,
	passphrase []byte,
	request RecoveryRequest,
	expectedRevision string,
) (string, error) {
	report, err := client.InspectRecovery(ctx, passphrase, request)
	if err != nil {
		return "", err
	}
	if report.RemoteState != RecoveryRemoteCandidate || report.JournalRevision != expectedRevision {
		return "", ErrRecoveryStateChanged
	}
	state, err := request.Journal.Load(ctx)
	if err != nil {
		return "", journalError(err)
	}
	if state.Pending == nil || state.Revision != expectedRevision {
		return "", ErrRecoveryStateChanged
	}
	if state.Pending.ConfirmedVersion != "" {
		return state.Revision, nil
	}
	confirmed, err := request.Journal.Confirm(ctx, expectedRevision, report.RemoteVersion)
	if err != nil {
		return "", errors.Join(ErrRecoveryRequired, journalError(err))
	}
	return confirmed.Revision, nil
}

func (client *Client) openSnapshot(ctx context.Context, passphrase, sealed []byte) (Baseline, error) {
	plain, err := client.cipher.Open(ctx, passphrase, sealed)
	if err != nil {
		return Baseline{}, err
	}
	defer clear(plain.Data)
	snapshot, err := client.codec.Decode(plain.Data)
	if err != nil {
		return Baseline{}, ErrInvalidSnapshot
	}
	return Baseline{Generation: plain.Generation, Snapshot: snapshot}, nil
}
