// Package syncflow 组合载荷校验、认证加密、三方合并与远端条件写入。
//
// 本包不修改本地配置，不保存口令，不创建后台任务。调用方必须以用户
// 显式启用的配置启动流程，并负责本地变更锁及提交后的应用；PrepareRecorded
// 另将密文恢复记录绑定到计划，保证保存成功后才尝试远端写入。
// 只有宿主确认本地应用完成后的 CompleteApplied 才发布基线与配套检查点。
package syncflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

var (
	ErrDisabled          = errors.New("syncflow: sync is disabled")
	ErrInvalidConfig     = errors.New("syncflow: invalid configuration")
	ErrInvalidSnapshot   = errors.New("syncflow: invalid snapshot")
	ErrInvalidBaseline   = errors.New("syncflow: invalid baseline")
	ErrRemoteMissing     = errors.New("syncflow: established remote object is missing")
	ErrGenerationChanged = errors.New("syncflow: remote generation changed")
	ErrRemote            = errors.New("syncflow: remote operation failed")
	ErrUnresolved        = errors.New("syncflow: unresolved conflicts")
	ErrInvalidResolution = errors.New("syncflow: invalid conflict resolution")
	ErrBusy              = errors.New("syncflow: plan is busy")
	ErrConsumed          = errors.New("syncflow: plan has been consumed")
	ErrCommitUncertain   = errors.New("syncflow: write outcome requires remote reread")
	ErrRotationUncertain = errors.New("syncflow: passphrase rotation requires verification")
	ErrSamePassphrase    = errors.New("syncflow: passphrases are identical")
)

// Remote 的两个现有实现为 syncremote.WebDAV 和 syncremote.GitHubFile。
// Write 必须尊重版本或不存在条件；错误不能被解释为远端一定没有改变。
// Read 返回独立字节；Write 不能在返回后继续引用调用方的输入缓冲。
type Remote interface {
	Read(context.Context) (syncremote.Object, error)
	Write(context.Context, []byte, syncremote.WriteOptions) (syncremote.Object, error)
}

// RekeyJournal 是支持本机已应用状态原子换钥的恢复日志。
// 轮换流程先认证旧状态，再由日志以 CAS 方式替换基线和检查点。
type RekeyJournal interface {
	AppliedJournal
	RekeyApplied(context.Context, string, []byte, []byte) (syncjournal.State, error)
}

// Codec 必须来自宿主的本地域模型，完整校验所有字段并拒绝未知数据。
// 它不能访问网络、文件或 UI，也不能修改传入的快照或字节。
type Codec interface {
	Version() uint32
	Encode(syncmerge.Snapshot) ([]byte, error)
	Decode([]byte) (syncmerge.Snapshot, error)
}

type Client struct {
	remote Remote
	codec  Codec
	cipher *syncproto.Cipher
}

// Baseline 是最后一次在本地完整应用并持久化的共同基线，不能用当前远端替代。
type Baseline struct {
	Generation string
	Snapshot   syncmerge.Snapshot
}

type Request struct {
	Enabled  bool
	Local    syncmerge.Snapshot
	Baseline *Baseline
}

// Preview 的冲突内容可能包含秘密，UI 须按领域字段脱敏，不得直接写日志。
type Preview struct {
	Generation string
	AutoMerged syncmerge.Snapshot
	Conflicts  []syncmerge.Conflict
}

// CommitResult 只证明条件写入获得确认，不证明本地应用、持久化或整个同步成功。
type CommitResult struct {
	Generation    string
	RemoteVersion string
	Snapshot      syncmerge.Snapshot
	// RecoveryRevision 只在远端确认成功记入恢复日志后返回，供本地应用完成时作 CAS。
	RecoveryRevision string
}

// RotationResult 记录一次远端密文轮换的已确认结果。
// 轮换只改变加密外壳，不改变同步代次和领域载荷。
type RotationResult struct {
	Generation    string
	RemoteVersion string
}

// Plan 冻结读到的远端版本和三方输入。它不保留口令，最多尝试一次远端写入。
type Plan struct {
	mu         sync.Mutex
	client     *Client
	generation string
	condition  syncremote.WriteOptions
	merged     syncmerge.MergeResult
	unlock     []byte
	recorded   *recordedPlan
	busy       bool
	consumed   bool
}

func New(remote Remote, codec Codec) (*Client, error) {
	if remote == nil || codec == nil || codec.Version() == 0 {
		return nil, ErrInvalidConfig
	}
	cipher, err := syncproto.NewCipher(codec.Version())
	if err != nil {
		return nil, ErrInvalidConfig
	}
	return &Client{remote: remote, codec: codec, cipher: cipher}, nil
}

// Rotate 在远端条件写入中轮换同步口令，不修改本地配置、基线或恢复日志。
// 旧口令认证失败、领域载荷无效或远端版本变化时不会写入；网络写入结果不确定时
// 返回 ErrCommitUncertain，调用方必须重新读取远端核对，不能盲目覆盖重试。
func (client *Client) Rotate(
	ctx context.Context,
	currentPassphrase, nextPassphrase []byte,
) (RotationResult, error) {
	if err := client.validateRotation(ctx, currentPassphrase, nextPassphrase); err != nil {
		return RotationResult{}, err
	}
	return client.rotateRemote(ctx, currentPassphrase, nextPassphrase, nil, AppliedState{})
}

func (client *Client) validateRotation(ctx context.Context, current, next []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if client == nil || client.cipher == nil || client.remote == nil || client.codec == nil {
		return ErrInvalidConfig
	}
	if bytes.Equal(current, next) {
		return ErrSamePassphrase
	}
	if err := syncproto.ValidatePassphrase(current); err != nil {
		return err
	}
	return syncproto.ValidatePassphrase(next)
}

func (client *Client) rotateRemote(
	ctx context.Context, currentPassphrase, nextPassphrase []byte, journal Journal, applied AppliedState,
) (RotationResult, error) {
	object, err := client.remote.Read(ctx)
	defer clear(object.Data)
	if errors.Is(err, syncremote.ErrNotFound) {
		return RotationResult{}, ErrRemoteMissing
	}
	if err != nil {
		return RotationResult{}, remoteError(err)
	}
	if object.Version == "" || len(object.Data) == 0 || len(object.Data) > syncproto.MaxSealedBytes {
		return RotationResult{}, ErrRemote
	}
	plain, err := client.cipher.Open(ctx, currentPassphrase, object.Data)
	// 仅当旧口令已认证本机配对时，允许用新口令核对其他设备或上次中断的换钥。
	alreadyRotated := applied.Baseline != nil && errors.Is(err, syncproto.ErrAuthentication)
	if alreadyRotated {
		plain, err = client.cipher.Open(ctx, nextPassphrase, object.Data)
	}
	if err != nil {
		return RotationResult{}, err
	}
	defer clear(plain.Data)
	if applied.Baseline != nil && plain.Generation != applied.Baseline.Generation {
		return RotationResult{}, ErrGenerationChanged
	}
	if _, err := client.codec.Decode(plain.Data); err != nil {
		return RotationResult{}, ErrInvalidSnapshot
	}
	if alreadyRotated {
		return RotationResult{Generation: plain.Generation, RemoteVersion: object.Version}, ctx.Err()
	}
	sealed, err := client.cipher.Seal(ctx, nextPassphrase, plain)
	if err != nil {
		return RotationResult{}, err
	}
	defer clear(sealed)
	if journal != nil {
		if err := checkJournalRevision(ctx, journal, applied.JournalRevision); err != nil {
			return RotationResult{}, err
		}
	}
	written, err := client.remote.Write(ctx, sealed, syncremote.WriteOptions{ExpectedVersion: object.Version})
	if err != nil {
		if errors.Is(err, syncremote.ErrConflict) || errors.Is(err, syncremote.ErrInvalidRequest) ||
			errors.Is(err, syncremote.ErrUnauthorized) || errors.Is(err, syncremote.ErrNotFound) {
			return RotationResult{}, remoteError(err)
		}
		return RotationResult{}, errors.Join(ErrCommitUncertain, remoteError(err))
	}
	if written.Version == "" {
		return RotationResult{}, ErrCommitUncertain
	}
	return RotationResult{Generation: plain.Generation, RemoteVersion: written.Version}, nil
}

// RotateRecorded 先准备本机配对密文，再按版本更新远端，最后以本机修订号发布配对。
// 两处写入相互独立。中断后可用相同的旧、新口令重试，只补齐尚未更换的本机配对。
func (client *Client) RotateRecorded(
	ctx context.Context,
	currentPassphrase, nextPassphrase []byte,
	journal RekeyJournal,
) (RotationResult, error) {
	if err := client.validateRotation(ctx, currentPassphrase, nextPassphrase); err != nil {
		return RotationResult{}, err
	}
	if journal == nil {
		return RotationResult{}, ErrInvalidConfig
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return RotationResult{}, journalError(err)
	}
	if state.Pending != nil {
		return RotationResult{}, ErrRecoveryRequired
	}
	applied, err := client.openAppliedState(ctx, currentPassphrase, journal.Profile(), state)
	if err != nil {
		return RotationResult{}, err
	}
	defer clear(applied.Checkpoint)
	var baseline, checkpoint []byte
	if applied.Baseline != nil {
		data, err := client.codec.Encode(applied.Baseline.Snapshot)
		if err != nil {
			clear(data)
			return RotationResult{}, ErrInvalidBaseline
		}
		generation := applied.Baseline.Generation
		baseline, err = client.cipher.Seal(ctx, nextPassphrase, syncproto.Plaintext{Generation: generation, Data: data})
		clear(data)
		if err != nil {
			return RotationResult{}, err
		}
		defer clear(baseline)
		checkpoint, err = client.sealCheckpoint(ctx, nextPassphrase, journal.Profile(), generation, baseline, applied.Checkpoint)
		if err != nil {
			return RotationResult{}, err
		}
		defer clear(checkpoint)
	}
	result, err := client.rotateRemote(ctx, currentPassphrase, nextPassphrase, journal, applied)
	if errors.Is(err, ErrCommitUncertain) {
		return RotationResult{}, errors.Join(ErrRotationUncertain, err)
	}
	if err != nil {
		return RotationResult{}, err
	}
	if applied.Baseline == nil {
		return result, nil
	}

	// 远端已确认后即使页面退出也尝试完成本机写入。替换报错可能已生效，重读两份密文核对。
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := journal.RekeyApplied(finish, state.Revision, baseline, checkpoint); err != nil {
		actual, loadErr := journal.Load(finish)
		if loadErr != nil || actual.Pending != nil || !bytes.Equal(actual.Baseline, baseline) || !bytes.Equal(actual.Checkpoint, checkpoint) {
			return RotationResult{}, errors.Join(ErrRotationUncertain, journalError(err))
		}
	}
	return result, nil
}

// Prepare 只读取远端；未启用或本地快照不合法时不会访问远端。
// 无基线时按两端新记录合并，已有基线时拒绝远端消失或代次变化，避免隐式重置。
func (client *Client) Prepare(ctx context.Context, passphrase []byte, request Request) (*Plan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !request.Enabled {
		return nil, ErrDisabled
	}
	if client == nil || client.cipher == nil {
		return nil, ErrInvalidConfig
	}
	local, err := client.copySnapshot(request.Local)
	if err != nil {
		return nil, err
	}
	base := syncmerge.Snapshot{}
	generation := ""
	if request.Baseline != nil {
		if err := validateGeneration(request.Baseline.Generation); err != nil {
			return nil, err
		}
		generation = request.Baseline.Generation
		base, err = client.copySnapshot(request.Baseline.Snapshot)
		if err != nil {
			return nil, ErrInvalidBaseline
		}
	}
	object, err := client.remote.Read(ctx)
	remote := syncmerge.Snapshot{}
	condition := syncremote.WriteOptions{}
	var unlock []byte
	keepUnlock := false
	defer func() {
		if !keepUnlock {
			clear(unlock)
		}
	}()
	switch {
	case errors.Is(err, syncremote.ErrNotFound):
		if request.Baseline != nil {
			return nil, ErrRemoteMissing
		}
		generation = rand.Text()
		condition.RequireAbsent = true
		unlock, err = client.cipher.Seal(ctx, passphrase, syncproto.Plaintext{
			Generation: generation, Data: []byte("nspark.syncflow.unlock.v1"),
		})
		if err != nil {
			return nil, err
		}
	case err != nil:
		return nil, remoteError(err)
	default:
		if object.Version == "" {
			return nil, ErrRemote
		}
		if len(object.Data) == 0 || len(object.Data) > syncproto.MaxSealedBytes {
			clear(object.Data)
			return nil, ErrRemote
		}
		plain, err := client.cipher.Open(ctx, passphrase, object.Data)
		if err != nil {
			clear(object.Data)
			return nil, err
		}
		defer clear(plain.Data)
		unlock = object.Data
		if generation != "" && generation != plain.Generation {
			return nil, ErrGenerationChanged
		}
		generation = plain.Generation
		remote, err = client.codec.Decode(plain.Data)
		if err != nil {
			return nil, ErrInvalidSnapshot
		}
		condition.ExpectedVersion = object.Version
	}
	merged, err := syncmerge.Merge(base, local, remote)
	if err != nil {
		if errors.Is(err, syncmerge.ErrMissingTombstone) {
			return nil, syncmerge.ErrMissingTombstone
		}
		return nil, ErrInvalidSnapshot
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keepUnlock = true
	return &Plan{client: client, generation: generation, condition: condition, merged: merged, unlock: unlock}, nil
}

// Preview 返回独立副本；修改预览不会改变将要提交的数据或跳过冲突决议。
func (plan *Plan) Preview() (Preview, error) {
	if plan == nil {
		return Preview{}, ErrConsumed
	}
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if plan.consumed || plan.client == nil {
		return Preview{}, ErrConsumed
	}
	conflicts := make([]syncmerge.Conflict, len(plan.merged.Conflicts))
	for index, conflict := range plan.merged.Conflicts {
		conflicts[index] = conflict.Clone()
	}
	return Preview{
		Generation: plan.generation, AutoMerged: plan.merged.AutoMerged.Clone(), Conflicts: conflicts,
	}, nil
}

// Resolve 校验并生成一次用户决议后的候选快照，不提交远端、不消费计划。
// 宿主可在提交前检查本地应用能力，避免把无法落地的插件意图写入恢复日志。
func (plan *Plan) Resolve(choices map[syncmerge.ConflictKey]syncmerge.ResolutionChoice) (syncmerge.Snapshot, error) {
	if plan == nil {
		return nil, ErrConsumed
	}
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if plan.consumed || plan.client == nil {
		return nil, ErrConsumed
	}
	resolved, err := plan.merged.Resolve(choices)
	if err != nil {
		if errors.Is(err, syncmerge.ErrUnresolvedConflict) {
			return nil, ErrUnresolved
		}
		return nil, ErrInvalidResolution
	}
	return resolved, nil
}

// Commit 要求完整决议，重新校验合并结果，再加密并按冻结版本条件写入。
// 一旦尝试写入，成功、失败或取消都会消耗计划；失败必须重新读取远端，不能
// 原样重试或去掉条件覆盖。成功后的晚到取消不丢弃已确认的写入结果。
// 记录型计划从尝试 Stage 起消费；若远端已确认但本地 Confirm 失败，返回非空
// 结果及 ErrRecoveryRequired，调用方必须检查错误，不能据结果直接推进基线。
func (plan *Plan) Commit(
	ctx context.Context,
	passphrase []byte,
	choices map[syncmerge.ConflictKey]syncmerge.ResolutionChoice,
) (CommitResult, error) {
	if err := plan.begin(); err != nil {
		return CommitResult{}, err
	}
	consumed := false
	defer func() {
		plan.mu.Lock()
		plan.busy = false
		if consumed {
			plan.consumed = true
			clear(plan.unlock)
			plan.unlock = nil
			plan.merged = syncmerge.MergeResult{}
			plan.clearRecorded()
		}
		plan.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}
	resolved, err := plan.merged.Resolve(choices)
	if err != nil {
		if errors.Is(err, syncmerge.ErrUnresolvedConflict) {
			return CommitResult{}, ErrUnresolved
		}
		return CommitResult{}, ErrInvalidResolution
	}
	// 重新解锁冻结密文，绑定准备时的口令而不保留口令或快速密码验证值。
	// Commit 不能被误用为隐式口令轮换，否则其他设备会突然无法解密。
	unlocked, err := plan.client.cipher.Open(ctx, passphrase, plan.unlock)
	clear(unlocked.Data)
	if err != nil {
		return CommitResult{}, err
	}
	plain, err := plan.client.codec.Encode(resolved)
	defer clear(plain)
	if err != nil {
		return CommitResult{}, ErrInvalidSnapshot
	}
	sealed, err := plan.client.cipher.Seal(ctx, passphrase, syncproto.Plaintext{
		Generation: plan.generation, Data: plain,
	})
	if err != nil {
		return CommitResult{}, err
	}
	defer clear(sealed)
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}
	revision := ""
	if plan.recorded != nil {
		// 即使复查确认候选未保存，也必须重新预览，不能复用旧计划。
		consumed = true
		revision, err = plan.stage(ctx, sealed)
		if err != nil {
			return CommitResult{}, err
		}
		if err := ctx.Err(); err != nil {
			return CommitResult{}, errors.Join(ErrRecoveryRequired, err)
		}
	}
	consumed = true
	object, err := plan.client.remote.Write(ctx, sealed, plan.condition)
	if err != nil {
		return CommitResult{}, plan.writeError(remoteError(err))
	}
	if object.Version == "" {
		return CommitResult{}, plan.writeError(ErrRemote)
	}
	result := CommitResult{Generation: plan.generation, RemoteVersion: object.Version, Snapshot: resolved}
	if plan.recorded != nil {
		result.RecoveryRevision, err = plan.confirm(ctx, revision, object.Version)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

// Discard 释放不再使用的快照引用；进行中的操作须先由调用方取消并等待其返回。
// Go 对象的释放不等于秘密内存已被可靠擦除。
func (plan *Plan) Discard() error {
	if plan == nil {
		return nil
	}
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if plan.busy {
		return ErrBusy
	}
	plan.consumed = true
	plan.merged = syncmerge.MergeResult{}
	clear(plan.unlock)
	plan.unlock = nil
	plan.clearRecorded()
	plan.client = nil
	return nil
}

func (plan *Plan) begin() error {
	if plan == nil {
		return ErrConsumed
	}
	plan.mu.Lock()
	defer plan.mu.Unlock()
	if plan.consumed || plan.client == nil {
		return ErrConsumed
	}
	if plan.busy {
		return ErrBusy
	}
	plan.busy = true
	return nil
}

func (client *Client) copySnapshot(snapshot syncmerge.Snapshot) (syncmerge.Snapshot, error) {
	encoded, err := client.codec.Encode(snapshot)
	defer clear(encoded)
	if err != nil {
		return nil, ErrInvalidSnapshot
	}
	copy, err := client.codec.Decode(encoded)
	if err != nil {
		return nil, ErrInvalidSnapshot
	}
	return copy, nil
}

var generationSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(256), Pattern: `^[A-Za-z0-9._:-]+$`,
	}).Resolve(nil)
})

func validateGeneration(generation string) error {
	schema, err := generationSchema()
	if err != nil || schema.Validate(generation) != nil {
		return ErrInvalidBaseline
	}
	return nil
}

func remoteError(err error) error {
	if err == nil {
		return nil
	}
	var statusError *syncremote.HTTPStatusError
	if errors.As(err, &statusError) {
		return statusError
	}
	for _, category := range []error{
		context.Canceled, context.DeadlineExceeded, syncremote.ErrUnauthorized, syncremote.ErrRateLimited,
		syncremote.ErrConflict,
		syncremote.ErrNotFound, syncremote.ErrUnavailable, syncremote.ErrInvalidRequest,
		syncremote.ErrResponse, syncremote.ErrTooLarge,
	} {
		if errors.Is(err, category) {
			return category
		}
	}
	return ErrRemote
}
