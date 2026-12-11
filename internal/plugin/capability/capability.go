// Package capability 定义 NSpark 与插件清单、安装策略和运行时共享的能力名。
//
// 能力名是协议的一部分：清单声明、宿主支持集、安装校验和运行时放行必须使用
// 同一字面值，避免界面显示与真实执行不一致。本包只定义名称，不授予任何能力。
package capability

const (
	// Storage 允许插件使用按插件 ID 隔离的持久化 KV 分区。
	// 数据位于宿主应用存储的独立分区，多实例共享，卸载默认保留。
	Storage = "plugin.storage"
)

// Supported 返回当前宿主实现并可在安装时接受声明的能力集合。
//
// 它不表示用户已授权：安装预览仍需展示声明并要求确认，运行时只在能力被
// 声明且对应模块启用时放行。
func Supported() []string {
	return []string{Storage}
}
