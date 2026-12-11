package settings

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
)

// pluginGrantsKey 返回某插件能力授予名单的 KV 键。
// 键缺失表示安装确认时默认授予全部声明能力；键存在则只按名单授予。
func pluginGrantsKey(id string) string { return "plugin.grants." + id }

// ReadPluginGrants 返回插件的已授予能力。
//
// 键缺失时回到“安装时已确认的声明能力”；键存在但损坏时失败关闭为空白名单，
// 避免损坏数据被误解释为重新授权。返回值只包含当前清单仍声明的能力。
func ReadPluginGrants(cx *core.Scope, id string, declared []string) []string {
	declared = uniqueCapabilities(declared)
	if cx == nil || id == "" {
		return []string{}
	}
	value, ok := cx.Storage().GetItem(pluginGrantsKey(id))
	if !ok {
		return declared
	}
	var stored []string
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return []string{}
	}

	return intersectCapabilities(stored, declared)
}

// SavePluginGrants 持久化插件的授予名单；只能包含清单声明的能力。
//
// 显式保存空名单表示撤销全部能力；之后运行时只按该名单放行，且变更在
// 该插件下次启动实例时生效。
func SavePluginGrants(cx *core.Scope, id string, declared, granted []string) error {
	if cx == nil || id == "" {
		return fmt.Errorf("settings: invalid plugin grants target")
	}
	declared = uniqueCapabilities(declared)
	cleaned := make([]string, 0, len(granted))
	for _, capability := range granted {
		value := strings.TrimSpace(capability)
		if value == "" {
			continue
		}
		if !slices.Contains(declared, value) {
			return fmt.Errorf("settings: capability %q is not declared", value)
		}
		cleaned = append(cleaned, value)
	}
	normalized := intersectCapabilities(cleaned, declared)
	data, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("settings: encode grants: %w", err)
	}

	storage := cx.Storage()
	if err := storage.SetItem(pluginGrantsKey(id), string(data)); err != nil {
		return err
	}

	return storage.Err()
}

// uniqueCapabilities 去空白、去重并保持声明顺序。
func uniqueCapabilities(capabilities []string) []string {
	cleaned := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		value := strings.TrimSpace(capability)
		if value == "" || slices.Contains(cleaned, value) {
			continue
		}
		cleaned = append(cleaned, value)
	}

	return cleaned
}

// intersectCapabilities 只保留仍被声明的能力，按声明顺序输出。
func intersectCapabilities(granted, declared []string) []string {
	result := make([]string, 0, len(declared))
	for _, capability := range declared {
		if slices.Contains(granted, capability) {
			result = append(result, capability)
		}
	}

	return result
}

// ResetPluginGrants 删除该插件的能力授予名单，使重新安装后回到安装确认默认。
// 卸载流程在记录确认移除后调用，不影响已运行实例。
func ResetPluginGrants(cx *core.Scope, id string) error {
	if cx == nil || id == "" {
		return nil
	}
	storage := cx.Storage()
	storage.RemoveItem(pluginGrantsKey(id))

	return storage.Err()
}
