package settings

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

// pluginGrantsKey 保存按能力记录的显式决定，兼容旧版授予名单。
func pluginGrantsKey(id string) string { return "plugin.grants." + id }

// PluginPermissions 只包含当前清单仍声明的能力。未列出的能力已被拒绝。
type PluginPermissions struct {
	Granted []string
	Pending []string
	// RestartRequired 仅由宿主根据存活实例补充，不写入持久化授权。
	RestartRequired []string
	PolicyVersion   uint64
}

type pluginGrantRecord struct {
	Version       uint8           `json:"version"`
	PolicyVersion uint64          `json:"policyVersion"`
	Decisions     map[string]bool `json:"decisions"`
}

// ReadPluginGrants 只返回已确认的能力，不将待确认项传给直接授权的调用方。
func ReadPluginGrants(cx *core.Scope, id string, declared []string) []string {
	return ReadPluginPermissions(cx, id, declared).Granted
}

// ReadPluginPermissions 保留非 nil 空名单，避免运行时把无授权解释为沿用声明。
func ReadPluginPermissions(cx *core.Scope, id string, declared []string) PluginPermissions {
	result := PluginPermissions{Granted: []string{}}
	if cx == nil || id == "" {
		return result
	}
	declared = uniqueCapabilities(declared)
	storage := cx.Storage()
	value, exists := storage.GetItem(pluginGrantsKey(id))
	if !exists && storage.Err() != nil {
		return result
	}
	decisions := map[string]bool(nil)
	if exists {
		record, err := decodePluginGrantRecord(value, declared)
		if err != nil {
			return result
		}
		decisions = record.Decisions
		result.PolicyVersion = record.PolicyVersion
	}
	for _, name := range declared {
		allowed, decided := decisions[name]
		switch {
		case !decided && capability.NeedsConfirmation(name):
			result.Pending = append(result.Pending, name)
		case allowed || !exists:
			result.Granted = append(result.Granted, name)
		}
	}
	return result
}

// ReconcilePluginGrants 按已确认的包清单更新授权。没有显式记录时沿用安装默认值。
// 提交前以当前清单作为两端调用，先清掉历史遗留的无效决定，避免更新后写入失败时复用旧授权。
func ReconcilePluginGrants(cx *core.Scope, id string, previous, next []string) error {
	if cx == nil || id == "" {
		return fmt.Errorf("settings: invalid plugin grants target")
	}
	storage := cx.Storage()
	value, exists := storage.GetItem(pluginGrantsKey(id))
	if !exists {
		return storage.Err()
	}
	previous = uniqueCapabilities(previous)
	record, err := decodePluginGrantRecord(value, previous)
	if err != nil {
		return fmt.Errorf("settings: read plugin grants: %w", err)
	}
	decisions := make(map[string]bool, len(next))
	for _, name := range uniqueCapabilities(next) {
		if slices.Contains(previous, name) {
			if granted, decided := record.Decisions[name]; decided {
				decisions[name] = granted
			}
		} else if !capability.NeedsConfirmation(name) {
			decisions[name] = true
		}
	}
	// 旧名单按读取时的声明推导拒绝项，必须在切换清单前固定其含义。
	if maps.Equal(record.Decisions, decisions) && !strings.HasPrefix(strings.TrimSpace(value), "[") {
		return nil
	}
	return savePluginDecisions(cx, id, decisions, record.PolicyVersion)
}

// SetPluginGrant 只改变用户操作的一项，其他尚未询问的权限继续保持待确认。
func SetPluginGrant(cx *core.Scope, id string, declared []string, name string, granted bool) error {
	if !slices.Contains(declared, name) || name == "" {
		return fmt.Errorf("settings: capability %q is not declared", name)
	}
	current := ReadPluginPermissions(cx, id, declared)
	decisions := make(map[string]bool, len(declared))
	for _, item := range declared {
		if !slices.Contains(current.Pending, item) {
			decisions[item] = slices.Contains(current.Granted, item)
		}
	}
	decisions[name] = granted
	return savePluginDecisions(cx, id, decisions, current.PolicyVersion)
}

// SavePluginGrants 保存完整的显式名单，未列出的声明能力一律撤销。
func SavePluginGrants(cx *core.Scope, id string, declared, granted []string) error {
	decisions := make(map[string]bool, len(declared))
	for _, name := range uniqueCapabilities(declared) {
		decisions[name] = false
	}
	for _, name := range uniqueCapabilities(granted) {
		if _, ok := decisions[name]; !ok {
			return fmt.Errorf("settings: capability %q is not declared", name)
		}
		decisions[name] = true
	}
	return savePluginDecisions(cx, id, decisions, pluginGrantPolicyVersion(cx, id))
}

func savePluginDecisions(cx *core.Scope, id string, decisions map[string]bool, policyVersion uint64) error {
	if cx == nil || id == "" {
		return fmt.Errorf("settings: invalid plugin grants target")
	}
	if policyVersion == ^uint64(0) {
		return fmt.Errorf("settings: plugin grant policy version exhausted")
	}
	record := pluginGrantRecord{
		Version: 1, PolicyVersion: policyVersion + 1, Decisions: decisions,
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("settings: encode grants: %w", err)
	}

	storage := cx.Storage()
	if err := storage.SetItem(pluginGrantsKey(id), string(data)); err != nil {
		return err
	}

	return storage.Err()
}

func pluginGrantPolicyVersion(cx *core.Scope, id string) uint64 {
	if cx == nil || id == "" {
		return 0
	}
	value, ok := cx.Storage().GetItem(pluginGrantsKey(id))
	if !ok {
		return 0
	}
	record, err := decodePluginGrantRecord(value, nil)
	if err != nil {
		return 0
	}
	return record.PolicyVersion
}

func decodePluginGrantRecord(value string, declared []string) (pluginGrantRecord, error) {
	if strings.HasPrefix(strings.TrimSpace(value), "[") {
		var legacy []string
		if err := json.Unmarshal([]byte(value), &legacy); err != nil || legacy == nil {
			return pluginGrantRecord{}, fmt.Errorf("settings: invalid legacy plugin grants")
		}
		record := pluginGrantRecord{Version: 1, Decisions: make(map[string]bool, len(declared))}
		for _, name := range declared {
			allowed := slices.Contains(legacy, name)
			if !allowed || !capability.NeedsConfirmation(name) {
				record.Decisions[name] = allowed
			}
		}
		return record, nil
	}

	var record pluginGrantRecord
	if err := json.Unmarshal([]byte(value), &record); err != nil {
		return pluginGrantRecord{}, err
	}
	if record.Version != 0 {
		if record.Version != 1 || record.Decisions == nil {
			return pluginGrantRecord{}, fmt.Errorf("settings: unsupported plugin grants record")
		}
		return record, nil
	}

	var legacy map[string]bool
	if err := json.Unmarshal([]byte(value), &legacy); err != nil || legacy == nil {
		return pluginGrantRecord{}, fmt.Errorf("settings: invalid plugin grants record")
	}
	return pluginGrantRecord{Version: 1, Decisions: legacy}, nil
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
