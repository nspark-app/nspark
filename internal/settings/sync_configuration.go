package settings

import (
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

// SyncConfigurationCodec 是偏好、插件安装意图和自定义数据的同步 schema v3。
// 旧版载荷不静默升级；本类型不包含自动安装、授权或本地提交动作。
type SyncConfigurationCodec struct {
	payload *syncpayload.Codec
}

var resolveSyncConfigurationCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	schema := syncPreferencesSchema()
	schema.PatternProperties = map[string]*jsonschema.Schema{syncinventory.RecordPattern: syncinventory.RecordSchema()}
	for pattern, recordSchema := range syncdata.Schema().PatternProperties {
		schema.PatternProperties[pattern] = recordSchema
	}
	return syncpayload.New(3, schema)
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

// CaptureSyncConfigurationWithData 在调用方已取得完整的自定义指令、别名和秘密
// 快照时构建配置。data 为 nil 表示本机数据源不可用，会保护远端存活记录；传入
// 非 nil 的空 Records 才表示用户确认本机没有这些数据。
func CaptureSyncConfigurationWithData(
	scope *core.Scope,
	records []catalog.Record,
	data *syncdata.Records,
	baseline syncmerge.Snapshot,
	checkpoint *syncinventory.Checkpoint,
) (syncmerge.Snapshot, error) {
	preferences, captured, err := CaptureSyncConfigurationInput(scope, records, nil)
	if err != nil {
		return nil, err
	}
	return BuildSyncConfigurationSnapshotWithData(preferences, captured, data, baseline, checkpoint)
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
	return BuildSyncConfigurationSnapshotWithData(preferences, records, nil, baseline, checkpoint)
}

// BuildSyncConfigurationSnapshotWithData 在后台组合图线程已捕获的本地输入和
// 自定义数据。自定义数据源缺失时拒绝把远端记录误判为本地删除。
func BuildSyncConfigurationSnapshotWithData(
	preferences syncmerge.Snapshot,
	records []catalog.Record,
	data *syncdata.Records,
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
		encoded, err := codec.Encode(baseline)
		clear(encoded)
		if err != nil {
			return nil, err
		}
		if data == nil && syncdata.HasLiveRecords(configurationCustomData(baseline)) {
			return nil, syncdata.ErrDataUnavailable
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
	customBaseline := configurationCustomData(baseline)
	var custom syncmerge.Snapshot
	if data == nil {
		custom = customBaseline
	} else {
		custom, err = syncdata.Capture(*data, customBaseline)
		if err != nil {
			return nil, err
		}
	}
	for key, record := range custom {
		inventory[key] = record
	}
	inventory[syncPreferencesRecordID] = preferences[syncPreferencesRecordID].Clone()
	encoded, err := codec.Encode(inventory)
	clear(encoded)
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
	return codec.InventoryCheckpointWithDataRevision(snapshot, records, "")
}

// InventoryCheckpointWithDataRevision 将自定义数据本地仓的已确认 revision
// 一并绑定到本机检查点；它只存在于本机加密日志，不进入远端载荷。
func (codec *SyncConfigurationCodec) InventoryCheckpointWithDataRevision(
	snapshot syncmerge.Snapshot,
	records []catalog.Record,
	dataRevision string,
) (*syncinventory.Checkpoint, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return syncinventory.NewCheckpointWithDataRevision(configurationInventory(snapshot), records, dataRevision)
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

// CheckpointDataRevision 提取已认证应用日志内的本机数据 revision，并验证检查点对应的插件基线。
func (codec *SyncConfigurationCodec) CheckpointDataRevision(snapshot syncmerge.Snapshot, data []byte) (string, error) {
	if err := codec.ValidateCheckpoint(snapshot, data); err != nil {
		return "", err
	}
	checkpoint, err := syncinventory.DecodeCheckpoint(data)
	if err != nil {
		return "", err
	}
	return checkpoint.DataRevision(), nil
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

// Preview 核对整份候选后，按冻结的本机配置统计变化。秘密仅用于比较，不交给页面。
func (codec *SyncConfigurationCodec) Preview(
	preferences syncmerge.Snapshot, local syncdata.Records, candidate syncmerge.Snapshot,
) (SyncLocalChanges, []syncinventory.Plugin, error) {
	plugins, err := codec.Plugins(candidate)
	if err != nil {
		return SyncLocalChanges{}, nil, err
	}
	before, err := syncPreferenceValues(preferences)
	if err != nil {
		return SyncLocalChanges{}, nil, err
	}
	after, err := syncPreferenceValues(candidate)
	if err != nil {
		return SyncLocalChanges{}, nil, err
	}
	var changes SyncLocalChanges
	for _, key := range backupKeys {
		if before[key] != after[key] {
			changes.Preferences = append(changes.Preferences, key)
		}
	}
	custom := configurationCustomData(candidate)
	// 与提交路径一致，完全缺少自定义记录时保持已有数据，只有墓碑的候选才清空。
	if len(custom) == 0 {
		return changes, plugins, nil
	}
	next, err := syncdata.List(custom)
	if err != nil {
		return SyncLocalChanges{}, nil, err
	}
	defer clear(next.Secrets)
	changes.Commands = syncRecordChanges(local.Commands, next.Commands, func(item syncdata.Command) string { return item.ID })
	changes.Aliases = syncRecordChanges(local.Aliases, next.Aliases, func(item syncdata.Alias) string { return item.ID })
	changes.Secrets = syncRecordChanges(local.Secrets, next.Secrets, func(item syncdata.Secret) string { return item.ID })
	return changes, plugins, nil
}

// 只比较存活记录，已同步过的删除墓碑不会在下一次预览中重复计数。
func syncRecordChanges[Record comparable](local, candidate []Record, id func(Record) string) SyncChangeCounts {
	remaining := make(map[string]int, len(local))
	for index, item := range local {
		remaining[id(item)] = index
	}
	var changes SyncChangeCounts
	for _, item := range candidate {
		key := id(item)
		if index, found := remaining[key]; !found {
			changes.Added++
		} else if local[index] != item {
			changes.Updated++
		}
		delete(remaining, key)
	}
	changes.Removed = len(remaining)
	return changes
}

// CustomData 提取验证后的自定义同步数据。秘密值仅应在上层已完成认证解密
// 且即将交给本地秘密存储的路径读取，调用方负责清理自身持有的字符串。
func (codec *SyncConfigurationCodec) CustomData(snapshot syncmerge.Snapshot) (syncdata.Records, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return syncdata.Records{}, err
	}
	return syncdata.List(configurationCustomData(snapshot))
}

// HasCustomData 判断候选是否含有未删除的自定义记录。
func (codec *SyncConfigurationCodec) HasCustomData(snapshot syncmerge.Snapshot) (bool, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return false, err
	}
	return syncdata.HasLiveRecords(configurationCustomData(snapshot)), nil
}

// HasCustomDataRecords 判断候选是否带有自定义数据记录，包括墓碑。
// 提交本地数据时，墓碑也必须落成本机空快照，不能被当成“没有数据”跳过。
func (codec *SyncConfigurationCodec) HasCustomDataRecords(snapshot syncmerge.Snapshot) (bool, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return false, err
	}
	return len(configurationCustomData(snapshot)) > 0, nil
}

func validateConfiguration(snapshot syncmerge.Snapshot) error {
	if _, err := syncPreferenceValues(snapshot); err != nil {
		return err
	}
	if err := syncinventory.Validate(configurationInventory(snapshot)); err != nil {
		return syncpayload.ErrInvalidPayload
	}
	if err := syncdata.Validate(configurationCustomData(snapshot)); err != nil {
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

func configurationCustomData(snapshot syncmerge.Snapshot) syncmerge.Snapshot {
	data := make(syncmerge.Snapshot)
	for key, record := range snapshot {
		if strings.HasPrefix(key, syncdata.CommandPrefix) || strings.HasPrefix(key, syncdata.AliasPrefix) || strings.HasPrefix(key, syncdata.SecretPrefix) {
			data[key] = record.Clone()
		}
	}
	return data
}
