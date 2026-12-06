package settings

import (
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// InstallViewOptions 只传递安装展示快照和用户动作，不向窗口交付资源所有权。
// Import 使用内容首次创建的稳定 Scope，不能绑定到主题重绘的短命 Scope。
type InstallViewOptions struct {
	State   func() installflow.State
	Notice  func() string
	Import  func(*core.Scope)
	Refresh func()
	Confirm func()
	Cancel  func()
	Touch   func()
}

// Options 由应用注入分组信号和安装动作；本包不反向依赖应用组合层。
// Section 属于应用作用域时，文件接收入口可切换已展示的设置分组。
type Options struct {
	Section *core.Signal[string]
	Plugins InstallViewOptions
	// Size 返回正文可用大小；nil 使用设计尺寸。只约束正文，顶部栏由宿主绘制。
	Size func() core.Size
}
