package settings

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/updater"
)

// diagnosticSnapshot 只保留字段白名单形成的文本，不持有原始日志、插件输入或
// 安装记录。一次打开对应一份快照，确认保存时不能重新读取变化中的宿主状态。
type diagnosticSnapshot struct {
	host    string
	plugins string
	failure string
}

func captureDiagnostics(scope *core.Scope, settings Options) diagnosticSnapshot {
	version := "开发版本"
	if settings.About.Version != nil {
		version = "v" + settings.About.Version()
	}
	var host strings.Builder
	host.WriteString("NSpark 诊断信息\n")
	fmt.Fprintf(&host, "应用版本: %s\n", version)
	fmt.Fprintf(&host, "Go 运行时: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&host, "NSGo: %s\n", nsgoVersionLabel)
	autoCheck := "关闭"
	if updater.Status(scope).AutomaticChecks {
		autoCheck = "开启"
	}
	fmt.Fprintf(&host, "NSpark 自动更新检查: %s\n", autoCheck)
	fmt.Fprintf(&host, "NSpark 更新状态: %s\n", aboutUpdateStatus(scope))

	var plugins strings.Builder
	if settings.Plugins.State == nil {
		plugins.WriteString("插件状态: 不可用\n")
	} else {
		state := settings.Plugins.State()
		fmt.Fprintf(&plugins, "已安装插件: %d\n", len(state.Records))
		for _, record := range state.Records {
			enabled := "禁用"
			if record.Enabled {
				enabled = "启用"
			}
			fmt.Fprintf(&plugins, "- %s v%s %s 来源: %s 运行时: NSGo %s 能力: %s\n",
				record.Manifest.ID, record.Manifest.Version, enabled,
				record.Source.Kind, record.Manifest.Runtime.NSGo,
				pluginPreviewCapabilitiesLabel(record.Manifest.Capabilities))
		}
	}

	failure := "最近插件错误: 无记录\n"
	if settings.About.LastPluginError != nil {
		if message := settings.About.LastPluginError(); message != "" {
			failure = "最近插件错误: " + message + "\n"
		}
	}
	return diagnosticSnapshot{host: host.String(), plugins: plugins.String(), failure: failure}
}

func (snapshot diagnosticSnapshot) text(includePlugins, includeFailure bool) string {
	var content strings.Builder
	content.WriteString(snapshot.host)
	if includeFailure {
		content.WriteString(snapshot.failure)
	}
	if includePlugins {
		content.WriteString(snapshot.plugins)
	}
	content.WriteString("说明: 本文件不包含搜索词、插件输入、剪贴板内容、用户文件路径或凭据。\n")
	return content.String()
}
