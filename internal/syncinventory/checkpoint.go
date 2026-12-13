package syncinventory

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

const MaxCheckpointBytes = 2 << 20

var (
	ErrInvalidCheckpoint = errors.New("syncinventory: invalid local checkpoint")
	ErrCheckpointBase    = errors.New("syncinventory: checkpoint does not match applied baseline")
)

// Checkpoint 配对已接受的同步意图与当时实际安装的本机投影，不将二者混为一谈。
// 事务 ID 仅在本机区分同版本重装，永不进入同步载荷；内部快照创建后不可修改。
// 宿主须将检查点与基线持久化关联后才能推进基线；本类型不执行安装、卸载或授权。
type Checkpoint struct {
	intent       syncmerge.Snapshot
	observed     syncmerge.Snapshot
	transactions map[string]string
	dataRevision string
}

// NewCheckpoint 在宿主确认接受意图后捕获完整安装状态。records 读取失败不能传空列表。
// 远端插件尚未安装、版本或启用状态暂未应用时，仍保留意图而不伪造本机安装记录。
func NewCheckpoint(intent syncmerge.Snapshot, records []catalog.Record) (*Checkpoint, error) {
	return NewCheckpointWithDataRevision(intent, records, "")
}

// NewCheckpointWithDataRevision 在插件观测之外记录宿主本地数据仓的已确认 revision。
// revision 为空表示本轮没有可持久化的自定义数据；非空值只作为本地检查点绑定，
// 不进入远端同步载荷。
func NewCheckpointWithDataRevision(
	intent syncmerge.Snapshot,
	records []catalog.Record,
	revision string,
) (*Checkpoint, error) {
	codec, err := inventoryCodec()
	if err != nil || Validate(intent) != nil || !validDataRevision(revision) {
		return nil, ErrInvalidCheckpoint
	}
	encoded, err := codec.Encode(intent)
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	canonicalData := jsontext.Value(encoded)
	if err := canonicalData.Canonicalize(); err != nil {
		return nil, ErrInvalidCheckpoint
	}
	canonical, err := codec.Decode(canonicalData)
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	observed, err := Capture(records, nil)
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	checkpoint := &Checkpoint{
		intent: canonical, observed: observed, transactions: make(map[string]string, len(records)), dataRevision: revision,
	}
	for _, record := range records {
		key := Prefix + record.Manifest.ID
		if _, found := canonical[key]; !found {
			return nil, ErrInvalidCheckpoint
		}
		checkpoint.transactions[key] = record.TransactionID
	}
	return checkpoint, nil
}

// DataRevision 返回检查点绑定的本地自定义数据 revision。
func (checkpoint *Checkpoint) DataRevision() string {
	if checkpoint == nil {
		return ""
	}
	return checkpoint.dataRevision
}

// Capture 只把检查点之后发生的本机安装变化投影到意图，不处理新的远端冲突。
// baseline 必须来自已认证的共同基线；不匹配时拒绝过期检查点，目标身份仍由宿主绑定。
// 新的远端版本仍需交给 syncmerge 三方合并，不得以本方法代替用户冲突决议。
func (checkpoint *Checkpoint) Capture(
	records []catalog.Record,
	baseline syncmerge.Snapshot,
) (syncmerge.Snapshot, error) {
	if err := checkpoint.CheckBaseline(baseline); err != nil {
		return nil, err
	}
	current, err := Capture(records, nil)
	if err != nil {
		return nil, err
	}
	result := checkpoint.intent.Clone()
	for key := range checkpoint.observed {
		if _, installed := current[key]; !installed {
			result[key] = syncmerge.Record{ID: key, Tombstone: true}
		}
	}
	for _, installed := range records {
		key := Prefix + installed.Manifest.ID
		next := current[key]
		previous, observed := checkpoint.observed[key]
		if !observed || checkpoint.transactions[key] != installed.TransactionID {
			result[key] = next.Clone()
			continue
		}
		intended := result[key]
		for field, value := range next.Fields {
			if bytes.Equal(value, previous.Fields[field]) {
				continue
			}
			if intended.Tombstone {
				intended = next.Clone()
				break
			}
			intended.Fields[field] = value.Clone()
		}
		result[key] = intended
	}
	if err := Validate(result); err != nil {
		return nil, err
	}
	return result, nil
}

// CheckBaseline 核对已接受的意图，不把读取失败、缺失或过期检查点当成初始状态。
func (checkpoint *Checkpoint) CheckBaseline(baseline syncmerge.Snapshot) error {
	if checkpoint == nil || checkpoint.intent == nil || checkpoint.observed == nil || checkpoint.transactions == nil {
		return ErrInvalidCheckpoint
	}
	codec, err := inventoryCodec()
	if err != nil || Validate(baseline) != nil {
		return ErrInvalidCheckpoint
	}
	baseData, err := codec.Encode(baseline)
	if err != nil {
		return ErrInvalidCheckpoint
	}
	intentData, err := codec.Encode(checkpoint.intent)
	if err != nil {
		return ErrInvalidCheckpoint
	}
	canonicalBase := jsontext.Value(baseData)
	canonicalIntent := jsontext.Value(intentData)
	if err := canonicalIntent.Canonicalize(); err != nil {
		return ErrInvalidCheckpoint
	}
	if err := canonicalBase.Canonicalize(); err != nil || !bytes.Equal(canonicalBase, canonicalIntent) {
		return ErrCheckpointBase
	}
	return nil
}

type checkpointDocument struct {
	Format       string            `json:"format"`
	Version      uint32            `json:"version"`
	Intent       jsontext.Value    `json:"intent"`
	Observed     jsontext.Value    `json:"observed"`
	Transactions map[string]string `json:"transactions"`
	DataRevision string            `json:"dataRevision,omitempty"`
}

var checkpointSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object", Required: []string{"format", "version", "intent", "observed", "transactions"},
		Properties: map[string]*jsonschema.Schema{
			"format":  {Const: jsonschema.Ptr(any("nspark.sync.inventory.local"))},
			"version": {Const: jsonschema.Ptr(any(1.0))},
			"intent":  {Type: "object"}, "observed": {Type: "object"},
			"dataRevision": {Type: "string", MaxLength: jsonschema.Ptr(64), Pattern: `^[A-Z2-7]+$`},
			"transactions": {
				Type: "object", MaxProperties: jsonschema.Ptr(syncpayload.MaxRecords),
				PatternProperties: map[string]*jsonschema.Schema{
					RecordPattern: {Type: "string", Pattern: `^[A-Z2-7]{26}$`},
				},
				AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
			},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

// EncodeCheckpoint 只生成本机检查点，不是网络载荷；宿主负责受检落盘和目标绑定。
func EncodeCheckpoint(checkpoint *Checkpoint) ([]byte, error) {
	if checkpoint == nil || checkpoint.intent == nil || checkpoint.observed == nil || checkpoint.transactions == nil {
		return nil, ErrInvalidCheckpoint
	}
	codec, err := inventoryCodec()
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	intent, err := codec.Encode(checkpoint.intent)
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	observed, err := codec.Encode(checkpoint.observed)
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	data, err := json.Marshal(checkpointDocument{
		Format: "nspark.sync.inventory.local", Version: 1,
		Intent: intent, Observed: observed, Transactions: checkpoint.transactions, DataRevision: checkpoint.dataRevision,
	}, json.Deterministic(true))
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	if _, err := DecodeCheckpoint(data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeCheckpoint 拒绝未知格式、不完整观测及越界输入；损坏不能解释为首次同步。
func DecodeCheckpoint(data []byte) (*Checkpoint, error) {
	if len(data) == 0 || len(data) > MaxCheckpointBytes {
		return nil, ErrInvalidCheckpoint
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, ErrInvalidCheckpoint
	}
	schema, err := checkpointSchema()
	if err != nil || schema.Validate(raw) != nil {
		return nil, ErrInvalidCheckpoint
	}
	var document checkpointDocument
	if err := json.Unmarshal(data, &document, json.RejectUnknownMembers(true)); err != nil {
		return nil, ErrInvalidCheckpoint
	}
	if err := document.Intent.Canonicalize(); err != nil {
		return nil, ErrInvalidCheckpoint
	}
	if err := document.Observed.Canonicalize(); err != nil {
		return nil, ErrInvalidCheckpoint
	}
	codec, err := inventoryCodec()
	if err != nil {
		return nil, ErrInvalidCheckpoint
	}
	intent, err := codec.Decode(document.Intent)
	if err != nil || Validate(intent) != nil {
		return nil, ErrInvalidCheckpoint
	}
	observed, err := codec.Decode(document.Observed)
	if err != nil || Validate(observed) != nil || len(observed) != len(document.Transactions) {
		return nil, ErrInvalidCheckpoint
	}
	for key, record := range observed {
		_, intended := intent[key]
		_, tracked := document.Transactions[key]
		if record.Tombstone || !intended || !tracked {
			return nil, ErrInvalidCheckpoint
		}
	}
	if !validDataRevision(document.DataRevision) {
		return nil, ErrInvalidCheckpoint
	}
	return &Checkpoint{intent: intent, observed: observed, transactions: document.Transactions, dataRevision: document.DataRevision}, nil
}

var dataRevisionSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "string", MinLength: jsonschema.Ptr(26), MaxLength: jsonschema.Ptr(64), Pattern: `^[A-Z2-7]+$`,
	}).Resolve(nil)
})

func validDataRevision(value string) bool {
	if value == "" {
		return true
	}
	schema, err := dataRevisionSchema()
	return err == nil && schema.Validate(value) == nil
}
