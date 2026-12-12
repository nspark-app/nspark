// Package syncjournal 保存同步提交前的密文恢复记录与已应用基线。
//
// 本包不解密、不传输或应用配置。外壳校验不能证明密文经过认证；调用方恢复时
// 必须验证口令、领域载荷及同步目标，不得把本地文件元数据当成远端提交凭证。
package syncjournal

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncproto"
)

const (
	stateFilename = "state.json"
	lockFilename  = "owner.lock"
	maxStateBytes = 4*syncproto.MaxSealedBytes + 16<<10
	format        = "nspark.sync.local"
)

var (
	ErrInvalidState        = errors.New("syncjournal: invalid state")
	ErrInvalidRoot         = errors.New("syncjournal: invalid root")
	ErrClosed              = errors.New("syncjournal: closed")
	ErrLocked              = errors.New("syncjournal: already open")
	ErrConflict            = errors.New("syncjournal: state revision changed")
	ErrPending             = errors.New("syncjournal: recovery is pending")
	ErrNotConfirmed        = errors.New("syncjournal: remote write not confirmed")
	ErrCheckpointRequired  = errors.New("syncjournal: paired application checkpoint required")
	ErrIO                  = errors.New("syncjournal: storage operation failed")
	ErrUnsupportedPlatform = errors.New("syncjournal: unsupported platform")
)

// Pending 保存提交前本地快照及将要上传的完整密文，禁止放入明文快照或口令。
// ConfirmedVersion 仅用于本地记录；恢复时仍须重读远端验证，不是签名证明。
type Pending struct {
	Before           jsontext.Value `json:"before"`
	Candidate        jsontext.Value `json:"candidate"`
	ExpectedVersion  string         `json:"expectedVersion"`
	RequireAbsent    bool           `json:"requireAbsent"`
	ConfirmedVersion string         `json:"confirmedVersion"`
}

// State 的 Revision 是本地并发比较标识；空值只表示尚未建立记录。
// Baseline 只有在本地应用及保存成功、调用 Complete 或 CompleteWithCheckpoint 后才更新。
// Checkpoint 是与 Baseline 配套的本机应用元数据密文，不上传；领域关联由上层认证。
type State struct {
	Revision   string         `json:"revision"`
	Baseline   jsontext.Value `json:"baseline"`
	Checkpoint jsontext.Value `json:"checkpoint,omitzero"`
	Pending    *Pending       `json:"pending"`
}

func (state State) Clone() State {
	state.Baseline = state.Baseline.Clone()
	state.Checkpoint = state.Checkpoint.Clone()
	if state.Pending != nil {
		copy := *state.Pending
		copy.Before = copy.Before.Clone()
		copy.Candidate = copy.Candidate.Clone()
		state.Pending = &copy
	}
	return state
}

type document struct {
	Format  string `json:"format"`
	Version uint32 `json:"version"`
	Profile string `json:"profile"`
	State   State  `json:"state"`
}

var stateSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	falseSchema := func() *jsonschema.Schema { return &jsonschema.Schema{Not: &jsonschema.Schema{}} }
	identifier := func() *jsonschema.Schema {
		return &jsonschema.Schema{
			Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64), Pattern: `^[A-Z2-7]+$`,
		}
	}
	version := func() *jsonschema.Schema {
		return &jsonschema.Schema{Type: "string", MaxLength: jsonschema.Ptr(1024), Pattern: `^[\x21-\x7e]*$`}
	}
	profile := identifier()
	profile.Pattern = `^[a-z2-7]+$`
	pending := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"before": {Type: "object"}, "candidate": {Type: "object"}, "expectedVersion": version(),
			"requireAbsent": {Type: "boolean"}, "confirmedVersion": version(),
		},
		Required:             []string{"before", "candidate", "expectedVersion", "requireAbsent", "confirmedVersion"},
		AdditionalProperties: falseSchema(),
		OneOf: []*jsonschema.Schema{
			{Properties: map[string]*jsonschema.Schema{
				"requireAbsent": {Const: jsonschema.Ptr(any(true))}, "expectedVersion": {MaxLength: jsonschema.Ptr(0)},
			}},
			{Properties: map[string]*jsonschema.Schema{
				"requireAbsent": {Const: jsonschema.Ptr(any(false))}, "expectedVersion": {MinLength: jsonschema.Ptr(1)},
			}},
		},
	}
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"format": {Const: jsonschema.Ptr(any(format))}, "version": {Const: jsonschema.Ptr(any(1.0))}, "profile": profile,
			"state": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"revision": identifier(), "baseline": {Types: []string{"object", "null"}},
					"checkpoint": {Type: "object"},
					"pending": {
						AnyOf: []*jsonschema.Schema{{Type: "null"}, pending},
					},
				},
				Required: []string{"revision", "baseline", "pending"}, AdditionalProperties: falseSchema(),
			},
		},
		Required: []string{"format", "version", "profile", "state"}, AdditionalProperties: falseSchema(),
	}).Resolve(nil)
})

func encodeState(profile string, state State) ([]byte, error) {
	data, err := json.Marshal(document{Format: format, Version: 1, Profile: profile, State: state})
	if err != nil {
		return nil, ErrInvalidState
	}
	if _, err := decodeState(profile, data); err != nil {
		return nil, err
	}
	return data, nil
}

func decodeState(profile string, data []byte) (State, error) {
	if len(data) == 0 || len(data) > maxStateBytes {
		return State{}, ErrInvalidState
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return State{}, ErrInvalidState
	}
	schema, err := stateSchema()
	if err != nil || schema.Validate(raw) != nil {
		return State{}, ErrInvalidState
	}
	var decoded document
	if err := json.Unmarshal(data, &decoded, json.RejectUnknownMembers(true)); err != nil || decoded.Profile != profile {
		return State{}, ErrInvalidState
	}
	state := decoded.State
	if string(state.Baseline) == "null" {
		state.Baseline = nil
	}
	if len(state.Checkpoint) != 0 && len(state.Baseline) == 0 {
		return State{}, ErrInvalidState
	}
	var reference syncproto.Envelope
	for _, value := range []jsontext.Value{
		state.Baseline, state.Checkpoint, pendingBefore(state.Pending), pendingCandidate(state.Pending),
	} {
		if value == nil {
			continue
		}
		if len(value) > syncproto.MaxSealedBytes {
			return State{}, ErrInvalidState
		}
		envelope, err := syncproto.Decode(value)
		if err != nil {
			return State{}, ErrInvalidState
		}
		if reference.Generation != "" && (reference.Generation != envelope.Generation || reference.SchemaVersion != envelope.SchemaVersion) {
			return State{}, ErrInvalidState
		}
		reference = envelope
	}
	return state, nil
}

func pendingBefore(pending *Pending) jsontext.Value {
	if pending == nil {
		return nil
	}
	return pending.Before
}

func pendingCandidate(pending *Pending) jsontext.Value {
	if pending == nil {
		return nil
	}
	return pending.Candidate
}
