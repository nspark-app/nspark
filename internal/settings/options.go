package settings

import (
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// BackHandler 让主面板的 Escape 路由查询设置正文当前的内层导航。
// 读写只发生在图线程；它不持有窗口或安装资源。
type BackHandler struct {
	handler func() bool
}

// Set 安装当前设置正文的内层返回处理器。
func (h *BackHandler) Set(handler func() bool) {
	if h != nil {
		h.handler = handler
	}
}

// Clear 清除设置正文销毁后的返回处理器，避免再次使用已失效的 Scope。
func (h *BackHandler) Clear() {
	if h != nil {
		h.handler = nil
	}
}

// Handle 处理一次由主面板转交的 Escape；返回 true 表示已消费。
func (h *BackHandler) Handle() bool {
	return h != nil && h.handler != nil && h.handler()
}

// InstallViewOptions 只传递安装展示快照和用户动作，不向窗口交付资源所有权。
// Import 使用内容首次创建的稳定 Scope，不能绑定到主题重绘的短命 Scope。
type InstallViewOptions struct {
	State  func() installflow.State
	Notice func() string
	// Import 将选择结果交给当前设置实例的 activate，不把独立窗结果转回主面板。
	Import  func(*core.Scope, func())
	Refresh func()
	Confirm func()
	Cancel  func()
	Touch   func()
	// SetEnabled 只传递用户看到的完整记录与目标值；后台拥有持久化及结果判定。
	SetEnabled func(catalog.Record, bool)
}

// Options 由应用注入分组信号和安装动作；本包不反向依赖应用组合层。
// Section 属于应用作用域时，文件接收入口可切换已展示的设置分组。
type Options struct {
	Section *core.Signal[string]
	Plugins InstallViewOptions
	// Page 在同图不同窗口重挂时保留显式页面状态；不迁移 Holder、菜单或风险确认弹层。
	Page *PageState
	// OnDispose 由宿主管理视图转移及最后一个设置实例的取消；nil 沿用销毁即取消。
	OnDispose func()
	// Activate 让系统选择器答复回到此设置实例；nil 使用宿主默认打开路径。
	Activate func()
	// Back 在设置内容仍存活时接收主面板转交的 Escape，用于关闭详情等内层页面。
	Back *BackHandler
	// Size 返回正文可用大小；nil 使用设计尺寸。只约束正文，顶部栏由宿主绘制。
	Size func() core.Size
}
