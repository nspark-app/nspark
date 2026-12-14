package syncflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

var ErrInvalidCheckpoint = errors.New("syncflow: invalid applied checkpoint")

// CheckpointCodec 完整校验本机应用元数据及其与同步候选的关联；不能只做 JSON 语法检查。
// 元数据只留本机、不上传，可包含安装观测等信息；实现不能访问文件、网络或 UI。
// 与 Codec 一样，不得修改传入的快照或字节。
type CheckpointCodec interface {
	Codec
	ValidateCheckpoint(syncmerge.Snapshot, []byte) error
}

// AppliedJournal 固定一个 profile，整份发布基线和本机应用检查点，不把两者分文件提交。
type AppliedJournal interface {
	Journal
	Profile() string
	CompleteWithCheckpoint(context.Context, string, []byte) (syncjournal.State, error)
}

type AppliedRequest struct {
	Enabled bool
	Journal AppliedJournal
}

// AppliedState 是一次认证读取的已应用状态，不含待恢复候选。返回值归调用方独占。
// Checkpoint 可能包含私密元数据，不记日志；用后由调用方清理，不是可上传的载荷。
type AppliedState struct {
	JournalRevision string
	Baseline        *Baseline
	Checkpoint      []byte
}

type CompleteAppliedRequest struct {
	Enabled          bool
	Journal          AppliedJournal
	ExpectedRevision string
	Checkpoint       []byte
}

// ReadApplied 在捕获本机配置前认证读取共同基线和配套检查点；不访问网络或推进状态。
// 已有恢复记录、缺失检查点或认证失败时拒绝，不重建空基线。准备时须携带返回的修订号。
func (client *Client) ReadApplied(ctx context.Context, passphrase []byte, request AppliedRequest) (AppliedState, error) {
	if err := ctx.Err(); err != nil {
		return AppliedState{}, err
	}
	if !request.Enabled {
		return AppliedState{}, ErrDisabled
	}
	if client == nil || client.cipher == nil || request.Journal == nil {
		return AppliedState{}, ErrInvalidConfig
	}
	if _, ok := client.codec.(CheckpointCodec); !ok {
		return AppliedState{}, ErrInvalidConfig
	}
	state, err := request.Journal.Load(ctx)
	if err != nil {
		return AppliedState{}, journalError(err)
	}
	if state.Pending != nil {
		return AppliedState{}, ErrRecoveryRequired
	}
	applied, err := client.openAppliedState(ctx, passphrase, request.Journal.Profile(), state)
	if err != nil {
		return AppliedState{}, err
	}
	if err := checkJournalRevision(ctx, request.Journal, state.Revision); err != nil {
		clear(applied.Checkpoint)
		return AppliedState{}, err
	}
	return applied, nil
}

// CompleteApplied 仅在宿主确认本地配置和系统资源已应用、持久化后调用，不代替应用动作。
// 将检查点与 profile、完整候选密文绑定后加密，再以本地 CAS 同文件发布基线和检查点。
// 失败保留恢复路径；最终文件替换报错可能已经生效，必须重读核对而非盲目重试。
func (client *Client) CompleteApplied(
	ctx context.Context,
	passphrase []byte,
	request CompleteAppliedRequest,
) (AppliedState, error) {
	if err := ctx.Err(); err != nil {
		return AppliedState{}, err
	}
	if !request.Enabled {
		return AppliedState{}, ErrDisabled
	}
	if client == nil || client.cipher == nil || request.Journal == nil {
		return AppliedState{}, ErrInvalidConfig
	}
	codec, ok := client.codec.(CheckpointCodec)
	if !ok {
		return AppliedState{}, ErrInvalidConfig
	}
	if len(request.Checkpoint) == 0 || len(request.Checkpoint) > syncproto.MaxPlaintextBytes {
		return AppliedState{}, ErrInvalidCheckpoint
	}
	state, err := request.Journal.Load(ctx)
	if err != nil {
		return AppliedState{}, journalError(err)
	}
	if state.Revision != request.ExpectedRevision {
		return AppliedState{}, syncjournal.ErrConflict
	}
	if state.Pending == nil || state.Pending.ConfirmedVersion == "" {
		return AppliedState{}, syncjournal.ErrNotConfirmed
	}
	previous, err := client.openAppliedState(ctx, passphrase, request.Journal.Profile(), state)
	if err != nil {
		return AppliedState{}, err
	}
	clear(previous.Checkpoint)
	candidate, err := client.openSnapshot(ctx, passphrase, state.Pending.Candidate)
	if err != nil {
		return AppliedState{}, err
	}
	before, err := client.openSnapshot(ctx, passphrase, state.Pending.Before)
	if err != nil {
		return AppliedState{}, err
	}
	if before.Generation != candidate.Generation ||
		previous.Baseline != nil && previous.Baseline.Generation != candidate.Generation {
		return AppliedState{}, ErrGenerationChanged
	}
	if err := codec.ValidateCheckpoint(candidate.Snapshot.Clone(), request.Checkpoint); err != nil {
		return AppliedState{}, ErrInvalidCheckpoint
	}
	sealed, err := client.sealCheckpoint(ctx, passphrase, request.Journal.Profile(), candidate.Generation, state.Pending.Candidate, request.Checkpoint)
	if err != nil {
		return AppliedState{}, err
	}
	defer clear(sealed)
	completed, err := request.Journal.CompleteWithCheckpoint(ctx, state.Revision, sealed)
	if err != nil {
		// 替换报错后只核对本次生成的完整配对，不再执行写入或重复应用配置。
		verify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		actual, loadErr := request.Journal.Load(verify)
		if loadErr != nil || actual.Pending != nil || actual.Revision == "" || actual.Revision == state.Revision ||
			!bytes.Equal(actual.Baseline, state.Pending.Candidate) || !bytes.Equal(actual.Checkpoint, sealed) {
			return AppliedState{}, errors.Join(ErrRecoveryRequired, journalError(err))
		}
		completed = actual
	}
	return AppliedState{
		JournalRevision: completed.Revision, Baseline: &candidate, Checkpoint: jsontext.Value(request.Checkpoint).Clone(),
	}, nil
}

// 检查点绑定完整的基线密文，换口令后即使快照未变也要重算摘要。
func (client *Client) sealCheckpoint(
	ctx context.Context, passphrase []byte, profile, generation string, baseline, checkpoint []byte,
) ([]byte, error) {
	digest, err := checkpointBaselineDigest(baseline)
	if err != nil {
		return nil, err
	}
	data, err := encodeAppliedDocument(profile, digest, checkpoint)
	defer clear(data)
	if err != nil {
		return nil, err
	}
	return client.cipher.Seal(ctx, passphrase, syncproto.Plaintext{Generation: generation, Data: data})
}

func (client *Client) openAppliedState(
	ctx context.Context,
	passphrase []byte,
	profile string,
	state syncjournal.State,
) (AppliedState, error) {
	codec, ok := client.codec.(CheckpointCodec)
	if !ok {
		return AppliedState{}, ErrInvalidConfig
	}
	result := AppliedState{JournalRevision: state.Revision}
	if len(state.Baseline) == 0 {
		if len(state.Checkpoint) != 0 {
			return AppliedState{}, ErrInvalidCheckpoint
		}
		return result, nil
	}
	baseline, err := client.openSnapshot(ctx, passphrase, state.Baseline)
	if err != nil {
		return AppliedState{}, err
	}
	if len(state.Checkpoint) == 0 {
		return AppliedState{}, ErrInvalidCheckpoint
	}
	plain, err := client.cipher.Open(ctx, passphrase, state.Checkpoint)
	if err != nil {
		return AppliedState{}, err
	}
	defer clear(plain.Data)
	if plain.Generation != baseline.Generation {
		return AppliedState{}, ErrGenerationChanged
	}
	document, err := decodeAppliedDocument(plain.Data)
	if err != nil {
		return AppliedState{}, err
	}
	defer clear(document.Data)
	digest, err := checkpointBaselineDigest(state.Baseline)
	if err != nil || document.Profile != profile || document.Baseline != digest {
		return AppliedState{}, ErrInvalidCheckpoint
	}
	if err := codec.ValidateCheckpoint(baseline.Snapshot.Clone(), document.Data); err != nil {
		return AppliedState{}, ErrInvalidCheckpoint
	}
	result.Baseline, result.Checkpoint = &baseline, document.Data.Clone()
	return result, nil
}

func checkJournalRevision(ctx context.Context, journal Journal, revision string) error {
	current, err := journal.Load(ctx)
	if err != nil {
		return journalError(err)
	}
	if current.Revision != revision {
		return syncjournal.ErrConflict
	}
	return ctx.Err()
}

type appliedDocument struct {
	Format   string         `json:"format"`
	Version  uint32         `json:"version"`
	Profile  string         `json:"profile"`
	Baseline string         `json:"baseline"`
	Data     jsontext.Value `json:"data"`
}

var appliedSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object", Required: []string{"format", "version", "profile", "baseline", "data"},
		Properties: map[string]*jsonschema.Schema{
			"format":   {Const: jsonschema.Ptr(any("nspark.sync.applied"))},
			"version":  {Const: jsonschema.Ptr(any(1.0))},
			"profile":  {Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64), Pattern: `^[a-z2-7]+$`},
			"baseline": {Type: "string", Pattern: `^[a-f0-9]{64}$`},
			"data":     {Type: "object"},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

// CheckCheckpointSize 在远端提交前核对本机完整检查点的编码上限。
// 候选密文尚未生成，用等长的十六进制摘要占位，不生成或发布任何基线。
func CheckCheckpointSize(profile string, checkpoint []byte) error {
	data, err := encodeAppliedDocument(profile, strings.Repeat("0", sha256.Size*2), checkpoint)
	clear(data)
	return err
}

func encodeAppliedDocument(profile, digest string, checkpoint []byte) ([]byte, error) {
	if len(checkpoint) == 0 || len(checkpoint) > syncproto.MaxPlaintextBytes {
		return nil, ErrInvalidCheckpoint
	}
	data, err := json.Marshal(appliedDocument{
		Format: "nspark.sync.applied", Version: 1, Profile: profile,
		Baseline: digest, Data: checkpoint,
	})
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	validated, err := decodeAppliedDocument(data)
	clear(validated.Data)
	if err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

func decodeAppliedDocument(data []byte) (appliedDocument, error) {
	if len(data) == 0 || len(data) > syncproto.MaxPlaintextBytes {
		return appliedDocument{}, ErrInvalidCheckpoint
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return appliedDocument{}, ErrInvalidCheckpoint
	}
	schema, err := appliedSchema()
	if err != nil || schema.Validate(raw) != nil {
		return appliedDocument{}, ErrInvalidCheckpoint
	}
	var document appliedDocument
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		return appliedDocument{}, ErrInvalidCheckpoint
	}
	return document, nil
}

func checkpointBaselineDigest(sealed []byte) (string, error) {
	envelope, err := syncproto.Decode(sealed)
	if err != nil {
		return "", ErrInvalidCheckpoint
	}
	canonical, err := syncproto.Encode(envelope)
	if err != nil {
		return "", ErrInvalidCheckpoint
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}
