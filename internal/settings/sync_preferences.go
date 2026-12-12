package settings

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

const syncPreferencesRecordID = "preferences"

// SyncPreferencesCodec 是当前主应用偏好切片的本地 schema，不代表 FR-11 的
// 完整数据范围。插件清单、自定义指令、别名和秘密尚未纳入，不能静默忽略它们。
type SyncPreferencesCodec struct {
	payload *syncpayload.Codec
}

var resolveSyncPreferencesCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	return syncpayload.New(1, syncPreferencesSchema())
})

func syncPreferencesSchema() *jsonschema.Schema {
	appearance := make([]any, 0, len(appearanceOptions))
	for _, option := range appearanceOptions {
		appearance = append(appearance, option.value)
	}
	material := make([]any, 0, len(windowMaterialOptions))
	for _, option := range windowMaterialOptions {
		material = append(material, option.value)
	}
	recovery := make([]any, 0, len(pluginRecoveryOptions))
	for _, option := range pluginRecoveryOptions {
		value, _ := pluginRecoveryKey(option.duration)
		recovery = append(recovery, value)
	}
	autoPaste := make([]any, 0, len(autoPasteOptions))
	for _, option := range autoPasteOptions {
		value, _ := autoPasteKey(option.window)
		autoPaste = append(autoPaste, value)
	}
	return &jsonschema.Schema{
		Type: "object", Required: []string{syncPreferencesRecordID},
		Properties: map[string]*jsonschema.Schema{
			syncPreferencesRecordID: {
				Properties: map[string]*jsonschema.Schema{
					"tombstone": {Const: jsonschema.Ptr(any(false))},
					"fields": {
						Properties: map[string]*jsonschema.Schema{
							appearanceStorageKey:        {Type: "string", Enum: appearance},
							windowMaterialStorageKey:    {Type: "string", Enum: material},
							pluginRecoveryStorageKey:    {Type: "string", Enum: recovery},
							autoPasteStorageKey:         {Type: "string", Enum: autoPaste},
							pluginUpdateCheckStorageKey: {Type: "string", Enum: []any{"0", "1"}},
							hotkeyStorageKey:            {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128)},
						},
						AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
					},
				},
			},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func NewSyncPreferencesCodec() (*SyncPreferencesCodec, error) {
	payload, err := resolveSyncPreferencesCodec()
	if err != nil {
		return nil, err
	}
	return &SyncPreferencesCodec{payload: payload}, nil
}

func (codec *SyncPreferencesCodec) Version() uint32 {
	if codec == nil {
		return 0
	}
	return codec.payload.Version()
}

func (codec *SyncPreferencesCodec) Encode(snapshot syncmerge.Snapshot) ([]byte, error) {
	if codec == nil || codec.payload == nil {
		return nil, syncpayload.ErrInvalidSchema
	}
	data, err := codec.payload.Encode(snapshot)
	if err != nil {
		return nil, err
	}
	if _, err := syncPreferenceValues(snapshot); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

func (codec *SyncPreferencesCodec) Decode(data []byte) (syncmerge.Snapshot, error) {
	if codec == nil || codec.payload == nil {
		return nil, syncpayload.ErrInvalidSchema
	}
	snapshot, err := codec.payload.Decode(data)
	if err != nil {
		return nil, err
	}
	if _, err := syncPreferenceValues(snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// Snapshot 从明确传入的偏好白名单构建快照；不会扫描其他设置或插件数据。
func (codec *SyncPreferencesCodec) Snapshot(values map[string]string) (syncmerge.Snapshot, error) {
	fields := make(map[string]jsontext.Value, len(values))
	for key, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, syncpayload.ErrInvalidPayload
		}
		fields[key] = encoded
	}
	snapshot := syncmerge.Snapshot{
		syncPreferencesRecordID: {ID: syncPreferencesRecordID, Fields: fields},
	}
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

// Values 只交付完整校验后的偏好；缺失字段表示默认值而非“保持旧值”。
// 本方法不写设置，后续应用方须保留原值、处理写入失败并与基线一起提交。
func (codec *SyncPreferencesCodec) Values(snapshot syncmerge.Snapshot) (map[string]string, error) {
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return nil, err
	}
	return syncPreferenceValues(snapshot)
}

// CaptureSyncPreferences 仅在图线程捕获当前允许同步的偏好，返回后台可独占的快照。
// 匿名统计、安装标识、机器启动项、凭据、搜索和剪贴板内容均不纳入此切片。
func CaptureSyncPreferences(scope *core.Scope) (syncmerge.Snapshot, error) {
	return captureSyncPreferences(scope, nil)
}

// CaptureSyncPreferencesWithGuard 在已取得偏好预览屏障时捕获冻结值；不会解除屏障。
// guard 必须由同一图线程和同一偏好绑定创建，调用方负责在同步收尾后 Close。
func CaptureSyncPreferencesWithGuard(scope *core.Scope, guard *PreferenceGuard) (syncmerge.Snapshot, error) {
	if guard == nil {
		return nil, ErrPreferenceConsumed
	}
	return captureSyncPreferences(scope, guard)
}

func captureSyncPreferences(scope *core.Scope, guard *PreferenceGuard) (syncmerge.Snapshot, error) {
	if scope == nil || scope.Disposed() {
		return nil, ErrPreferenceStore
	}
	var values map[string]string
	var err error
	if guard == nil {
		values, err = captureBackupValues(scope)
	} else {
		if preferenceOwner.Use(scope) != guard.binding {
			return nil, ErrPreferenceConflict
		}
		state, stateErr := guard.State()
		if stateErr != nil {
			return nil, stateErr
		}
		values = maps.Clone(state.Values)
	}
	if err != nil {
		return nil, err
	}
	codec, err := NewSyncPreferencesCodec()
	if err != nil {
		return nil, err
	}
	return codec.Snapshot(values)
}

func syncPreferenceValues(snapshot syncmerge.Snapshot) (map[string]string, error) {
	values := make(map[string]string, len(snapshot[syncPreferencesRecordID].Fields))
	for key, raw := range snapshot[syncPreferencesRecordID].Fields {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, syncpayload.ErrInvalidPayload
		}
		values[key] = value
	}
	if _, err := validateBackupValues(values); err != nil {
		return nil, syncpayload.ErrInvalidPayload
	}
	return values, nil
}
