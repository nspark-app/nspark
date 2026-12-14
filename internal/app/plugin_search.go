package app

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

// pluginEntryID 拼接插件功能入口的搜索 ID；code 为空时表示整包入口。
func pluginEntryID(pluginID, code string) string {
	if code == "" {
		return "plugin:" + pluginID
	}
	return "plugin:" + pluginID + "#" + code
}

// splitPluginEntryID 从搜索 ID 取出插件 ID 与可选入口 code。
func splitPluginEntryID(raw string) (pluginID, code string) {
	raw = strings.TrimPrefix(raw, "plugin:")
	pluginID, code, _ = strings.Cut(raw, "#")

	return pluginID, code
}

// loadPluginGridIcons 逐个读取当前已启用的安装记录，同插件的多个入口共享一次读取。
// 只接收入口 ID，不持有查询内容、剪贴板数据或运行会话。
func loadPluginGridIcons(ctx context.Context, ids []string, records []catalog.Record,
	load func(context.Context, catalog.Record) (string, error), publish func(string, string),
) {
	byPlugin := make(map[string][]string)
	for _, id := range ids {
		pluginID, _ := splitPluginEntryID(id)
		byPlugin[pluginID] = append(byPlugin[pluginID], id)
	}
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		entryIDs := byPlugin[record.Manifest.ID]
		if len(entryIDs) == 0 || !record.Enabled || record.Manifest.Icon == "" {
			continue
		}
		uri, err := load(ctx, record)
		if err != nil || uri == "" || ctx.Err() != nil {
			continue
		}
		for _, id := range entryIDs {
			publish(id, uri)
		}
	}
}

// errPluginNotRunnable 表示启动器无法为该插件条目建立内嵌运行会话。
var errPluginNotRunnable = errors.New("app: plugin runtime is not connected")

// pluginSearchEntries 将经过目录校验的已安装快照转换为纯静态搜索条目。
// Enabled 同时是静态发现和内嵌运行的门槛，但不授予能力；不读取安装目录中的 entry/icon。
func pluginSearchEntries(records []catalog.Record) ([]search.Entry, error) {
	validated := catalog.New()
	if err := validated.Replace(records); err != nil {
		return nil, err
	}

	entries := make([]search.Entry, 0, len(records))
	for _, record := range validated.Snapshot() {
		if !record.Enabled {
			continue
		}

		baseKeywords := slices.Clone(record.Manifest.Keywords)
		baseKeywords = append(baseKeywords, record.Manifest.Description, record.Manifest.ID)
		if len(record.Manifest.Entries) == 0 {
			entries = append(entries, search.Entry{
				ID:        "plugin:" + record.Manifest.ID,
				Title:     record.Manifest.Name,
				Kind:      search.Plugin,
				Icon:      "apps",
				Keywords:  baseKeywords,
				Singleton: record.Manifest.Singleton,
			})
			continue
		}
		for _, feature := range record.Manifest.Entries {
			if record.Manifest.IsDataMigrationEntry(feature.Code) {
				continue
			}
			if feature.MainPush {
				// 动态入口由隐藏会话查询，不进入静态文本列表。
				continue
			}
			switch feature.Type {
			case "img", "files", "over", "regex":
				// 内容入口只在剪贴板或当前输入满足匹配规则时出现。
				continue
			}
			keywords := slices.Clone(feature.Keywords)
			keywords = append(keywords, baseKeywords...)
			entries = append(entries, search.Entry{
				ID:           pluginEntryID(record.Manifest.ID, feature.Code),
				Title:        feature.Title,
				Kind:         search.Plugin,
				Icon:         "apps",
				Keywords:     keywords,
				Singleton:    record.Manifest.Singleton,
				RunWithoutUI: feature.Mode == manifest.EntryModeNone,
			})
		}
	}

	return mergeEntries(nil, entries), nil
}

// pluginSearchIndex 仅为稳定的安装快照或已确认的状态结果构建索引。
// 状态已发布但收尾失败时仍需应用禁用结果；未知结果保留 last-good，不猜测成功。
func pluginSearchIndex(state installflow.State) *search.Index {
	stable := state.Phase == installflow.Idle || state.Phase == installflow.Complete
	failed := state.Error || state.RecoveryRequired
	if !stable || (failed && !state.ConfirmedUninstallSnapshot() && !pluginEnabledResultMatches(state)) {
		return nil
	}

	entries, err := pluginSearchEntries(state.Records)
	if err != nil {
		return nil
	}
	return search.NewIndex(entries)
}

// pluginEnabledResultMatches 要求确认记录完整地存在于同一快照，不凭一个 bool 放宽失败门槛。
func pluginEnabledResultMatches(state installflow.State) bool {
	if state.EnabledResult == nil {
		return false
	}
	for _, record := range state.Records {
		if reflect.DeepEqual(record, *state.EnabledResult) {
			return true
		}
	}

	return false
}
