package settings

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncprofile"
	"github.com/nspark-dev/nspark/internal/titlesearch"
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

// HotkeyOptions 传递宿主全局唤起快捷键的显示和更新动作；注册生命周期仍由应用拥有。
type HotkeyOptions struct {
	Value  func() string
	Status func() core.HotKeyState
	Notice func() string
	Busy   func() bool
	Change func(string)
	// BeginRecording 暂停宿主自己的呼出键，返回幂等恢复回调；nil 表示不能开始。
	// 不监听或拦截第三方已占用的组合，也不保证系统会把这些按键交给录入控件。
	BeginRecording func() func()
}

// LaunchAtLoginOptions 传递宿主“开机启动”系统设置的状态和动作。
// 开关只显示系统查询确认的状态，不在页面内乐观翻转；nil 动作表示宿主未提供该能力。
type LaunchAtLoginOptions struct {
	Value   func() bool
	Known   func() bool
	Busy    func() bool
	Problem func() string
	Change  func(bool)
	// Refresh 请求宿主重读系统实际状态；页面显示期间可能再次调用。
	Refresh func()
}

// PluginRecoveryOptions 传递插件失焦隐藏后保留会话的期限。
// Change 只在宿主已成功写入应用私有 KV 后调用；nil 动作表示宿主未提供该设置。
type PluginRecoveryOptions struct {
	Value  func() time.Duration
	Change func(time.Duration)
}

// AutoPasteOptions 传递唤起启动器时自动带入剪贴板内容的时间窗口。
// 保存由设置页完成；Change 只在写入成功后通知宿主应用新值。
type AutoPasteOptions struct {
	Value  func() time.Duration
	Change func(time.Duration)
}

// PluginUpdateOptions 传递自动检查插件更新的开关。
// 保存由设置页完成；Change 只在写入成功后通知宿主应用新值。
type PluginUpdateOptions struct {
	Value  func() bool
	Change func(bool)
}

// TelemetryOptions 传递匿名统计开关与标识重置动作。
// 开关由设置页保存；Change 仅在成功后通知宿主，关闭时宿主立即停止后续事件入队和上报。
type TelemetryOptions struct {
	Value  func() bool
	Change func(bool)
	// SenderConfigured 只表示已配置发送器，不代表服务可达或事件已接收。
	SenderConfigured bool
	// ResetID 由宿主保存新标识并丢弃旧标识的待发送事件，不改变统计开关。
	ResetID func() error
}

// SyncPreviewValue 是冲突 diff 中一侧的独立快照。敏感字段不携带原始值。
type SyncPreviewValue struct {
	Present   bool
	Tombstone bool
	Value     string
}

// SyncPreviewChoice 是用户对一项冲突选择的来源。
type SyncPreviewChoice string

const (
	SyncPreviewChoiceBase   SyncPreviewChoice = "base"
	SyncPreviewChoiceLocal  SyncPreviewChoice = "local"
	SyncPreviewChoiceRemote SyncPreviewChoice = "remote"
)

// SyncRecoveryObservation 是只读核对远端恢复现场后的摘要，不授权应用或清理。
type SyncRecoveryObservation uint8

const (
	SyncRecoveryUninspected SyncRecoveryObservation = iota
	SyncRecoveryRemoteMissing
	SyncRecoveryRemoteDifferent
	SyncRecoveryRemoteCandidate
)

// SyncPreviewConflict 是可供设置页展示的字段级或记录级冲突。
// 它不包含口令、访问凭据或插件代码；实际范围由同步 codec 决定。
type SyncPreviewConflict struct {
	RecordID string
	Field    string
	Record   bool
	Base     SyncPreviewValue
	Local    SyncPreviewValue
	Remote   SyncPreviewValue
	Changes  []SyncPreviewChange
	Choice   SyncPreviewChoice
}

// SyncPreviewChange 是整条记录冲突下的只读明细，不接受单独决议。
type SyncPreviewChange struct {
	Field  string
	Base   SyncPreviewValue
	Local  SyncPreviewValue
	Remote SyncPreviewValue
}

// SyncPluginChange 只展示插件 ID 和版本，不携带本地路径、权限或运行参数。
type SyncPluginChange struct {
	ID               string
	LocalVersion     string
	CandidateVersion string
	Enabled          bool
}

// Blocked 表示应用意图需要先手动处理本机安装，不能由同步隐式卸载或覆盖。
func (change SyncPluginChange) Blocked() bool {
	return change.LocalVersion != "" && change.LocalVersion != change.CandidateVersion
}

// SyncChangeCounts 只记录本机将发生的变化，不向页面传递自定义数据的内容或标识。
type SyncChangeCounts struct {
	Added, Updated, Removed int
}

type SyncLocalChanges struct {
	Preferences                []string
	Commands, Aliases, Secrets SyncChangeCounts
}

// SyncPreviewConflicts 保存一次预览的独立冲突列表和本机变更，发布后只读。
type SyncPreviewConflicts struct {
	Items         []SyncPreviewConflict
	PluginChanges []SyncPluginChange
	LocalChanges  SyncLocalChanges
	Checking      bool
	Problem       string
}

// SyncTargetList 仅保存已配置的连接元数据，发布后只读。
type SyncTargetList struct {
	Items []syncprofile.Target
}

// SyncTargetState 只展示目标元数据和已确认状态，不包含访问凭据或同步口令。
type SyncTargetState struct {
	Target             syncprofile.Target
	Saved              *SyncTargetList
	Enabled            bool
	Configured         bool
	CredentialReady    bool
	Busy               bool
	Unavailable        bool
	Problem            string
	RecoveryRequired   bool
	RecoveryObserved   SyncRecoveryObservation
	CanDiscardRecovery bool
	PreviewBusy        bool
	PreviewReady       bool
	PreviewConflicts   *SyncPreviewConflicts
	PreviewGeneration  string
}

// GitHubRepository 是设置页可选择的当前用户私有仓库元数据，不包含访问令牌。
type GitHubRepository struct {
	Owner         string
	Name          string
	FullName      string
	DefaultBranch string
}

// GitHubDevicePrompt 是 Device Flow 的短期用户验证码；宿主不得持久化它。
type GitHubDevicePrompt struct {
	UserCode        string
	VerificationURL string
}

// GitHubAccountState 是 GitHub 登录和仓库选择的只读展示快照。
type GitHubAccountState struct {
	Available     bool
	Busy          bool
	Authenticated bool
	Login         string
	Prompt        *GitHubDevicePrompt
	Repositories  []GitHubRepository
	Problem       string
}

// GitHubAccountOptions 将 Device Flow 和私有仓库管理动作交给应用宿主。
// 页面只接收脱敏展示数据，访问令牌不经过设置层。
type GitHubAccountOptions struct {
	State            func() GitHubAccountState
	SetClientID      func(string) error
	Login            func(context.Context, func(error))
	Cancel           func()
	Logout           func()
	OpenURL          func(string)
	CreateRepository func(context.Context, string, string, func(GitHubRepository, error))
}

// SyncTargetOptions 负责目标配置和用户主动发起的同步预览。
// Configure 在图线程同步复制秘密，调用方返回后可清理输入；后台完成后在应用根交付回调。
// 应用根已销毁时不交付，页面须自行检查生命周期；State 只在图线程读取。
type SyncTargetOptions struct {
	State     func() SyncTargetState
	Configure func(context.Context, syncprofile.Target, []byte, func(error))
	// SwitchTarget 选择已保存的目标时不传凭据，新增目标时仅写入新身份的凭据。
	SwitchTarget func(context.Context, syncprofile.Target, []byte, func(error))
	SwitchGitHub func(context.Context, syncprofile.Target, func(error))
	SetEnabled   func(context.Context, bool, func(error))
	// ConfigureGitHub 使用已完成 Device Flow 的内存令牌保存同步目标，令牌不进入页面输入。
	ConfigureGitHub func(context.Context, syncprofile.Target, func(error))
	GitHub          GitHubAccountOptions
	// RemoveCredential 只删除当前固定目标的本机访问凭据，不删除目标、日志或远端数据。
	// 生命周期和回调线程与 Configure 一致；页面须在调用前取得明确确认。
	RemoveCredential func(context.Context, func(error))
	// Preview 读取已应用基线、捕获当前本地配置并生成远端合并预览；不提交远端。
	// passphrase 由调用方在回调返回后清理，宿主不得保存口令。
	Preview func(context.Context, []byte, func(error))
	// SetPreviewChoice 只更新当前预览的冲突选择，不提交远端或本地配置。
	SetPreviewChoice func(int, SyncPreviewChoice)
	// CommitPreview 按用户选择提交远端候选，再应用本地偏好并完成配套检查点。
	CommitPreview func(context.Context, []byte, []SyncPreviewChoice, func(error))
	// RotatePassphrase 认证并更换远端及本机口令，中断后可用原输入补齐本机配对。
	// 页面只在调用期间借出口令，后台任务须自行复制并在结束时清理。
	RotatePassphrase func(context.Context, []byte, []byte, func(error))
	// InspectRecovery 只核对待恢复现场。第二个口令可选，仅用于另一台设备换钥后的远端。
	InspectRecovery func(context.Context, []byte, []byte, func(SyncRecoveryObservation, error))
	// ApplyRecovery 在用户明确确认后，将仍与已提交候选一致的远端配置恢复到本机。
	ApplyRecovery func(context.Context, []byte, func(error))
	// DiscardRecovery 重新核对后仅放弃未确认且与远端不匹配的候选。
	DiscardRecovery func(context.Context, []byte, []byte, func(error))
	// CancelPreview 取消进行中的预览或丢弃已生成计划，并释放本地编辑屏障。
	CancelPreview func()
}

// CustomDataState 是自定义数据页的脱敏本机快照。
type CustomDataState struct {
	Ready   bool
	Busy    bool
	Problem string
	View    syncdata.View
}

// Clone 返回与宿主状态不共享可变切片的副本。
func (state CustomDataState) Clone() CustomDataState {
	state.View = state.View.Clone()
	return state
}

// CustomDataOptions 将自定义数据管理动作交给应用级 Store 所有者。
// State 只暴露秘密元数据，Secret 值只通过明确的 Create/Update 操作传入。
type CustomDataOptions struct {
	State         func() CustomDataState
	Load          func(context.Context, func(error))
	CreateCommand func(context.Context, string, syncdata.Command, func(error))
	UpdateCommand func(context.Context, string, syncdata.Command, func(error))
	DeleteCommand func(context.Context, string, string, func(error))
	CreateAlias   func(context.Context, string, syncdata.Alias, func(error))
	UpdateAlias   func(context.Context, string, syncdata.Alias, func(error))
	DeleteAlias   func(context.Context, string, string, func(error))
	CreateSecret  func(context.Context, string, syncdata.Secret, func(error))
	UpdateSecret  func(context.Context, string, syncdata.Secret, func(error))
	DeleteSecret  func(context.Context, string, string, func(error))
}

// InstallViewOptions 只传递安装展示快照和用户动作，不向窗口交付资源所有权。
// Import 使用内容首次创建的稳定 Scope，不能绑定到主题重绘的短命 Scope。
type InstallViewOptions struct {
	State  func() installflow.State
	Notice func() string
	// Import 将选择结果交给当前设置实例的 activate，不把独立窗结果转回主面板。
	Import func(*core.Scope, func())
	// Drop 接收 NSGo 桌面拖放的文件 URL，沿用当前设置实例的预览流程。
	Drop    func(*core.Scope, []string, func())
	Refresh func()
	Confirm func(revision uint64)
	Cancel  func()
	Touch   func()
	// LoadIcon 后台只读固定已安装记录的图标，返回规范 PNG data URI；nil 时使用分类图标。
	// 资源上下文取消离页请求，不开放禁用插件的代码运行权限，也不向界面交付文件句柄。
	LoadIcon func(context.Context, catalog.Record, core.ResourceInfo) (string, error)
	// SetEnabled 只传递用户看到的完整记录与目标值；后台拥有持久化及结果判定。
	SetEnabled func(catalog.Record, bool)
	// Open 只传递用户明确打开的已启用记录；宿主负责建立内嵌运行会话。
	Open func(catalog.Record)
	// Uninstall 只传递用户确认的完整记录与是否同时删除插件数据；宿主先结束该
	// 插件会话，后台再移除文件，并在删除数据时于卸载提交后清理 plugin-data。
	Uninstall func(catalog.Record, bool)
	// ClearData 只传递用户确认的完整记录；宿主先结束运行会话，再清除该插件的
	// 持久化数据，不卸载安装文件。nil 时管理页不显示该入口。
	ClearData func(catalog.Record)
	// CapabilityGrants 返回已授予和首次调用时待确认的能力。
	CapabilityGrants func(catalog.Record) PluginPermissions
	// SetCapabilityGrant 保存单个能力的授予状态；宿主负责持久化和错误提示。
	// 变更在该插件下次启动实例时生效，不改变已运行实例。
	SetCapabilityGrant func(catalog.Record, string, bool)
}

// MarketState 是官方插件市场页的只读展示快照。
//
// 它不包含下载路径、缓存文件或安装资源；Installing 是被下载条目的插件 ID。
type MarketState struct {
	Entries             []market.Entry
	FetchedAt           string
	Loading             bool
	Cached              bool
	ThirdPartyLoading   bool
	ThirdPartyCached    bool
	ThirdPartyFetchedAt string
	ThirdPartyError     string
	Error               string
	DownloadError       string
	DownloadErrorID     string
	Installing          string
}

// Refreshing 表示官方目录或第三方发现仍在刷新。
func (state MarketState) Refreshing() bool {
	return state.Loading || state.ThirdPartyLoading
}

// Clone 深复制条目切片，页面不会持有后台快照的共享底层数组。
func (state MarketState) Clone() MarketState {
	entries := make([]market.Entry, len(state.Entries))
	for index, entry := range state.Entries {
		entries[index] = entry.Clone()
	}
	state.Entries = entries

	return state
}

// AboutOptions 传递关于页的真实宿主版本与品牌图标，不混入插件目录更新状态。
type AboutOptions struct {
	Version      func() string
	Icon         *core.SVG
	StartedAt    time.Time
	CheckUpdates func()
	// LastPluginError 返回最近一次插件失败的固定文案（含错误码）；nil 或空值
	// 时不显示，避免把未发生的错误写进关于页或诊断导出。
	LastPluginError func() string
}

// MarketViewOptions 传递官方目录快照与用户动作；nil State 表示市场未接线。
// Refresh 由宿主在后台拉取目录，Install 只接收用户明确选择的条目。
type MarketViewOptions struct {
	State   func() MarketState
	Refresh func()
	Install func(market.Entry)
	// OpenURL 打开目录条目的公开仓库地址；nil 时仓库入口禁用，不由设置页
	// 自行联网或猜测可用浏览器通道。
	OpenURL func(string)
	// LoadIcon 在后台有界读取目录图标，返回规范 PNG data URI；nil 时使用内置图标。
	LoadIcon func(context.Context, string, core.ResourceInfo) (string, error)
}

// Options 由应用注入分组信号和安装动作；本包不反向依赖应用组合层。
// Section 属于应用作用域时，文件接收入口可切换已展示的设置分组。
type Options struct {
	// backup 只由本包组合层设置，让主题重绘复用同一备份任务所有者。
	backup         *backupUI
	Section        *core.Signal[string]
	Hotkey         HotkeyOptions
	LaunchAtLogin  LaunchAtLoginOptions
	PluginRecovery PluginRecoveryOptions
	AutoPaste      AutoPasteOptions
	PluginUpdates  PluginUpdateOptions
	Telemetry      TelemetryOptions
	SyncTarget     SyncTargetOptions
	CustomData     CustomDataOptions
	Plugins        InstallViewOptions
	Market         MarketViewOptions
	About          AboutOptions
	// ApplyPreferences 由正式宿主提供整份受检应用；nil 时独立视图沿用旧备份恢复路径。
	ApplyPreferences PreferenceApplier
	// Page 在同图不同窗口重挂时保留显式页面状态；不迁移 Holder、菜单或风险确认弹层。
	Page *PageState
	// OnDispose 由宿主管理视图转移及唯一设置会话的结束；nil 沿用销毁即取消。
	OnDispose func()
	// Activate 让系统选择器答复回到此设置实例；nil 使用宿主默认打开路径。
	Activate func()
	// Back 在设置内容仍存活时接收主面板转交的 Escape，用于关闭详情等内层页面。
	Back *BackHandler
	// TitleSearch 是标题栏搜索状态；宿主创建并挂载输入，nil 时标题栏不显示搜索。
	TitleSearch *titlesearch.Search
	// Size 返回正文可用大小；nil 使用设计尺寸。只约束正文，顶部栏由宿主绘制。
	Size func() core.Size
	// Visible 由宿主报告正文是否仍显示；Holder 脱离时只取消快捷键录入，不结束插件预览。
	// nil 沿用当前窗口可见性；分离后需使用独立窗口的可见状态，不能继续依赖主面板模式。
	Visible func() bool
}
