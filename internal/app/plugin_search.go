package app

import (
	"errors"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/search"
)

// errPluginNotRunnable 阻断静态插件搜索条目进入平台打开器或运行会话。
var errPluginNotRunnable = errors.New("app: plugin runtime is not connected")

// pluginSearchEntries 将经过目录校验的已安装快照转换为纯静态搜索条目。
// Enabled 只控制静态发现，不授予能力或允许运行；不读取安装目录中的 entry/icon。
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
			ID:       "plugin:" + record.Manifest.ID,
			Title:    record.Manifest.Name,
			Kind:     search.Plugin,
			Icon:     "apps",
			Keywords: keywords,
		})
	}

	return mergeEntries(nil, entries), nil
}

// pluginSearchIndex 仅为完整且稳定的安装记录快照构建可发布索引。
// nil 表示保留现有 last-good 索引，而非清空搜索结果。
func pluginSearchIndex(state installflow.State) *search.Index {
	stable := state.Phase == installflow.Idle || state.Phase == installflow.Complete
	failed := state.Error || state.RecoveryRequired
	if !stable || failed {
		return nil
	}

	entries, err := pluginSearchEntries(state.Records)
	if err != nil {
		return nil
	}
	return search.NewIndex(entries)
}
