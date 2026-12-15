// Package capability 定义 NSpark 与插件清单、安装策略和运行时共享的能力名。
//
// 能力名是协议的一部分：清单声明、宿主支持集、安装校验和运行时放行必须使用
// 同一字面值，避免界面显示与真实执行不一致。本包只定义名称，不授予任何能力。
package capability

import "slices"

const (
	// Storage 允许插件使用按插件 ID 隔离的持久化 KV 分区。
	// 数据位于宿主应用存储的独立分区，多实例共享，卸载默认保留。
	Storage = "plugin.storage"
	// Resource 允许插件读取自身当前已安装事务中的包内资源。
	// 该能力不授予用户文件系统访问，也不返回安装路径或文件句柄。
	Resource = "plugin.resource"
	// Network 允许插件通过运行时 fetch 访问网络；宿主按声明披露，不代理请求。
	// 未声明或已撤销时运行时拒绝 fetch，但不表示操作系统级网络隔离。
	Network = "network"
	// OpenURL 允许插件用系统默认处理程序打开 http、https 和 mailto 链接。
	// 其它 scheme 由运行时拒绝，避免插件借系统处理程序执行本地文件或危险协议。
	OpenURL = "system.openURL"
	// ClipboardRead 允许插件读取系统剪贴板文本、图片和文件路径。
	ClipboardRead = "clipboard.read"
	// ClipboardWrite 允许插件写入系统剪贴板文本和图片。
	ClipboardWrite = "clipboard.write"
	// FilesystemRead 允许插件读取用户指定的普通文件；不建立选择器路径 ACL。
	FilesystemRead = "filesystem.read"
	// FilesystemWrite 允许插件写入用户指定的普通文件；写入采用原子替换。
	FilesystemWrite = "filesystem.write"
	// WindowCreateManage 允许插件请求宿主管理的原生子窗口及白名单操作。
	WindowCreateManage = "window.create/manage"
	// ProcessLaunch 允许插件请求宿主启动清单登记的包内辅助程序。
	ProcessLaunch = "process.launch"
	// ProcessQuery 允许插件通过固定进程登记项发起有界辅助程序调用并读取退出结果。
	ProcessQuery = "process.query"
	// BackgroundRunning 允许内嵌页面在隐藏恢复期继续调度，不延长会话寿命。
	BackgroundRunning = "backgroundRunning"
)

// CanUseClipboard 仅在读写能力都同时声明并授权时启用 NSGo 剪贴板服务。
// NSGo v0.5.0 使用单一 Clipboard 开关，不能安全地区分读取和写入。
func CanUseClipboard(granted []string) bool {
	return slices.Contains(granted, ClipboardRead) && slices.Contains(granted, ClipboardWrite)
}

// Supported 返回当前宿主实现并可在安装时接受声明的能力集合。
//
// 它不表示用户已授权：安装预览仍需展示声明并要求确认，运行时只在能力被
// 声明且对应模块启用时放行。
func Supported() []string {
	return []string{
		Storage, Resource, Network, OpenURL, ClipboardRead, ClipboardWrite, FilesystemRead, FilesystemWrite,
		WindowCreateManage, ProcessLaunch, ProcessQuery, BackgroundRunning,
	}
}

// NeedsConfirmation 标识能直接访问用户文件或运行原生程序的 Host 能力。
func NeedsConfirmation(name string) bool {
	switch name {
	case FilesystemRead, FilesystemWrite, ProcessLaunch, ProcessQuery:
		return true
	default:
		return false
	}
}
