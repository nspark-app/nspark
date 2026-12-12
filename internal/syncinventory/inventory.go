// Package syncinventory 定义已安装插件的可移植同步清单。
//
// 清单只表示安装意图，不是 catalog.Record，不能直接写入安装目录、授予权限或
// 启动插件。远端列表不能替代本机安装确认、来源检查、格式及兼容性校验。
package syncinventory

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncpayload"
)

const (
	Prefix = "plugin:"
	// RecordPattern 与现有清单的插件 ID 语法一致，额外携带领域前缀以免与偏好冲突。
	RecordPattern = `^plugin:[a-z]([a-z0-9_-]*[a-z0-9_])?(\.[a-z]([a-z0-9_-]*[a-z0-9_])?)+$`
)

var ErrInvalidInventory = errors.New("syncinventory: invalid inventory")

// Plugin 是可展示和合并的安装意图；Enabled 不授予本地权限，也不触发安装。
// 不携带路径、事务 ID、清单入口参数、包代码、文件名、权限名单或持久化数据。
type Plugin struct {
	ID      string `json:"-"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Enabled bool   `json:"enabled"`
}

// RecordSchema 返回独立 schema，供更高层组合主应用同步数据模型。
func RecordSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"fields": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"name": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128)},
					"version": {
						Type: "string", MaxLength: jsonschema.Ptr(64), Pattern: `^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.+-]+)?$`,
					},
					"enabled": {Type: "boolean"},
				},
				AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
			},
		},
		If: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
			"tombstone": {Const: jsonschema.Ptr(any(false))},
		}},
		Then: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
			"fields": {Required: []string{"name", "version", "enabled"}},
		}},
	}
}

var inventoryCodec = sync.OnceValues(func() (*syncpayload.Codec, error) {
	return syncpayload.New(2, &jsonschema.Schema{
		Type:                 "object",
		PatternProperties:    map[string]*jsonschema.Schema{RecordPattern: RecordSchema()},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	})
})

// Validate 要求输入仅含插件领域记录，复用载荷结构限制并校验规范 ID 与版本。
func Validate(snapshot syncmerge.Snapshot) error {
	codec, err := inventoryCodec()
	if err != nil {
		return ErrInvalidInventory
	}
	data, err := codec.Encode(snapshot)
	clear(data)
	if err != nil {
		return ErrInvalidInventory
	}
	for key, record := range snapshot {
		id := strings.TrimPrefix(key, Prefix)
		if len(id) > 128 {
			return ErrInvalidInventory
		}
		if normalized, err := archive.NormalizePath(id); err != nil || normalized != id {
			return ErrInvalidInventory
		}
		if record.Tombstone {
			continue
		}
		plugin, err := decodePlugin(record)
		if err != nil || strings.TrimSpace(plugin.Name) == "" || !semver.IsValid("v"+plugin.Version) {
			return ErrInvalidInventory
		}
	}
	return nil
}

// Capture 投影完整本地安装记录；基线中的已消失插件变为墓碑，旧墓碑一直保留。
// baseline 只适用于每条存活意图均已实际安装的旧调用；存在未应用意图时必须使用
// Checkpoint.Capture，不能直接把完整同步基线传入此函数。
func Capture(records []catalog.Record, baseline syncmerge.Snapshot) (syncmerge.Snapshot, error) {
	if len(records) > syncpayload.MaxRecords || Validate(baseline) != nil {
		return nil, ErrInvalidInventory
	}
	result := make(syncmerge.Snapshot, len(baseline)+len(records))
	for key := range baseline {
		result[key] = syncmerge.Record{ID: key, Tombstone: true}
	}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		validated, err := catalog.Encode(record)
		clear(validated)
		if err != nil || seen[record.Manifest.ID] {
			return nil, ErrInvalidInventory
		}
		seen[record.Manifest.ID] = true
		plugin := Plugin{Name: record.Manifest.Name, Version: record.Manifest.Version, Enabled: record.Enabled}
		data, err := json.Marshal(plugin)
		if err != nil {
			return nil, ErrInvalidInventory
		}
		var projected syncmerge.Record
		if err := json.Unmarshal(data, &projected.Fields); err != nil {
			return nil, ErrInvalidInventory
		}
		projected.ID = Prefix + record.Manifest.ID
		result[projected.ID] = projected
	}
	if err := Validate(result); err != nil {
		return nil, err
	}
	return result, nil
}

// List 返回已验证的非墓碑清单；删除意图仍留在原快照中，由宿主确认后处理。
func List(snapshot syncmerge.Snapshot) ([]Plugin, error) {
	if err := Validate(snapshot); err != nil {
		return nil, err
	}
	plugins := make([]Plugin, 0, len(snapshot))
	for _, record := range snapshot {
		if record.Tombstone {
			continue
		}
		plugin, err := decodePlugin(record)
		if err != nil {
			return nil, ErrInvalidInventory
		}
		plugins = append(plugins, plugin)
	}
	slices.SortFunc(plugins, func(left, right Plugin) int { return strings.Compare(left.ID, right.ID) })
	return plugins, nil
}

func decodePlugin(record syncmerge.Record) (Plugin, error) {
	encoded, err := json.Marshal(record.Fields)
	if err != nil {
		return Plugin{}, ErrInvalidInventory
	}
	var plugin Plugin
	if err := json.Unmarshal(encoded, &plugin, json.RejectUnknownMembers(true)); err != nil {
		return Plugin{}, ErrInvalidInventory
	}
	plugin.ID = strings.TrimPrefix(record.ID, Prefix)
	return plugin, nil
}
