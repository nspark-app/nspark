package app

import (
	"errors"
	"reflect"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/search"
)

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

		keywords := slices.Clone(record.Manifest.Keywords)
		keywords = append(keywords, record.Manifest.Description, record.Manifest.ID)
		entries = append(entries, search.Entry{
			ID:        "plugin:" + record.Manifest.ID,
			Title:     record.Manifest.Name,
			Kind:      search.Plugin,
			Icon:      "apps",
			Keywords:  keywords,
			Singleton: record.Manifest.Singleton,
		})
	}

	return mergeEntries(nil, entries), nil
}

// pluginSearchIndex 仅为稳定的安装快照或已确认的状态结果构建索引。
// 状态已发布但收尾失败时仍需应用禁用结果；未知结果保留 last-good，不猜测成功。
func pluginSearchIndex(state installflow.State) *search.Index {
	stable := state.Phase == installflow.Idle || state.Phase == installflow.Complete
	failed := state.Error || state.RecoveryRequired
	if !stable || (failed && !pluginEnabledResultMatches(state)) {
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
