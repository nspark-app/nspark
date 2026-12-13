// Package syncdata 定义自定义指令、别名和秘密的可移植同步记录。
//
// 记录只包含用户明确交给同步层的数据，不读取设置、插件目录或凭据存储。
// 秘密值会随同步明文一起进入上层端到端加密流程；本包不负责加密，也不允许
// 调用方把记录直接交给远端适配器。
package syncdata

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

const (
	// CommandPrefix 命令记录的稳定 ID 前缀。
	CommandPrefix = "command:"
	// AliasPrefix 别名记录的稳定 ID 前缀。
	AliasPrefix = "alias:"
	// SecretPrefix 秘密记录的稳定 ID 前缀。
	SecretPrefix = "secret:"

	commandPattern = `^command:[a-z0-9][a-z0-9._-]{0,127}$`
	aliasPattern   = `^alias:[a-z0-9][a-z0-9._-]{0,127}$`
	secretPattern  = `^secret:[a-z0-9][a-z0-9._-]{0,127}$`

	maxIDBytes          = 128
	maxTextBytes        = 256
	maxActionBytes      = 2048
	maxSecretKindBytes  = 32
	maxSecretValueBytes = 48 << 10
)

var (
	// ErrInvalidData 表示记录违反领域 schema 或资源限制。
	ErrInvalidData = errors.New("syncdata: invalid data")
	// ErrDuplicateID 表示完整本地快照中出现重复记录 ID。
	ErrDuplicateID = errors.New("syncdata: duplicate id")
	// ErrInvalidSecret 表示秘密记录类型或值不符合约束。
	ErrInvalidSecret = errors.New("syncdata: invalid secret")
	// ErrDataUnavailable 表示接收方没有对应的完整本地数据源，拒绝隐式删除远端记录。
	ErrDataUnavailable = errors.New("syncdata: local data is unavailable")
)

// Command 是用户创建的可同步指令定义。Action 由上层命令执行器解释，
// 本包不执行它，也不把它当作 shell 命令拼接或运行。
type Command struct {
	ID      string `json:"-"`
	Name    string `json:"name"`
	Trigger string `json:"trigger"`
	Action  string `json:"action"`
	Enabled bool   `json:"enabled"`
}

// Alias 是一个可同步的搜索别名。Target 是宿主定义的稳定目标 ID，
// 不保存动态搜索结果、图标、路径或插件输入。
type Alias struct {
	ID      string `json:"-"`
	Alias   string `json:"alias"`
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
}

// Secret 是需要随同步密文迁移的用户秘密。Value 只能在端到端加密边界
// 内使用；普通配置展示和日志层不应调用 Records.Secrets 读取它。
type Secret struct {
	ID    string `json:"-"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// Records 是一次完整的本地同步数据快照。
type Records struct {
	Commands []Command
	Aliases  []Alias
	Secrets  []Secret
}

// Equal 比较两份已经通过校验的完整本地记录；返回值不暴露或记录秘密内容。
func Equal(left, right Records) bool {
	return slices.Equal(left.Commands, right.Commands) &&
		slices.Equal(left.Aliases, right.Aliases) &&
		slices.Equal(left.Secrets, right.Secrets)
}

// HasLiveRecords 判断快照是否包含存活的自定义数据记录。
func HasLiveRecords(snapshot syncmerge.Snapshot) bool {
	for key, record := range snapshot {
		if record.Tombstone {
			continue
		}
		if strings.HasPrefix(key, CommandPrefix) || strings.HasPrefix(key, AliasPrefix) || strings.HasPrefix(key, SecretPrefix) {
			return true
		}
	}
	return false
}

// Schema 返回自定义数据记录的根 schema，供主配置载荷组合使用。
func Schema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		PatternProperties: map[string]*jsonschema.Schema{
			commandPattern: recordSchema(map[string]*jsonschema.Schema{
				"name":    textSchema(maxTextBytes),
				"trigger": textSchema(maxTextBytes),
				"action":  textSchema(maxActionBytes),
				"enabled": {Type: "boolean"},
			}, []string{"name", "trigger", "action", "enabled"}),
			aliasPattern: recordSchema(map[string]*jsonschema.Schema{
				"alias":   textSchema(maxTextBytes),
				"target":  textSchema(maxTextBytes),
				"enabled": {Type: "boolean"},
			}, []string{"alias", "target", "enabled"}),
			secretPattern: recordSchema(map[string]*jsonschema.Schema{
				"kind":  {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(maxSecretKindBytes)},
				"value": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(maxSecretValueBytes)},
			}, []string{"kind", "value"}),
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// Capture 将完整本地数据投影为同步记录，并为基线中已消失的记录保留墓碑。
// baseline 必须只包含本包记录；传入 nil 表示首次捕获。
func Capture(records Records, baseline syncmerge.Snapshot) (syncmerge.Snapshot, error) {
	if baseline != nil {
		if err := Validate(baseline); err != nil {
			return nil, err
		}
	}
	if len(records.Commands)+len(records.Aliases)+len(records.Secrets) > syncpayload.MaxRecords {
		return nil, ErrInvalidData
	}
	result := make(syncmerge.Snapshot, len(baseline)+len(records.Commands)+len(records.Aliases)+len(records.Secrets))
	for key := range baseline {
		result[key] = syncmerge.Record{ID: key, Fields: map[string]jsontext.Value{}, Tombstone: true}
	}
	seen := make(map[string]struct{}, len(records.Commands)+len(records.Aliases)+len(records.Secrets))
	for _, command := range records.Commands {
		key := CommandPrefix + command.ID
		if _, ok := seen[key]; ok {
			return nil, ErrDuplicateID
		}
		record, err := encodeRecord(key, command)
		if err != nil {
			return nil, err
		}
		result[key], seen[key] = record, struct{}{}
	}
	for _, alias := range records.Aliases {
		key := AliasPrefix + alias.ID
		if _, ok := seen[key]; ok {
			return nil, ErrDuplicateID
		}
		record, err := encodeRecord(key, alias)
		if err != nil {
			return nil, err
		}
		result[key], seen[key] = record, struct{}{}
	}
	for _, secret := range records.Secrets {
		key := SecretPrefix + secret.ID
		if _, ok := seen[key]; ok {
			return nil, ErrDuplicateID
		}
		record, err := encodeRecord(key, secret)
		if err != nil {
			return nil, err
		}
		result[key], seen[key] = record, struct{}{}
	}
	if err := Validate(result); err != nil {
		return nil, err
	}
	return result, nil
}

// List 将验证后的快照投影为完整数据。调用方负责在使用完 Secrets 后清理
// 自己持有的值；本包不能保证 Go 字符串底层内存会被擦除。
func List(snapshot syncmerge.Snapshot) (Records, error) {
	if err := Validate(snapshot); err != nil {
		return Records{}, err
	}
	result := Records{}
	for key, record := range snapshot {
		if record.Tombstone {
			continue
		}
		switch {
		case strings.HasPrefix(key, CommandPrefix):
			value, err := decodeRecord[Command](record)
			if err != nil {
				return Records{}, ErrInvalidData
			}
			value.ID = strings.TrimPrefix(key, CommandPrefix)
			result.Commands = append(result.Commands, value)
		case strings.HasPrefix(key, AliasPrefix):
			value, err := decodeRecord[Alias](record)
			if err != nil {
				return Records{}, ErrInvalidData
			}
			value.ID = strings.TrimPrefix(key, AliasPrefix)
			result.Aliases = append(result.Aliases, value)
		case strings.HasPrefix(key, SecretPrefix):
			value, err := decodeRecord[Secret](record)
			if err != nil {
				return Records{}, ErrInvalidSecret
			}
			value.ID = strings.TrimPrefix(key, SecretPrefix)
			result.Secrets = append(result.Secrets, value)
		}
	}
	slices.SortFunc(result.Commands, func(left, right Command) int { return strings.Compare(left.ID, right.ID) })
	slices.SortFunc(result.Aliases, func(left, right Alias) int { return strings.Compare(left.ID, right.ID) })
	slices.SortFunc(result.Secrets, func(left, right Secret) int { return strings.Compare(left.ID, right.ID) })
	return result, nil
}

// Validate 检查记录白名单、ID、字段类型、墓碑和资源边界，不返回秘密内容。
func Validate(snapshot syncmerge.Snapshot) error {
	for key, record := range snapshot {
		if !validRecordID(key) {
			return ErrInvalidData
		}
		if record.Tombstone {
			continue
		}
		switch {
		case strings.HasPrefix(key, SecretPrefix):
			secret, err := decodeRecord[Secret](record)
			if err != nil || !validSecret(secret) {
				return ErrInvalidSecret
			}
		case strings.HasPrefix(key, CommandPrefix):
			command, err := decodeRecord[Command](record)
			if err != nil || !validCommand(command) {
				return ErrInvalidData
			}
		case strings.HasPrefix(key, AliasPrefix):
			alias, err := decodeRecord[Alias](record)
			if err != nil || !validAlias(alias) {
				return ErrInvalidData
			}
		}
	}
	codec, err := resolveCodec()
	if err != nil {
		return ErrInvalidData
	}
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return ErrInvalidData
	}
	return nil
}

var resolveCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	return syncpayload.New(1, Schema())
})

func recordSchema(properties map[string]*jsonschema.Schema, required []string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"tombstone": {Type: "boolean"},
			"fields": {
				Type: "object", Properties: properties,
				AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
			},
		},
		Required: []string{"tombstone", "fields"},
		If: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
			"tombstone": {Const: jsonschema.Ptr(any(false))},
		}},
		Then: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
			"fields": {Required: required},
		}},
	}
}

func textSchema(maxBytes int) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(maxBytes)}
}

func validRecordID(key string) bool {
	if len(key) > maxIDBytes || !utf8.ValidString(key) {
		return false
	}
	for _, prefix := range []string{CommandPrefix, AliasPrefix, SecretPrefix} {
		if strings.HasPrefix(key, prefix) {
			id := strings.TrimPrefix(key, prefix)
			if id == "" {
				return false
			}
			for index, character := range id {
				if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || (index > 0 && (character == '.' || character == '_' || character == '-')) {
					continue
				}
				return false
			}
			return id[0] >= 'a' && id[0] <= 'z' || id[0] >= '0' && id[0] <= '9'
		}
	}
	return false
}

func encodeRecord[T any](id string, value T) (syncmerge.Record, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return syncmerge.Record{}, fmt.Errorf("%w: encode record", ErrInvalidData)
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return syncmerge.Record{}, fmt.Errorf("%w: encode fields", ErrInvalidData)
	}
	return syncmerge.Record{ID: id, Fields: fields}, nil
}

func decodeRecord[T any](record syncmerge.Record) (T, error) {
	var value T
	data, err := json.Marshal(record.Fields)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(data, &value, json.RejectUnknownMembers(true)); err != nil {
		return value, err
	}
	return value, nil
}

func validCommand(value Command) bool {
	return value.Name != "" && value.Trigger != "" && value.Action != "" && validText(value.Name, maxTextBytes) &&
		validText(value.Trigger, maxTextBytes) && validText(value.Action, maxActionBytes)
}

func validAlias(value Alias) bool {
	return validText(value.Alias, maxTextBytes) && validText(value.Target, maxTextBytes)
}

func validSecret(value Secret) bool {
	return value.Kind != "" && value.Value != "" && validText(value.Kind, maxSecretKindBytes) &&
		utf8.ValidString(value.Value) && len(value.Value) <= maxSecretValueBytes && validSecretKind(value.Kind)
}

func validText(value string, maxBytes int) bool {
	return utf8.ValidString(value) && len(value) > 0 && len(value) <= maxBytes && strings.TrimSpace(value) != ""
}

func validSecretKind(value string) bool {
	switch value {
	case "key", "token", "password", "credential", "other":
		return true
	default:
		return false
	}
}
