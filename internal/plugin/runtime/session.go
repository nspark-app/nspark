// Package runtime 为已安装的 .nspp bundle 提供宿主内部的原生 TSX 会话。
//
// 只接收已启用、固定事务的版本；支持清单声明并经用户授予的 plugin.storage、
// network、system.openURL、filesystem.read、filesystem.write、window.create/manage、
// process.launch、process.query 和 backgroundRunning，其余能力仍拒绝。
// 标题栏搜索 UI 桥按需绑定，不允许继承宿主的其它 Host 方法。
// 不提供启用或敏感授权。进程内运行与受限 capability 不是 OS 沙箱：NSGo 0.5.0 仍向
// 沙箱包暴露 WebView（宿主与下载受限，但仍允许 data:/blob:/about: 页面）、
// 全局字体注册和未限流的 console 日志，原生组件或字体解析漏洞仍可能影响宿主。
// 按产品 D-30 接受这些残余风险，只运行用户信任的插件，不据此声称可安全执行
// 任意不可信包，也不把本包描述为 OS 级隔离。
package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/pkg"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

var (
	// ErrInvalidContext 表示调用方没有提供会话的生命周期 context。
	ErrInvalidContext = errors.New("plugin runtime: context is required")
	// ErrInvalidOwner 表示正文没有可用的原生视图 Scope。
	ErrInvalidOwner = errors.New("plugin runtime: a live view scope is required")
	// ErrAlreadyMounted 表示同一会话已经绑定了正文，不能重复运行或跨 tree 搬移。
	ErrAlreadyMounted = errors.New("plugin runtime: session is already mounted")
	// ErrClosed 表示会话已关闭或正在关闭，不可重新挂载。
	ErrClosed = errors.New("plugin runtime: session is closed")
	// ErrInvalidReader 表示调用方没有提供可读取固定已安装版本的入口。
	ErrInvalidReader = errors.New("plugin runtime: a bundle reader is required")
	// ErrInvalidEntryMode 表示入口 code 与清单声明的运行模式不匹配。
	ErrInvalidEntryMode = errors.New("plugin runtime: entry mode is incompatible")
	// ErrStorageUnavailable 表示已授权插件没有可用的持久化存储依赖。
	ErrStorageUnavailable = errors.New("plugin runtime: plugin storage is unavailable")
	// ErrInvalidMigrationBundle 表示候选包不满足受控迁移会话的清单合同。
	ErrInvalidMigrationBundle = errors.New("plugin runtime: invalid migration bundle")
)

// BundleReader 只读转交已安装版本的加载；*install.Store 与应用安装器均可满足。
// 运行时不接受调用方自造的 Bundle、Record 或源码，也不持有 Store 的写入口。
type BundleReader interface {
	ReadBundle(ctx context.Context, id, expectedTransactionID string,
		policy install.BundlePolicy) (install.Bundle, error)
}

// CandidateBundleReader 只读取安装事务当前持有的候选包，不表示它已安装或已授权。
// Prepared 是本接口的唯一生产实现；迁移会话不接受普通 BundleReader。
type CandidateBundleReader interface {
	ReadCandidateBundle(ctx context.Context, policy install.BundlePolicy) (install.CandidateBundle, error)
}

const maxErrorSnapshotBytes = 4096

// openURLSchemes 是 system.openURL 可以交给系统默认处理程序的 scheme。
// 拒绝 file、javascript 等可能执行本地内容或脚本的协议。
var openURLSchemes = []string{"http", "https", "mailto"}

// errorSnapshot 故意不提供 Unwrap，只保留文本，不引用脚本异常或其运行时。
type errorSnapshot string

func (e errorSnapshot) Error() string { return string(e) }

// snapshotError 只保留标准取消 sentinel 或最多 4 KiB 的有效 UTF-8 文本。
// 清理无效字节也处理截断的尾部字符；Clone 避免小切片保留整段原始错误字符串。
func snapshotError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrClosed), errors.Is(err, tsx.ErrViewClosed):
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}

	message := err.Error()
	message = message[:min(len(message), maxErrorSnapshotBytes)]
	return errorSnapshot(strings.Clone(strings.ToValidUTF8(message, "")))
}

// Options 只配置安装入口的读取上限；正数与工程上界沿用 ReadBundle 的校验。
// 本模块的宿主兼容标记、空能力集合和运行限制不由插件或调用方扩大。
type Options struct {
	ManifestBytes int64
	BundleBytes   int64
	// Resources 读取当前已安装插件自身的包内文件；nil 时沿用 BundleReader 的实现。
	Resources ResourceReader
	// GrantedCapabilities 是宿主已授予的能力集合；nil 表示沿用安装确认的
	// 全部声明能力，非 nil（含空切片）则只按该集合放行。
	GrantedCapabilities []string
	// PendingCapabilities 只开放受确认约束的 Host 方法，不授予 NSGo 原生服务。
	PendingCapabilities []string
	// PolicyVersion 固定本会话所读取的插件授权策略代次。
	PolicyVersion     uint64
	ConfirmCapability ConfirmCapability
	// CapabilitiesChanged 在首次确认已更新当前会话授权后通知宿主，运行在调用方后台线程。
	CapabilitiesChanged func()
	// EntryCode 是本次打开的清单功能入口；为空时保持整包入口与空 Host。
	EntryCode string
	// EntryParams 是所选入口声明的静态参数，只读展示给插件。
	EntryParams map[string]string
	// EntryInput 是剪贴板内容匹配打开时交给插件的最小输入上下文。
	EntryInput *EntryInput
	// DynamicSearch 为 mainPush 隐藏会话启用动态搜索 Host。
	// 不能与 EntryCode、EntryParams 或 EntryInput 同时使用。
	DynamicSearch bool
	// RunWithoutUI 限定本次调用必须匹配清单 mode=none 的一次性入口。
	RunWithoutUI bool
	// Storage 提供按已安装插件 ID 解析的持久化空间。
	Storage PluginStorageProvider
}

// MigrationOptions 只配置受控迁移入口的候选内容读取上限。
// 迁移会话的入口、能力和运行限制由清单及宿主合同固定，不接受调用方扩大。
type MigrationOptions struct {
	ManifestBytes int64
	BundleBytes   int64
}

// PluginStorageProvider 只返回已安装插件自身的数据空间。
type PluginStorageProvider interface {
	PluginStorage(id string) (*pluginstorage.Plugin, error)
}

// Identity 是宿主绑定的只读身份；不从 JavaScript 参数取得，也不注入全局变量。
// PluginID、Version、TransactionID 来自实际安装记录，InstanceID 由宿主随机生成。
type Identity struct {
	PluginID      string
	InstanceID    string
	Version       string
	TransactionID string
}

// Phase 仅描述内部正文的生命周期，不代表窗口可见、隐藏或分离状态。
type Phase uint8

const (
	PhaseUnknown Phase = iota
	PhaseReady
	PhaseStarting
	PhaseRunning
	PhaseClosing
	PhaseClosed
)

// State 是并发安全的会话快照。Err 只供宿主诊断，脚本和自定义取消错误为有界文本，
// 不可原样展示或记录；正常关闭为 nil，标准 context 取消保留 errors.Is 语义。
type State struct {
	Phase Phase
	Err   error
}

// Session 只能由 New 创建，不应复制。Mount 在图线程调用一次；Close、State、
// Identity 和 Done 可从任意 goroutine 调用。Close 不等待图线程，Done 才确认回收。
//
// 生命周期 context 专属于本会话，故与 cancel 一起持有；不复用为后续请求 context。
// 没有常驻 worker、后台队列或轮询任务，只有一个可停止的 context 取消回调。
type Session struct {
	mu           sync.Mutex
	identity     Identity
	state        State
	source       string
	bundleSource string
	isMigration  bool
	life         context.Context
	cancel       context.CancelCauseFunc
	stop         func() bool
	done         chan struct{}
	isBound      bool

	// owner 只用于线程安全的 Post；Dispose 一律在其图线程执行。
	owner       *core.Scope
	view        *tsx.ViewRuntime
	titleSearch *titleSearchBridge
	// embeddedHidden 在首次渲染前也可能为真，例如安装目录读取期间面板已隐藏。
	embeddedHidden bool
	// dynamicSearch 只用于 mainPush 隐藏会话；与 titleSearch 互斥。
	dynamicSearch *dynamicSearchBridge
	// entry 持有当前入口信息，并在单例重入时向插件发送更新事件。
	entry   *entryBridge
	storage *storageBridge
	// capabilities 是会话当前已授予的清单能力；首次确认通过后只扩展当前会话。
	capabilities []string
	// filesystem 仅在普通会话具有文件能力时创建；动态搜索始终不开放文件访问。
	filesystem *filesystemBridge
	// random 为普通插件提供有上限的宿主安全随机数；隐藏搜索和迁移会话不开放。
	random *randomBridge
	// websocket 仅在普通会话声明并获得 network 能力后创建。
	websocket *websocketBridge
	// resources 只为普通已安装会话提供当前事务内的只读资源访问。
	resources *resourceBridge
	// windows 仅在普通会话具有 window.create/manage 能力时创建；动态搜索
	// 隐藏会话不能创建宿主窗口。
	windows *windowBridge
	// processes 仅在普通会话具有 process.launch 能力时创建；动态搜索
	// 隐藏会话不能启动辅助程序。
	processes *processBridge
}

func (s *Session) detachFilesystemHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	filesystem := s.filesystem
	s.mu.Unlock()
	filesystem.detach(host)
}

func (s *Session) detachWebsocketHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	websocket := s.websocket
	s.mu.Unlock()
	websocket.detach(host)
}

func (s *Session) detachRandomHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	random := s.random
	s.mu.Unlock()
	random.detach(host)
}

func (s *Session) detachResourceHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	resources := s.resources
	s.mu.Unlock()
	resources.detach(host)
}

func (s *Session) detachStorageHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	storage := s.storage
	s.mu.Unlock()
	storage.detach(host)
}

func (s *Session) detachProcessHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	processes := s.processes
	s.mu.Unlock()
	processes.detach(host)
}

func (s *Session) detachEntryHost(host *core.Host) {
	if s == nil {
		return
	}
	s.mu.Lock()
	entry := s.entry
	s.mu.Unlock()
	entry.detachHost(host)
}

// New 在调用线程读取固定版本但不执行代码，磁盘 I/O 应在图线程外调用。
// ctx 同时约束读取及随后会话的整个存活期，调用方不可在读取后立即取消它。
//
// 只允许内部安装兼容标记 1、NSGo 0.5.0 和已接线的能力声明；标记 1 不是
// 公开 Host API。
// 所有输入均经 BundleReader.ReadBundle，不接受调用方构造的 Bundle、Record 或源码。
func New(
	ctx context.Context,
	reader BundleReader,
	id, expectedTransactionID string,
	options Options,
) (*Session, error) {
	if ctx == nil {
		return nil, ErrInvalidContext
	}
	if reader == nil {
		return nil, ErrInvalidReader
	}
	if options.DynamicSearch && (options.EntryCode != "" || len(options.EntryParams) != 0 || options.EntryInput != nil) {
		return nil, ErrDynamicSearchOptions
	}
	if options.RunWithoutUI && (options.DynamicSearch || options.EntryCode == "") {
		return nil, ErrInvalidEntryMode
	}
	bundle, err := reader.ReadBundle(ctx, id, expectedTransactionID, install.BundlePolicy{
		ManifestBytes: options.ManifestBytes,
		BundleBytes:   options.BundleBytes,
		Host: manifest.Host{
			APIVersion: 1, NSGoVersion: "0.5.0", Capabilities: capability.Supported(),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("plugin runtime: read installed entry: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.EntryCode != "" {
		if bundle.Record.Manifest.IsDataMigrationEntry(options.EntryCode) {
			return nil, ErrInvalidEntryMode
		}
		found := false
		for _, entry := range bundle.Record.Manifest.Entries {
			if entry.Code == options.EntryCode {
				found = true
				if (entry.Mode == manifest.EntryModeNone) != options.RunWithoutUI {
					return nil, ErrInvalidEntryMode
				}
				break
			}
		}
		if !found {
			return nil, ErrInvalidEntryMode
		}
	}

	// 授予集是声明与用户授权的交集；nil 表示沿用安装确认的全部声明。
	granted := bundle.Record.Manifest.Capabilities
	if options.GrantedCapabilities != nil {
		granted = slices.DeleteFunc(slices.Clone(granted), func(name string) bool {
			return !slices.Contains(options.GrantedCapabilities, name)
		})
	}
	storageEnabled := !options.DynamicSearch && slices.Contains(granted, capability.Storage)
	var pluginData *pluginstorage.Plugin
	if storageEnabled {
		if options.Storage == nil {
			return nil, ErrStorageUnavailable
		}
		pluginData, err = options.Storage.PluginStorage(bundle.Record.Manifest.ID)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
		}
	}
	life, cancel := context.WithCancelCause(ctx)
	resourceReader := options.Resources
	if resourceReader == nil {
		resourceReader, _ = reader.(ResourceReader)
	}
	s := &Session{
		identity: Identity{
			PluginID: bundle.Record.Manifest.ID, InstanceID: rand.Text(),
			Version: bundle.Record.Manifest.Version, TransactionID: bundle.Record.TransactionID,
		},
		state: State{Phase: PhaseReady}, source: bundle.Source, bundleSource: bundle.Source,
		capabilities: granted,
		life:         life, cancel: cancel, done: make(chan struct{}),
	}
	if pluginData != nil {
		s.storage = newStorageBridge(life, pluginData)
	}
	gateOptions := options
	if confirm := options.ConfirmCapability; confirm != nil {
		gateOptions.ConfirmCapability = func(
			ctx context.Context,
			identity Identity,
			name string,
			policyVersion uint64,
		) (CapabilityDecision, error) {
			decision, err := confirm(ctx, identity, name, policyVersion)
			if decision != CapabilityGranted || err != nil || ctx.Err() != nil {
				return decision, err
			}
			s.mu.Lock()
			changed := s.state.Phase != PhaseClosing && s.state.Phase != PhaseClosed && !slices.Contains(s.capabilities, name)
			if changed {
				s.capabilities = append(s.capabilities, name)
			}
			s.mu.Unlock()
			if changed && options.CapabilitiesChanged != nil {
				options.CapabilitiesChanged()
			}
			return decision, nil
		}
	}
	gate, methods := newPermissionGate(s.identity, bundle.Record.Manifest.Capabilities, granted, gateOptions)
	if !options.DynamicSearch && resourceReader != nil && containsCapability(methods, capability.Resource) {
		s.resources = newResourceBridge(life, s.identity, resourceReader, options.ManifestBytes)
	}
	if !options.DynamicSearch && (slices.Contains(methods, capability.FilesystemRead) ||
		slices.Contains(methods, capability.FilesystemWrite)) {
		s.filesystem = newFilesystemBridge(life, methods)
		s.filesystem.gate = gate
	}
	if !options.DynamicSearch && slices.Contains(methods, capability.Network) {
		s.websocket = newWebsocketBridge(life)
	}
	if !options.DynamicSearch && slices.Contains(granted, capability.WindowCreateManage) {
		s.windows = newWindowBridge(s.identity.InstanceID, s)
	}
	queryEnabled := !options.DynamicSearch && slices.Contains(methods, capability.ProcessQuery)
	launchEnabled := !options.DynamicSearch && slices.Contains(methods, capability.ProcessLaunch)
	if launchEnabled || queryEnabled {
		s.processes = newProcessBridge(life, bundle.Root, bundle.Record.Manifest.Processes)
		s.processes.gate = gate
		s.processes.queryEnabled = queryEnabled
		s.processes.queryOnly = !launchEnabled
	}
	if options.DynamicSearch {
		s.dynamicSearch = newDynamicSearchBridge()
	} else if bundle.Record.Manifest.Singleton || options.EntryCode != "" || options.EntryInput != nil {
		canUpdate := bundle.Record.Manifest.Singleton && !options.RunWithoutUI
		s.entry = newEntryBridge(nil, options.EntryCode, options.EntryParams, options.EntryInput,
			canUpdate, options.RunWithoutUI)
	}
	stop := context.AfterFunc(life, func() { s.requestClose(context.Cause(life)) })
	s.mu.Lock()
	if s.state.Phase != PhaseClosed {
		s.stop = stop
		stop = nil
	}
	s.mu.Unlock()
	if stop != nil {
		stop()
	}

	return s, nil
}

// NewMigration 创建一次只运行候选清单数据迁移入口的无界面会话。
//
// 候选包必须来自当前安装事务的 Prepared；该方法不读取已安装版本，也不接受
// 调用方构造的源码或清单。会话只开放 plugin.storage 和入口完成通知，禁止网络、
// 文件系统、窗口、辅助程序及动态搜索；调用方必须等待 EntryCompleted 后再提交
// 代码与数据代次。ctx 同时控制候选读取和会话生命周期，超时应由安装事务传入。
func NewMigration(
	ctx context.Context,
	reader CandidateBundleReader,
	id string,
	storage *pluginstorage.Plugin,
	options MigrationOptions,
) (*Session, error) {
	if ctx == nil {
		return nil, ErrInvalidContext
	}
	if reader == nil {
		return nil, ErrInvalidReader
	}
	if storage == nil {
		return nil, ErrStorageUnavailable
	}
	candidate, err := reader.ReadCandidateBundle(ctx, install.BundlePolicy{
		ManifestBytes: options.ManifestBytes,
		BundleBytes:   options.BundleBytes,
		Host: manifest.Host{
			APIVersion: 1, NSGoVersion: "0.5.0", Capabilities: capability.Supported(),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("plugin runtime: read candidate migration entry: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if candidate.Manifest.ID != id || candidate.Manifest.DataMigrationEntry == "" ||
		!slices.Contains(candidate.Manifest.Capabilities, capability.Storage) {
		return nil, ErrInvalidMigrationBundle
	}
	entry, found := migrationEntry(candidate.Manifest)
	if !found || entry.Mode != manifest.EntryModeNone || entry.MainPush {
		return nil, ErrInvalidMigrationBundle
	}

	life, cancel := context.WithCancelCause(ctx)
	s := &Session{
		identity: Identity{
			PluginID: candidate.Manifest.ID, InstanceID: rand.Text(), Version: candidate.Manifest.Version,
		},
		state: State{Phase: PhaseReady}, source: candidate.Source, bundleSource: candidate.Source,
		isMigration: true, capabilities: []string{capability.Storage}, life: life,
		cancel: cancel, done: make(chan struct{}),
		storage: newMigrationStorageBridge(life, storage),
		entry:   newEntryBridge(nil, candidate.Manifest.DataMigrationEntry, nil, nil, false, true),
	}
	stop := context.AfterFunc(life, func() { s.requestClose(context.Cause(life)) })
	s.mu.Lock()
	if s.state.Phase != PhaseClosed {
		s.stop = stop
		stop = nil
	}
	s.mu.Unlock()
	if stop != nil {
		stop()
	}

	return s, nil
}

func migrationEntry(value manifest.Manifest) (manifest.Entry, bool) {
	for _, entry := range value.Entries {
		if entry.Code == value.DataMigrationEntry {
			return entry, true
		}
	}

	return manifest.Entry{}, false
}

// Identity 返回宿主身份的值复制，修改返回值不改变会话。
func (s *Session) Identity() Identity { return s.identity }

// GrantedCapabilities 返回实例实际持有的授权副本，包括本实例首次使用时确认的权限。
func (session *Session) GrantedCapabilities() []string {
	session.mu.Lock()
	defer session.mu.Unlock()
	return slices.Clone(session.capabilities)
}

// State 返回内部生命周期与错误的同步快照。
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// UpdateEntry 更新单例插件的当前入口，并向存活 TSX 会话发送版本化事件。
func (s *Session) UpdateEntry(code string, params map[string]string, input *EntryInput) error {
	if s == nil {
		return ErrClosed
	}
	s.mu.Lock()
	if s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return ErrClosed
	}
	bridge := s.entry
	s.mu.Unlock()

	return bridge.update(code, params, input)
}

// Done 在未挂载内容已丢弃，或图线程真正销毁正文及其运行时后关闭。
// 不可在图线程同步等待本通道，否则会阻止待执行的 Dispose。
func (s *Session) Done() <-chan struct{} { return s.done }

// EntryCompleted 返回一次性无界面入口的完成信号；其他会话返回 nil。
func (s *Session) EntryCompleted() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	bridge := s.entry
	s.mu.Unlock()
	return bridge.completedSignal()
}

// Mount 将会话绑定到一个视图 tree，返回同 tree 内的正文占位，不访问磁盘。
// 必须在图线程、稳定的宿主 Scope 下调用；一次会话最多挂载一次，不用于跨窗迁移。
// 不放置返回的 Node 不会执行脚本，但关闭/销毁 owner 仍会回收会话。
func (s *Session) Mount(cx *core.Scope) (core.Node, error) {
	if s == nil || s.done == nil {
		return nil, ErrClosed
	}
	if cx == nil || cx.Disposed() || !cx.HasTree() {
		return nil, ErrInvalidOwner
	}
	s.mu.Lock()
	if s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	if s.isBound {
		s.mu.Unlock()
		return nil, ErrAlreadyMounted
	}
	bridge := s.titleSearch
	s.mu.Unlock()
	if bridge != nil && !bridge.acceptsOwner(cx) {
		return nil, ErrInvalidTitleSearch
	}
	s.mu.Lock()
	if s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	if s.isBound {
		s.mu.Unlock()
		return nil, ErrAlreadyMounted
	}
	s.isBound = true
	if s.dynamicSearch == nil && !s.isMigration {
		s.random = newRandomBridge()
	}
	s.state.Phase = PhaseStarting
	s.mu.Unlock()

	// Child 默认归当前运行 owner，可能继承调用方所在的另一棵 tree；切换到
	// 传入的视图 scope，确保正文 owner 与宿主视图处于同一棵树。
	var owner *core.Scope
	cx.Run(func() { owner = cx.Child() })
	// Cleanup 在子树全部释放后完成确认；Holder 负责真正移除原生节点。
	owner.Run(func() { owner.Cleanup(s.finish) })
	holder := core.NewHolder(owner, func(body *core.Scope) core.Node {
		return core.Catch{
			Try: s.render,
			Fallback: func(_ *core.Scope, err error, _ func()) core.Node {
				s.requestClose(err)
				return nil
			},
		}
	})
	s.mu.Lock()
	s.owner = owner
	closing := s.state.Phase == PhaseClosing
	s.mu.Unlock()
	if closing {
		owner.Dispose()
	}

	return holder.Place(), nil
}

// render 只在首次放置正文时调用，Catch 将入口和子树错误收敛到当前会话。
func (s *Session) render(cx *core.Scope) core.Node {
	s.mu.Lock()
	if s.state.Phase != PhaseStarting {
		s.mu.Unlock()
		return nil
	}
	source, life, windows := s.source, s.life, s.windows
	manageTimers, hidden := s.managesEmbeddedTimers(), s.embeddedHidden
	s.source = ""
	s.mu.Unlock()

	if !s.isMigration {
		if err := s.migrateLegacyStorage(cx); err != nil {
			s.requestClose(err)
			return nil
		}
	}
	sandbox := s.sandbox(cx)
	if manageTimers {
		source = withEmbeddedTimers(source, hidden, sandbox.Limits.Timers)
	}
	if windows != nil {
		windows.attach(sandbox.Host, cx, desktop.CurrentWindow(cx))
	}
	content := tsx.Sandboxed(s.identity.PluginID+"/"+s.identity.InstanceID, source, sandbox)(cx)
	if life.Err() != nil {
		s.requestClose(context.Cause(life))
	}
	s.mu.Lock()
	if s.state.Phase == PhaseStarting && s.view != nil && !s.view.Stopped() {
		s.state.Phase = PhaseRunning
	}
	s.mu.Unlock()
	return content
}

// sandbox 显式切断 capability 与 Host 继承。运行限额沿用 NSGo 0.5.0 默认数值，
// 但使用独立值，不共享其可变全局配置；这些是工程保护，不是性能达标结论。
func (s *Session) sandbox(scopes ...*core.Scope) tsx.Sandbox {
	var cx *core.Scope
	if len(scopes) > 0 {
		cx = scopes[0]
	}
	s.mu.Lock()
	bridge := s.titleSearch
	dynamic := s.dynamicSearch
	entry := s.entry
	storage, filesystem, random, websocket, resources, windows, processes := s.storage, s.filesystem, s.random, s.websocket, s.resources, s.windows, s.processes
	granted := slices.Clone(s.capabilities)
	s.mu.Unlock()

	// 普通插件会话按授权开放网络与打开链接；动态搜索隐藏会话只保留查询 Host，
	// 即使清单声明了这些能力也不放行。
	var services pkg.Capabilities
	if dynamic == nil {
		services.Clipboard = capability.CanUseClipboard(granted)
		if slices.Contains(granted, capability.Network) {
			services.Network = &pkg.Network{Hosts: []string{"*"}}
		}
		if slices.Contains(granted, capability.OpenURL) {
			services.OpenURL = &pkg.OpenURL{Schemes: slices.Clone(openURLSchemes)}
		}
		if slices.Contains(granted, capability.FilesystemRead) {
			services.FS = &pkg.FS{Read: filesystemReadRoots()}
		}
	}
	sandbox := tsx.Sandbox{
		Capabilities: &services, Grant: &services,
		Modules: []string{"nspark/native"},
		Host:    nil, Storage: "", DisableStorage: true,
		Limits: &tsx.Limits{
			Load: 10 * time.Second, Call: 2 * time.Second, Harden: true,
			Nodes: 200_000, Timers: 10_000, Requests: 32, Sounds: 256,
			Body: 64 << 20, Memory: 64 << 20, Storage: 0,
		},
		OnViewRuntime: s.publishRuntime,
		OnStop: func(err error) {
			// Catch 释放失败分支时也会正常 Dispose；Fallback 只保存错误快照。
			if !errors.Is(err, tsx.ErrViewClosed) {
				s.requestClose(err)
			}
		},
	}
	if bridge != nil {
		sandbox.Host = bridge.host
		sandbox.Capabilities = bridge.capabilities()
		sandbox.Grant = bridge.capabilities()
	} else if dynamic != nil {
		capabilities := dynamic.capabilities()
		sandbox.Host = dynamic.host
		sandbox.Capabilities = capabilities
		sandbox.Grant = capabilities
	} else if entry != nil {
		sandbox.Host = entry.host
		sandbox.Capabilities = entry.capabilities()
		sandbox.Grant = entry.capabilities()
	}
	if dynamic == nil {
		if storage != nil || filesystem != nil || random != nil || websocket != nil || resources != nil || windows != nil || processes != nil {
			if sandbox.Host == nil {
				sandbox.Host = core.NewHost()
			}
			if storage != nil {
				storage.attach(sandbox.Host)
			}
			if filesystem != nil {
				if cx != nil {
					filesystem.attach(sandbox.Host, cx)
				}
			}
			if random != nil {
				random.attach(sandbox.Host)
			}
			if websocket != nil {
				websocket.attach(sandbox.Host)
			}
		}
		// Host 桥只列出自身方法；合并服务能力时各复制一份，避免改写桥或入口
		// 快照，也保留 Capabilities 与 Grant 互不共享可变值的既有约束。
		capabilities, grant := *sandbox.Capabilities, *sandbox.Capabilities
		capabilities.Network, capabilities.OpenURL = services.Network, services.OpenURL
		grant.Network, grant.OpenURL = services.Network, services.OpenURL
		capabilities.Clipboard, grant.Clipboard = services.Clipboard, services.Clipboard
		capabilities.FS, grant.FS = services.FS, services.FS
		if storage != nil {
			methods := storage.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		if filesystem != nil {
			methods := filesystem.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		if random != nil {
			methods := random.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		if websocket != nil {
			methods := websocket.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		if resources != nil {
			resources.attach(sandbox.Host)
			methods := resources.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		if windows != nil {
			methods := windows.methods()
			capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
			grant.Host = append(slices.Clone(grant.Host), methods...)
		}
		sandbox.Capabilities, sandbox.Grant = &capabilities, &grant
	}
	if processes != nil {
		if sandbox.Host == nil {
			sandbox.Host = core.NewHost()
		}
		processes.attach(sandbox.Host)
		capabilities, grant := *sandbox.Capabilities, *sandbox.Grant
		methods := processes.methods()
		capabilities.Host = append(slices.Clone(capabilities.Host), methods...)
		grant.Host = append(slices.Clone(grant.Host), methods...)
		sandbox.Capabilities, sandbox.Grant = &capabilities, &grant
	}
	return sandbox
}

// filesystemReadRoots 返回 Windows 首发阶段交给 NSGo 媒体资源读取的根目录。
// 通用文件 Host API 仍由 filesystemBridge 提供，二者权限和用途不同。
func filesystemReadRoots() []string {
	roots := make([]string, 0, 26)
	for drive := 'A'; drive <= 'Z'; drive++ {
		roots = append(roots, string(drive)+`:\`)
	}
	return roots
}

// publishRuntime 在入口执行前登记句柄，补上取消先于句柄发布的交错。
func (s *Session) publishRuntime(view *tsx.ViewRuntime) {
	s.mu.Lock()
	if s.state.Phase != PhaseClosed {
		s.view = view
	}
	closing := s.state.Phase == PhaseClosing || s.state.Phase == PhaseClosed
	reason, life := s.state.Err, s.life
	s.mu.Unlock()
	if life != nil && life.Err() != nil {
		reason = context.Cause(life)
		s.requestClose(reason)
		closing = true
	}
	if closing {
		view.Interrupt(stopReason(reason))
	}
}

// Close 请求正常关闭，幂等且不等待图线程。中断 JS 后仍必须 Dispose owner；
// 调用方通过 Done 确认完成，不能把 Close 返回当成资源已释放。
func (s *Session) Close() {
	if s != nil && s.done != nil {
		s.requestClose(nil)
	}
}

// requestClose 只同步生命周期及句柄，错误取文、中断、取消和投递均在锁外。
func (s *Session) requestClose(reason error) {
	s.mu.Lock()
	if s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return
	}
	needsDiagnostic := s.state.Err == nil
	s.mu.Unlock()

	var diagnostic error
	if needsDiagnostic {
		diagnostic = snapshotError(reason)
	}
	s.mu.Lock()
	if s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return
	}
	if s.state.Err == nil {
		s.state.Err = diagnostic
	}
	if s.state.Phase == PhaseClosing {
		s.mu.Unlock()
		return
	}
	s.state.Phase = PhaseClosing
	owner, view, bound, cancel := s.owner, s.view, s.isBound, s.cancel
	bridge := s.titleSearch
	dynamic := s.dynamicSearch
	entry := s.entry
	storage := s.storage
	filesystem := s.filesystem
	random := s.random
	websocket := s.websocket
	resources := s.resources
	windows := s.windows
	processes := s.processes
	s.mu.Unlock()

	bridge.close()
	if dynamic != nil {
		dynamic.close()
	}
	entry.close()
	storage.close()
	filesystem.close()
	random.close()
	websocket.close()
	resources.close()
	windows.close()
	processes.close()
	cause := diagnostic
	if cause == nil {
		cause = ErrClosed
	}
	cancel(cause)
	if view != nil {
		view.Interrupt(stopReason(reason))
	}
	if owner != nil {
		owner.Post(owner.Dispose)
	} else if !bound {
		// 未绑定图资源时无需等待图线程，直接丢弃尚未执行的源码。
		s.finish()
	}
}

// stopReason 仅把主动关闭映射为 TSX 的正常 Dispose 原因，其余保留原始错误。
func stopReason(reason error) error {
	if reason == nil || errors.Is(reason, ErrClosed) {
		return tsx.ErrViewClosed
	}
	return reason
}

// finish 在 owner 的末尾清理（或从未绑定时）发布终态并断开会话引用。
func (s *Session) finish() {
	s.mu.Lock()
	if s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return
	}
	life, needsDiagnostic := s.life, s.state.Err == nil
	s.mu.Unlock()

	var diagnostic error
	if needsDiagnostic {
		diagnostic = snapshotError(context.Cause(life))
	}
	s.mu.Lock()
	if s.state.Phase == PhaseClosed {
		s.mu.Unlock()
		return
	}
	if s.state.Err == nil {
		s.state.Err = diagnostic
	}
	s.state.Phase = PhaseClosed
	s.owner, s.view, s.source, s.bundleSource = nil, nil, "", ""
	stop, cancel, bridge := s.stop, s.cancel, s.titleSearch
	dynamic := s.dynamicSearch
	entry := s.entry
	storage := s.storage
	filesystem := s.filesystem
	random := s.random
	websocket := s.websocket
	resources := s.resources
	windows := s.windows
	processes := s.processes
	s.life, s.cancel, s.stop, s.titleSearch, s.dynamicSearch, s.entry, s.storage, s.filesystem, s.random, s.websocket, s.resources, s.windows, s.processes =
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	s.mu.Unlock()

	bridge.close()
	if dynamic != nil {
		dynamic.close()
	}
	entry.close()
	storage.close()
	filesystem.close()
	random.close()
	websocket.close()
	resources.close()
	windows.close()
	processes.close()
	if stop != nil {
		stop()
	}
	// owner 可在未调用 Close 时销毁；仍须解除派生 context 与父级的关联。
	cancel(ErrClosed)
	close(s.done)
}
