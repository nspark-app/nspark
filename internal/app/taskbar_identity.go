package app

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	// pluginAUMIDPrefix 区分 NSpark 插件窗口与其它应用的 AppUserModelID。
	pluginAUMIDPrefix = "nspark.plugin."
	// pluginAUMIDMax 是 Windows AppUserModelID 的最大字符数。
	pluginAUMIDMax = 128
)

// pluginAppUserModelID 为插件生成稳定的任务栏身份。
//
// 常规情况下直接使用前缀 + 插件 ID；超出 Windows 上限时保留前缀和稳定
// 哈希后缀，避免截断后不同插件得到相同身份。
func pluginAppUserModelID(pluginID string) string {
	candidate := pluginAUMIDPrefix + pluginID
	if len(candidate) <= pluginAUMIDMax {
		return candidate
	}
	sum := sha256.Sum256([]byte(pluginID))
	suffix := hex.EncodeToString(sum[:4])
	keep := pluginAUMIDMax - len(pluginAUMIDPrefix) - len(suffix) - 1
	if keep < 0 {
		keep = 0
	}

	return pluginAUMIDPrefix + pluginID[:keep] + "." + suffix
}
