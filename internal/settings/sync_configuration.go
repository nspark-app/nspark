package settings

import (
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

// SyncConfigurationCodec 是偏好与可移植插件清单的候选 schema v2。
// v1 仅偏好的实验载荷不静默升级；本类型不包含自动安装、授权或本地提交动作。
type SyncConfigurationCodec struct {
	payload *syncpayload.Codec
}

var resolveSyncConfigurationCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	schema := syncPreferencesSchema()
	schema.PatternProperties = map[string]*jsonschema.Schema{syncinventory.RecordPattern: syncinventory.RecordSchema()}
	return syncpayload.New(2, schema)
})

func NewSyncConfigurationCodec() (*SyncConfigurationCodec, error) {
	payload, err := resolveSyncConfigurationCodec()
	if err != nil {
		return nil, err
	}
	return &SyncConfigurationCodec{payload: payload}, nil
}

func (codec *SyncConfigurationCodec) Version() uint32 {
	if codec == nil {
		return 0
	}
	return codec.payload.Version()
}

func (codec *SyncConfigurationCodec) Encode(snapshot syncmerge.Snapshot) ([]byte, error) {
	if codec == nil || codec.payload == nil {
		return nil, syncpayload.ErrInvalidSchema
	}
	data, err := codec.payload.Encode(snapshot)
	if err != nil {
		return nil, err
	}
	if err := validateConfiguration(snapshot); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

func (codec *SyncConfigurationCodec) Decode(data []byte) (syncmerge.Snapshot, error) {
	if codec == nil || codec.payload == nil {
		return nil, syncpayload.ErrInvalidSchema
	}
	snapshot, err := codec.payload.Decode(data)
	if err != nil {
		return nil, err
	}
	if err := validateConfiguration(snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// CaptureSyncConfiguration 只捕获已有数据，绝不更新已安装目录或权限。
// records 必须是成功读取的完整本地安装快照，不能把读取失败当成空列表。
// 已有基线时必须携带配套的本机检查点，防止将尚未安装的远端意图误判成卸载。
// 首次同步两者均为 nil；新检查点由宿主在接受意图后与基线关联持久化。
func CaptureSyncConfiguration(
	scope *core.Scope,
	records []catalog.Record,
	baseline syncmerge.Snapshot,
	checkpoint *syncinventory.Checkpoint,
) (syncmerge.Snapshot, error) {
	preferences, captured, err := CaptureSyncConfigurationInput(scope, records, nil)
	if err != nil {
		return nil, err
	}
	return BuildSyncConfigurationSnapshot(preferences, captured, baseline, checkpoint)
}

// CaptureSyncConfigurationInput 在图线程捕获偏好和已安装记录的独立副本。
// 宿主可先读取远端已应用基线，再把这些副本交给后台构建完整同步快照。
func CaptureSyncConfigurationInput(
	scope *core.Scope,
	records []catalog.Record,
	guard *PreferenceGuard,
) (syncmerge.Snapshot, []catalog.Record, error) {
	preferences, err := captureSyncPreferences(scope, guard)
	if err != nil {
		return nil, nil, err
	}
	captured := make([]catalog.Record, len(records))
	for index, record := range records {
		captured[index] = record.Clone()
	}
	return preferences, captured, nil
}

// BuildSyncConfigurationSnapshot 在后台组合图线程已捕获的本地输入和认证基线。
// baseline 不来自当前远端对象；已有基线必须携带配套 checkpoint。
func BuildSyncConfigurationSnapshot(
	preferences syncmerge.Snapshot,
	records []catalog.Record,
	baseline syncmerge.Snapshot,
	checkpoint *syncinventory.Checkpoint,
) (syncmerge.Snapshot, error) {
	codec, err := NewSyncConfigurationCodec()
	if err != nil {
		return nil, err
	}
	if preferences == nil {
		return nil, syncpayload.ErrInvalidPayload
	}
	preferenceCodec, err := NewSyncPreferencesCodec()
	if err != nil {
		return nil, err
	}
	if _, err := preferenceCodec.Values(preferences); err != nil {
		return nil, err
	}
	if baseline != nil {
		data, err := codec.Encode(baseline)
		clear(data)
		if err != nil {
			return nil, err
		}
	}
	var inventory syncmerge.Snapshot
	if baseline == nil {
		if checkpoint != nil {
			return nil, syncinventory.ErrCheckpointBase
		}
		inventory, err = syncinventory.Capture(records, nil)
	} else {
		inventory, err = checkpoint.Capture(records, configurationInventory(baseline))
	}
	if err != nil {
		return nil, err
	}
	inventory[syncPreferencesRecordID] = preferences[syncPreferencesRecordID].Clone()
	data, err := codec.Encode(inventory)
	clear(data)
	if err != nil {
		return nil, err
	}
	return inventory, nil
}

// InventoryCheckpoint 只配对已经完整验证的候选意图与实际安装记录，不执行本地应用。
func (codec *SyncConfigurationCodec) InventoryCheckpoint(
	snapshot syncmerge.Snapshot,
	records []catalog.Record,
) (*syncinventory.Checkpoint, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return syncinventory.NewCheckpoint(configurationInventory(snapshot), records)
}

// ValidateCheckpoint 供同步流程认证后核对本机元数据；成功不代表实际安装或系统资源已应用。
func (codec *SyncConfigurationCodec) ValidateCheckpoint(snapshot syncmerge.Snapshot, data []byte) error {
	encoded, err := codec.Encode(snapshot)
	clear(encoded)
	if err != nil {
		return err
	}
	checkpoint, err := syncinventory.DecodeCheckpoint(data)
	if err != nil {
		return err
	}
	return checkpoint.CheckBaseline(configurationInventory(snapshot))
}

// Values 和 Plugins 只提取验证后的展示或应用候选，不操作真实设置或安装目录。
func (codec *SyncConfigurationCodec) Values(snapshot syncmerge.Snapshot) (map[string]string, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return syncPreferenceValues(snapshot)
}

func (codec *SyncConfigurationCodec) Plugins(snapshot syncmerge.Snapshot) ([]syncinventory.Plugin, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return syncinventory.List(configurationInventory(snapshot))
}

func validateConfiguration(snapshot syncmerge.Snapshot) error {
	if _, err := syncPreferenceValues(snapshot); err != nil {
		return err
	}
	if err := syncinventory.Validate(configurationInventory(snapshot)); err != nil {
		return syncpayload.ErrInvalidPayload
	}
	return nil
}

func configurationInventory(snapshot syncmerge.Snapshot) syncmerge.Snapshot {
	inventory := make(syncmerge.Snapshot)
	for key, record := range snapshot {
		if strings.HasPrefix(key, syncinventory.Prefix) {
			inventory[key] = record
		}
	}
	return inventory
}
