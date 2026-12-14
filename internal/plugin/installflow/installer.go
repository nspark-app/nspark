package installflow

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

const (
	// operationTimeoutDefault 是单次准备、提交或启用状态更改的后台期限。
	operationTimeoutDefault = 30 * time.Second
	// previewIdleDefault 是一次预览没有触摸时允许保留的期限。
	previewIdleDefault = 10 * time.Minute
)

// pluginWorkerCommandKind 是应用动作交给后台线程执行的种类。
type pluginWorkerCommandKind uint8

const (
	pluginWorkerCommandRefresh pluginWorkerCommandKind = iota
	pluginWorkerCommandPrepare
	pluginWorkerCommandConfirm
	pluginWorkerCommandSetEnabled
	pluginWorkerCommandUninstall
	pluginWorkerCommandClearData
)

// pluginWorkerCommand 是一次非阻塞动作；epoch 用于在用户取消后丢弃尚未开始的命令。
type pluginWorkerCommand struct {
	kind     pluginWorkerCommandKind
	filename string
	expected catalog.Record
	enabled  bool
	// deleteData 表示卸载成功后同时删除 plugin-data/<id>；默认 false 保留数据。
	deleteData bool
	epoch      uint64
	// 市场安装的期望身份；为空表示本地导入，不核对目录条目。
	expectedID      string
	expectedVersion string
	source          catalog.Source
}

// pluginWorkerCancel 只标识要清理的操作代次，不传递 Session 或其它资源 owner。
// 旧请求晚于新导入到达时，不得作用于新代次的会话。
type pluginWorkerCancel struct {
	epoch uint64
}

// pluginWorkerTimer 管理预览闲置期限，只由后台 worker goroutine 访问。
//
// 停止后 channel 返回 nil，使 select 不会读到已停止定时器的旧值；重置前先
// 排空可能已就绪的通知，避免把旧期限误当成新期限。
type pluginWorkerTimer struct {
	timer  *time.Timer
	active bool
}

// newPluginWorkerTimer 返回一个已停止的定时器。
func newPluginWorkerTimer() *pluginWorkerTimer {
	timer := time.NewTimer(time.Hour)
	timer.Stop()

	return &pluginWorkerTimer{timer: timer}
}

// channel 返回当前可等待的定时器通道；未启用预览期限时为 nil。
func (t *pluginWorkerTimer) channel() <-chan time.Time {
	if !t.active {
		return nil
	}

	return t.timer.C
}

// start 从当前时刻重新计时。
func (t *pluginWorkerTimer) start(d time.Duration) {
	if d <= 0 {
		d = previewIdleDefault
	}
	if !t.timer.Stop() {
		select {
		case <-t.timer.C:
		default:
		}
	}
	t.timer.Reset(d)
	t.active = true
}

// stop 停用并排空定时器。
func (t *pluginWorkerTimer) stop() {
	if !t.timer.Stop() {
		select {
		case <-t.timer.C:
		default:
		}
	}
	t.active = false
}

// fired 标记定时器已经触发；通道已被 select 消费，无需再次排空。
func (t *pluginWorkerTimer) fired() {
	t.active = false
}

// Installer 是应用拥有的串行本地安装后台路径。
//
// 后台 goroutine 存活时独占 Store 与唯一 Session；退出后仅允许 Close 串行
// 重试尚未释放的 Session，不重启 worker 或接收新安装。图线程只接收深复制
// 快照和固定中文错误原因。方法通过短 mutex 预留一个待处理动作，缓存容量为
// 1，忙碌或已有预览时拒绝另一包，不建立无界队列。它不执行插件、不授予能力，
// 也不把安装根或 Host API 1 描述成新的公开协议。
type Installer struct {
	baseCtx context.Context
	cancel  context.CancelFunc
	dataDir string
	options Options
	publish func(State)

	// commands、touches、cancels 都是单槽信号，不用于传递资源 owner。
	commands chan pluginWorkerCommand
	touches  chan struct{}
	cancels  chan pluginWorkerCancel
	done     chan struct{}

	closeOnce sync.Once
	// closeMu 串行化退出后的清理重试；等待 done 后不再与 worker 操作资源。
	closeMu sync.Mutex

	mu              sync.Mutex
	state           State
	store           *install.Store
	missingResource *install.MissingResourceError
	// session 是唯一预览或清理失败后仍需重试 Close 的 owner；epoch 固定为准备时的代次。
	session      *install.Session
	sessionEpoch uint64
	// pending 表示已预留的命令尚未完成，保证最多一个待处理动作。
	pending bool
	// snapshotLeases 阻止同步预览期间改变安装清单；取消预览仍不受影响。
	snapshotLeases int
	closed         bool
	// blocked 表示提交结果不确定或收尾失败，需要重启恢复，禁止后续写入。
	blocked      bool
	activeCancel context.CancelFunc
	activeEpoch  uint64
	cancelEpoch  uint64
	closeErr     error
	// 退出后的可重试会话错误与不可重试的句柄关闭错误分别保存，避免互相覆盖。
	sessionCloseErr error
	storeCloseErr   error

	// 期限按实例保存，测试可以注入短期限；读取和写入都受 mu 保护。
	operationTimeout time.Duration
	previewIdle      time.Duration

	// 测试注入的资源关闭步骤；nil 时使用真实 Close。只在单次测试中替换。
	sessionCloser func(*install.Session) error
	storeCloser   func(*install.Store) error
	// 测试注入卸载后清理故障；nil 时使用真实 Store 方法。
	removePluginDataForTest func(context.Context, string) error
	removePluginTempForTest func(context.Context, string) error
	// operationHookForTest 在通过取消版本检查后、登记 active cancel 前调用，
	// 用于稳定复现 Cancel 与操作登记之间的时序；生产环境保持 nil。
	operationHookForTest func()
	// prepareResultHookForTest 在 PrepareSession 成功后、登记 Session 前调用，
	// 用于稳定覆盖资源返回与取消代次检查之间的交错；生产环境保持 nil。
	prepareResultHookForTest func(*install.Session)
}

// New 创建后台安装路径；构造阶段不访问磁盘。
//
// Policy 的 Host.Capabilities 会被独立复制，调用方之后修改自己的切片不会
// 改变已注入的兼容基线。未配置 OpenStore 时初始状态明确为不可用。
func New(ctx context.Context, dataDir string, options Options,
	publish func(State),
) *Installer {
	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx, cancel := context.WithCancel(ctx)
	options.Policy.Host.Capabilities = slices.Clone(options.Policy.Host.Capabilities)

	installer := &Installer{
		baseCtx:          baseCtx,
		cancel:           cancel,
		dataDir:          dataDir,
		options:          options,
		publish:          publish,
		commands:         make(chan pluginWorkerCommand, 1),
		touches:          make(chan struct{}, 1),
		cancels:          make(chan pluginWorkerCancel, 1),
		done:             make(chan struct{}),
		operationTimeout: operationTimeoutDefault,
		previewIdle:      previewIdleDefault,
	}
	installer.state.Phase = Idle
	if options.OpenStore == nil {
		installer.state.Phase = Unavailable
		installer.state.Message = MessageInstallConfig
	}

	go installer.run()

	return installer
}

// Refresh 请求重新读取安装根列表；首次读取时才打开 Store。
func (p *Installer) Refresh() error {
	p.mu.Lock()
	if err := p.admitLocked(); err != nil {
		p.mu.Unlock()

		return err
	}
	if p.pending {
		p.mu.Unlock()

		return ErrBusy
	}
	p.pending = true
	p.state.EnabledResult = nil
	command := pluginWorkerCommand{kind: pluginWorkerCommandRefresh, epoch: p.cancelEpoch}
	p.mu.Unlock()

	return p.submit(command)
}

// Prepare 请求准备一个本地 .nspp 包；忙碌或已有预览时立即拒绝。
func (p *Installer) Prepare(filename string) error {
	return p.prepare(filename, "", "", catalog.Source{})
}

// PrepareExpected 只准备与市场目录条目 ID/版本一致的包。
//
// 身份在清单解析完成后、预览发布前核对；不一致时关闭本次会话并拒绝预览。
func (p *Installer) PrepareExpected(filename, expectedID, expectedVersion string) error {
	return p.PrepareExpectedFromSource(filename, expectedID, expectedVersion, catalog.Source{})
}

// PrepareExpectedFromSource 准备与市场条目身份一致且来源已由宿主确认的包。
//
// source 为空时按本地导入处理；非空来源必须是官方或第三方仓库，提交记录
// 会持久化该来源。来源不从包内清单推断，避免伪造清单改变信任标签。
func (p *Installer) PrepareExpectedFromSource(filename, expectedID, expectedVersion string,
	source catalog.Source,
) error {
	if expectedID == "" || expectedVersion == "" {
		return ErrIdentityMismatch
	}

	return p.prepare(filename, expectedID, expectedVersion, source)
}

// prepare 是本地导入与市场安装共用的预留与排队路径。
func (p *Installer) prepare(filename, expectedID, expectedVersion string, source catalog.Source) error {
	p.mu.Lock()
	if err := p.admitLocked(); err != nil {
		p.mu.Unlock()

		return err
	}
	// 安装根打开失败后保持不可用；刷新列表可以重试，但接收新包不自动重试。
	if p.state.Phase == Unavailable || p.state.Phase == Closed {
		p.mu.Unlock()

		return ErrUnavailable
	}
	if p.pending || p.session != nil || p.state.Busy() ||
		p.state.Phase == CleanupFailed {
		p.mu.Unlock()

		return ErrBusy
	}
	p.pending = true
	p.state.EnabledResult = nil
	command := pluginWorkerCommand{
		kind:            pluginWorkerCommandPrepare,
		filename:        filename,
		epoch:           p.cancelEpoch,
		expectedID:      expectedID,
		expectedVersion: expectedVersion,
		source:          source,
	}
	p.mu.Unlock()

	return p.submit(command)
}

// Confirm 只允许确认当前预览；重复或忙碌输入不会替换已有所有权。
func (p *Installer) Confirm() error {
	return p.confirm(nil)
}

// ConfirmPreview 只接受用户实际看到的那次预览，迟到的确认不能提交下一份包。
func (p *Installer) ConfirmPreview(revision uint64) error {
	return p.confirm(&revision)
}

func (p *Installer) confirm(revision *uint64) error {
	p.mu.Lock()
	if err := p.baseCtx.Err(); err != nil {
		p.mu.Unlock()

		return err
	}
	if p.closed {
		p.mu.Unlock()

		return ErrUnavailable
	}
	if p.blocked {
		p.mu.Unlock()

		return ErrUnavailable
	}
	if p.pending {
		p.mu.Unlock()

		return ErrBusy
	}
	if p.snapshotLeases > 0 {
		p.mu.Unlock()

		return ErrBusy
	}
	// Cancel 已递增代次但 worker 可能尚未消费清理请求；旧预览不能在新代次确认。
	if p.session == nil || p.state.Phase != Previewing || p.sessionEpoch != p.cancelEpoch ||
		(revision != nil && p.state.Revision != *revision) {
		p.mu.Unlock()

		return ErrNoPreview
	}
	p.pending = true
	p.state.EnabledResult = nil
	command := pluginWorkerCommand{kind: pluginWorkerCommandConfirm, epoch: p.cancelEpoch}
	p.mu.Unlock()

	return p.submit(command)
}

// Cancel 直接取消正在执行的操作，并唤醒 worker 释放预览或重试清理。
//
// 它不经过普通命令槽，因此忙碌时也能立即取消 active context；epoch 递增让
// 尚未开始的命令作废。清理请求绑定原操作或会话代次，不能误关随后新建的预览。
// 已到达提交点的确认不会被隐藏，worker 按实际 CommitResult 发布成功结果。
func (p *Installer) Cancel() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()

		return nil
	}
	active := p.activeCancel
	target := p.activeEpoch
	needsCleanup := p.session != nil
	if needsCleanup {
		// 刷新/确认与预览可以跨多个取消版本，清理必须仍指向原 Session。
		target = p.sessionEpoch
	}
	p.cancelEpoch++
	if active != nil || needsCleanup {
		// 发送方在同一把锁下用最新目标替换单槽旧请求，避免旧信号占槽丢掉新取消。
		select {
		case <-p.cancels:
		default:
		}
		p.cancels <- pluginWorkerCancel{epoch: target}
	}
	p.mu.Unlock()

	if active != nil {
		active()
	}

	return nil
}

// Touch 非阻塞续期当前预览；没有预览或已有待处理触摸时静默合并。
func (p *Installer) Touch() {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return
	}

	select {
	case p.touches <- struct{}{}:
	default:
	}
}

// Snapshot 返回深复制的展示快照，不包含 Store/Session owner。
func (p *Installer) Snapshot() State {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.state.Clone()
}

// ReadBundle 在安装器仍持有 Store 时只读转交固定版本的加载，不执行包内容。
//
// 它不隐式打开安装根：首次列表刷新尚未完成或安装器已关闭时明确不可用。
// Store 的串行令牌保证与提交、恢复和关闭互斥；并发 Close 只会得到关闭错误。
func (p *Installer) ReadBundle(ctx context.Context, id, expectedTransactionID string,
	policy install.BundlePolicy,
) (install.Bundle, error) {
	p.mu.Lock()
	store, closed := p.store, p.closed
	p.mu.Unlock()
	if closed || store == nil {
		return install.Bundle{}, ErrUnavailable
	}

	return store.ReadBundle(ctx, id, expectedTransactionID, policy)
}

// ReadResource 在安装器仍持有 Store 时只读转交固定版本内的资源，不执行包内容。
// 它沿用 ReadBundle 的 Store 生命周期边界，调用方只能读取已安装事务中的路径。
func (p *Installer) ReadResource(ctx context.Context, id, expectedTransactionID, resourcePath string,
	policy install.ResourcePolicy,
) (install.Resource, error) {
	p.mu.Lock()
	store, closed := p.store, p.closed
	p.mu.Unlock()
	if closed || store == nil {
		return install.Resource{}, ErrUnavailable
	}

	return store.ReadResource(ctx, id, expectedTransactionID, resourcePath, policy)
}

// PluginStorage 返回已打开安装 Store 中的持久化空间，不会自行打开或创建安装根。
func (p *Installer) PluginStorage(id string) (*pluginstorage.Plugin, error) {
	p.mu.Lock()
	store, closed := p.store, p.closed
	p.mu.Unlock()
	if closed || store == nil {
		return nil, ErrUnavailable
	}
	return store.PluginStorage(id)
}

// Close 取消后台工作、等待 worker 退出并返回实际清理错误。
// 首次观察到退出结果时如实返回错误；后续调用可串行重试仍持有的 Session。
// Store 的句柄关闭错误不自动重试，也不会因 Session 后续释放而被抹去。
func (p *Installer) Close() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()

	first := false
	p.closeOnce.Do(func() {
		first = true
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		p.cancel()
	})
	<-p.done

	p.mu.Lock()
	session := p.session
	p.mu.Unlock()
	if !first && session != nil {
		// worker 已退出，资源所有权只在受 closeMu 保护的调用间转交。
		err := p.closeSession(session)
		p.mu.Lock()
		if err == nil {
			p.session = nil
			p.sessionEpoch = 0
		}
		p.sessionCloseErr = err
		p.closeErr = errors.Join(p.sessionCloseErr, p.storeCloseErr)
		p.state.Error = p.closeErr != nil
		p.mu.Unlock()
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.closeErr
}

// admitLocked 检查通用接收条件；调用方必须持有 p.mu。
func (p *Installer) admitLocked() error {
	// 先报告根 context 的取消；预取消的实例可能已经退出并标记 closed。
	if err := p.baseCtx.Err(); err != nil {
		return err
	}
	if p.closed {
		return ErrUnavailable
	}
	if p.blocked {
		return ErrUnavailable
	}
	if p.snapshotLeases > 0 {
		return ErrBusy
	}
	if p.options.OpenStore == nil {
		return ErrUnavailable
	}

	return nil
}

// submit 把已预留的命令放入单槽；放入失败时回滚预留。
func (p *Installer) submit(command pluginWorkerCommand) error {
	select {
	case p.commands <- command:
		return nil
	default:
		p.mu.Lock()
		p.pending = false
		p.mu.Unlock()

		return ErrBusy
	}
}

// setSessionCloserForTest 只替换本实例的会话清理步骤。
func (p *Installer) setSessionCloserForTest(closer func(*install.Session) error) {
	p.mu.Lock()
	p.sessionCloser = closer
	p.mu.Unlock()
}

// setStoreCloserForTest 只替换本实例的 Store 关闭步骤。
func (p *Installer) setStoreCloserForTest(closer func(*install.Store) error) {
	p.mu.Lock()
	p.storeCloser = closer
	p.mu.Unlock()
}

// setOperationHookForTest 安装单次操作开始前的时序钩子。
//
// 钩子在持有 p.mu 时执行，不能回调本实例方法；测试只应通过 channel 与其它
// goroutine 同步，避免与状态锁形成环。
func (p *Installer) setOperationHookForTest(hook func()) {
	p.mu.Lock()
	p.operationHookForTest = hook
	p.mu.Unlock()
}

// setPrepareResultHookForTest 安装 Session 返回与 owner 登记之间的测试钩子。
func (p *Installer) setPrepareResultHookForTest(hook func(*install.Session)) {
	p.mu.Lock()
	p.prepareResultHookForTest = hook
	p.mu.Unlock()
}

// setDurationsForTest 注入单次操作的短期限，不修改包级默认值。
func (p *Installer) setDurationsForTest(operation, preview time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if operation > 0 {
		p.operationTimeout = operation
	}
	if preview > 0 {
		p.previewIdle = preview
	}
}

// durations 返回受锁保护的当前期限。
func (p *Installer) durations() (time.Duration, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.operationTimeout, p.previewIdle
}

// closeSession 执行一次会话清理，允许测试注入单次故障。
func (p *Installer) closeSession(session *install.Session) error {
	p.mu.Lock()
	closer := p.sessionCloser
	p.mu.Unlock()
	if closer != nil {
		return closer(session)
	}

	return session.Close()
}

// closeStore 执行一次 Store 关闭，允许测试注入单次故障。
func (p *Installer) closeStore(store *install.Store) error {
	p.mu.Lock()
	closer := p.storeCloser
	p.mu.Unlock()
	if closer != nil {
		return closer(store)
	}

	return store.Close()
}

// ensureStore 只在第一次刷新或准备时打开 Store；失败保留 nil 供刷新重试。
func (p *Installer) ensureStore(ctx context.Context) error {
	if p.store != nil {
		return nil
	}
	open := p.options.OpenStore
	if open == nil {
		return ErrUnavailable
	}

	store, err := open(ctx, p.dataDir)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.missingResource = nil
	p.state.MissingResource = nil
	if err != nil {
		if missing, ok := errors.AsType[*install.MissingResourceError](err); ok {
			p.missingResource = missing
			record := missing.Record()
			p.state.MissingResource = &record
		}
		return err
	}
	// 首次打开安装根时先保存独立记录快照，避免启动刷新与文件交付交错时丢失已安装目录。
	// 与公开动作的接收检查共用 mu；磁盘打开仍只在 worker 执行。
	p.store = store
	p.state.Records = store.Snapshot()

	return nil
}

// storeSnapshot 读取 Store 的内存快照；不访问磁盘，也不等待后台 I/O。
func (p *Installer) storeSnapshot() []catalog.Record {
	if p.store == nil {
		return nil
	}

	return p.store.Snapshot()
}

// publishState 在锁内生成完整深复制并递增 Revision，解锁后再调用回调。
func (p *Installer) publishState() {
	p.mu.Lock()
	p.state.Revision++
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()

	if publish != nil {
		publish(snapshot)
	}
}

// run 是唯一的后台执行循环；退出前回收本实例资源。
func (p *Installer) run() {
	defer close(p.done)

	timer := newPluginWorkerTimer()
	defer timer.stop()

	for {
		if p.baseCtx.Err() != nil {
			p.shutdown()

			return
		}

		select {
		case <-p.baseCtx.Done():
			p.shutdown()

			return
		case <-timer.channel():
			p.handlePreviewTimeout(timer)
		case command := <-p.commands:
			if p.baseCtx.Err() != nil {
				p.shutdown()

				return
			}
			p.handleCommand(command, timer)
		case <-p.touches:
			p.handleTouch(timer)
		case request := <-p.cancels:
			p.handleCancel(request, timer)
		}
	}
}

// shutdown 尝试释放 Session，再关闭 Store；失败的 Session 保留原 owner 和
// 代次，交给 worker 退出后的 Close 重试，不把未提交暂存说成可由事务恢复。
func (p *Installer) shutdown() {
	p.mu.Lock()
	session := p.session
	store := p.store
	p.store = nil
	p.activeCancel = nil
	p.activeEpoch = 0
	p.closed = true
	p.mu.Unlock()

	var sessionErr, storeErr error
	if session != nil {
		sessionErr = p.closeSession(session)
	}
	if store != nil {
		storeErr = p.closeStore(store)
	}

	p.mu.Lock()
	if sessionErr == nil {
		p.session = nil
		p.sessionEpoch = 0
	}
	p.sessionCloseErr = sessionErr
	p.storeCloseErr = storeErr
	p.closeErr = errors.Join(sessionErr, storeErr)
	p.state.Phase = Closed
	p.state.Preview = nil
	p.state.Message = ""
	p.state.Error = p.closeErr != nil
	p.pending = false
	p.mu.Unlock()
}

// handleCommand 在同一把锁内核对取消版本、建立操作 context 并登记 active cancel。
//
// 这样 Cancel 要么在登记前递增 epoch 使命令作废，要么在登记后拿到可取消的
// context，不存在既看不到取消又继续执行的窗口。
func (p *Installer) handleCommand(command pluginWorkerCommand, timer *pluginWorkerTimer) {
	p.mu.Lock()
	if command.epoch != p.cancelEpoch {
		p.mu.Unlock()
		p.abortCommand(command)

		return
	}
	if p.operationHookForTest != nil {
		p.operationHookForTest()
	}
	p.state.EnabledResult = nil
	ctx, cancel := context.WithTimeout(p.baseCtx, p.operationTimeout)
	p.activeCancel = cancel
	p.activeEpoch = command.epoch
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.activeCancel = nil
		p.activeEpoch = 0
		p.mu.Unlock()
		cancel()
	}()

	switch command.kind {
	case pluginWorkerCommandRefresh:
		p.handleRefresh(ctx)
	case pluginWorkerCommandPrepare:
		p.handlePrepare(ctx, command, timer)
	case pluginWorkerCommandConfirm:
		p.handleConfirm(ctx, timer)
	case pluginWorkerCommandSetEnabled:
		p.handleSetEnabled(ctx, command.expected, command.enabled)
	case pluginWorkerCommandUninstall:
		p.handleUninstall(ctx, command.expected, command.deleteData)
	case pluginWorkerCommandClearData:
		p.handleClearData(ctx, command.expected)
	}
}

// abortCommand 丢弃尚未开始的命令；已有的预览由取消信号负责关闭。
func (p *Installer) abortCommand(command pluginWorkerCommand) {
	p.mu.Lock()
	p.pending = false
	changed := false
	if command.kind == pluginWorkerCommandSetEnabled {
		p.state.Phase = Idle
		p.state.EnabledResult = nil
		p.state.Message = MessageEnabledCanceled
		p.state.Error = false
		changed = true
	}
	if command.kind == pluginWorkerCommandUninstall {
		p.state.Phase = p.uninstallReturnPhase()
		p.state.EnabledResult = nil
		p.state.Message = MessageUninstallCanceled
		p.state.Error = false
		changed = true
	}
	if command.kind == pluginWorkerCommandClearData {
		p.state.Phase = Idle
		p.state.EnabledResult = nil
		p.state.Message = MessageDataClearCanceled
		p.state.Error = false
		changed = true
	}
	// Confirm 仍保持 preview 阶段，并保留会话 owner，由取消信号统一关闭。
	if command.kind != pluginWorkerCommandConfirm &&
		(p.state.Phase == Opening || p.state.Phase == Preparing) {
		p.state.Phase = Idle
		p.state.Message = MessageCanceled
		p.state.Error = false
		changed = true
	}
	p.mu.Unlock()

	if changed {
		p.publishState()
	}
}

// handleRefresh 读取真实 Store 快照；已有预览时只更新列表，不打断预览。
func (p *Installer) handleRefresh(ctx context.Context) {
	p.mu.Lock()
	hasSession := p.session != nil
	blocked := p.blocked
	if blocked {
		p.state.Phase = Unavailable
		p.state.Message = MessageUncertain
		p.state.Error = true
		p.state.RecoveryRequired = true
		p.pending = false
		p.mu.Unlock()
		p.publishState()

		return
	}
	if !hasSession {
		p.state.Phase = Opening
		p.state.Message = ""
		p.state.Error = false
	}
	p.mu.Unlock()
	if !hasSession {
		p.publishState()
	}

	if err := p.ensureStore(ctx); err != nil {
		p.finishFailure(err, hasSession)

		return
	}
	cleanupMessage, cleanupErr := p.retryUninstallCleanup(ctx)

	records := p.storeSnapshot()
	p.mu.Lock()
	p.state.Records = records
	p.state.Revision++
	switch {
	case cleanupErr != nil:
		p.blocked = true
		p.state.Phase = Unavailable
		p.state.Message = MessageUninstallRecovery
		p.state.Error = true
		p.state.RecoveryRequired = true
	case cleanupMessage != "":
		p.state.Message = cleanupMessage
		p.state.Error = true
		p.state.uninstallRevision = p.state.Revision
	case !hasSession || p.state.Message == MessageUninstallDataFailed ||
		p.state.Message == MessageUninstallTempFailed ||
		p.state.Message == MessageUninstallHostCleanupFailed:
		p.state.Message = ""
		p.state.Error = false
	}
	if !hasSession && cleanupErr == nil {
		p.state.Phase = Idle
	}
	p.pending = false
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()
	if publish != nil {
		publish(snapshot)
	}
}

// retryUninstallCleanup 只执行 Store 持久化记录的卸载后清理步骤。
//
// 成功步骤会先写完成标记，再允许后续刷新或重启继续其他步骤；新事务已安装时，
// Store 会丢弃旧意图而不触碰按插件 ID 共享的数据目录。
func (p *Installer) retryUninstallCleanup(ctx context.Context) (string, error) {
	cleanups, err := p.store.PendingUninstallCleanups(ctx)
	if err != nil {
		return "", err
	}
	var message string
	for _, cleanup := range cleanups {
		for _, step := range []struct {
			pending  bool
			run      func(context.Context, string) error
			complete func(context.Context, string, string) error
			failure  string
		}{
			{cleanup.TempPending, p.removePluginTemp, p.store.CompleteUninstallTempCleanup, MessageUninstallTempFailed},
			{cleanup.DataPending, p.removePluginData, p.store.CompleteUninstallDataCleanup, MessageUninstallDataFailed},
			{cleanup.LegacyStoragePending, p.options.HostCleanup.ClearLegacyStorage, p.store.CompleteUninstallLegacyStorageCleanup, MessageUninstallHostCleanupFailed},
			{cleanup.GrantPending, p.options.HostCleanup.ResetGrants, p.store.CompleteUninstallGrantCleanup, MessageUninstallHostCleanupFailed},
		} {
			if !step.pending {
				continue
			}
			// 单项失败保留待办并继续其他步骤，只有日志错误需要停止写入。
			if step.run == nil || step.run(ctx, cleanup.PluginID) != nil {
				if message == "" || step.failure == MessageUninstallDataFailed {
					message = step.failure
				}
				continue
			}
			if err := step.complete(ctx, cleanup.PluginID, cleanup.TransactionID); err != nil {
				return "", err
			}
		}
	}

	return message, nil
}

// handlePrepare 打开安装根、准备会话并发布预览；准备失败时不发布半成品。
func (p *Installer) handlePrepare(ctx context.Context, command pluginWorkerCommand, timer *pluginWorkerTimer) {
	filename, epoch := command.filename, command.epoch
	timer.stop()

	p.mu.Lock()
	p.state.Phase = Opening
	p.state.Message = ""
	p.state.Error = false
	p.mu.Unlock()
	p.publishState()

	firstOpen := p.store == nil
	if err := p.ensureStore(ctx); err != nil {
		p.finishFailure(err, false)

		return
	}
	// 启动时文件交付可能占用自动刷新槽位，只在首次打开时补做恢复。
	var cleanupMessage string
	if firstOpen {
		var cleanupErr error
		cleanupMessage, cleanupErr = p.retryUninstallCleanup(ctx)
		if cleanupErr != nil {
			p.finishFailure(install.ErrNeedsRecovery, false)
			return
		}
	}

	p.mu.Lock()
	p.state.Phase = Preparing
	p.mu.Unlock()
	p.publishState()

	policy := p.options.Policy
	policy.Source = command.source
	session, err := install.PrepareSession(ctx, p.store, filename, policy)
	if err != nil {
		p.finishPrepareFailure(session, err, epoch)

		return
	}
	if session == nil {
		// 正常路径不会出现；不把缺失的 owner 当成可预览结果。
		p.finishFailure(ErrUnavailable, false)

		return
	}

	p.mu.Lock()
	hook := p.prepareResultHookForTest
	p.mu.Unlock()
	if hook != nil {
		hook(session)
	}

	preview := session.Preview()
	// 市场条目身份在预览发布前核对；不一致的资产不进入可确认状态。
	if command.expectedID != "" &&
		(preview.Manifest.ID != command.expectedID || preview.Manifest.Version != command.expectedVersion) {
		p.finishPrepareFailure(session, ErrIdentityMismatch, epoch)

		return
	}

	p.mu.Lock()
	// Cancel 在同一把锁内递增代次，锁外取消 active context；此检查与 owner 登记
	// 原子化：取消要么先使结果过期，要么随后观察到已登记的 Session。
	resultErr := ctx.Err()
	if p.closed || epoch != p.cancelEpoch {
		resultErr = context.Canceled
	}
	if resultErr != nil {
		p.mu.Unlock()
		p.finishPrepareFailure(session, resultErr, epoch)

		return
	}
	p.session = session
	p.sessionEpoch = epoch
	p.state.Preview = &preview
	p.state.Phase = Previewing
	p.state.Message = cleanupMessage
	p.state.Error = cleanupMessage != ""
	p.state.RecoveryRequired = false
	p.pending = false
	p.mu.Unlock()
	p.publishState()

	_, previewIdle := p.durations()
	timer.start(previewIdle)
}

// finishPrepareFailure 接住 cleanup-only Session，清理失败时保留 owner 供 Cancel 重试。
func (p *Installer) finishPrepareFailure(session *install.Session, err error, epoch uint64) {
	if session != nil {
		if closeErr := p.closeSession(session); closeErr != nil {
			p.mu.Lock()
			p.session = session
			p.sessionEpoch = epoch
			p.state.Preview = nil
			p.state.Phase = CleanupFailed
			p.state.Message = MessageCleanup
			p.state.Error = true
			p.pending = false
			p.mu.Unlock()
			p.publishState()

			return
		}
	}

	p.finishFailure(err, false)
}

// handleConfirm 只执行一次实际提交；结果按 CommitResult 而不是调用方猜测发布。
func (p *Installer) handleConfirm(ctx context.Context, timer *pluginWorkerTimer) {
	timer.stop()

	p.mu.Lock()
	session := p.session
	if session == nil || p.state.Phase != Previewing {
		p.pending = false
		p.mu.Unlock()
		p.publishState()

		return
	}
	p.state.Phase = Committing
	p.state.Message = ""
	p.state.Error = false
	p.mu.Unlock()
	p.publishState()

	preview := session.Preview()
	var result install.CommitResult
	var err error
	var releaseMigration func()
	if preview.Current != nil {
		var plan manifest.MigrationPlan
		plan, err = manifest.PlanMigration(preview.Current.Manifest, preview.Manifest)
		if err == nil && plan.Required {
			if p.options.RunDataMigration == nil {
				err = install.ErrDataMigrationUnavailable
			} else {
				var migration *pluginstorage.DataMigration
				migration, releaseMigration, err = p.options.RunDataMigration(ctx, session)
				if releaseMigration != nil {
					defer releaseMigration()
				}
				if err == nil && migration == nil {
					err = install.ErrDataMigrationUnavailable
				}
				if err == nil {
					result, err = session.ConfirmWithDataMigration(ctx, migration)
				}
			}
		}
	}
	if err == nil && !result.Committed {
		result, err = session.Confirm(ctx)
	}

	if result.Committed {
		// 提交点已到达时即使收尾报错也不能伪装成回滚或取消。
		closeErr := p.closeSession(session)
		records := p.storeSnapshot()

		p.mu.Lock()
		p.session = nil
		p.sessionEpoch = 0
		p.state.Preview = nil
		p.state.Records = records
		p.state.Phase = Complete
		p.pending = false
		if err != nil || closeErr != nil {
			p.state.Message = MessageCommittedFinalize
			p.state.Error = true
			p.state.RecoveryRequired = true
			p.blocked = true
		} else {
			p.state.Message = MessageCommitted
			p.state.Error = false
			p.state.RecoveryRequired = false
		}
		// 在下一项操作获准前捕获提交结果，避免后续状态覆盖本次确认。
		p.state.Revision++
		snapshot := p.state.Clone()
		publish := p.publish
		p.mu.Unlock()
		if publish != nil {
			publish(snapshot)
		}

		return
	}

	// 未提交的会话已经尝试过确认，不自动重试；先释放本次暂存。
	closeErr := p.closeSession(session)
	if closeErr != nil {
		p.mu.Lock()
		p.session = session
		p.state.Preview = nil
		p.state.Phase = CleanupFailed
		p.state.Message = MessageCleanup
		p.state.Error = true
		p.pending = false
		p.mu.Unlock()
		p.publishState()

		return
	}

	phase, message, isError, blocked := failureState(err)
	p.mu.Lock()
	p.session = nil
	p.sessionEpoch = 0
	p.state.Preview = nil
	p.state.Phase = phase
	p.state.Message = message
	p.state.Error = isError
	p.state.RecoveryRequired = p.state.RecoveryRequired || blocked
	if blocked {
		p.blocked = true
	}
	p.pending = false
	p.mu.Unlock()
	p.publishState()
}

// handleTouch 在仍然预览时重置闲置期限。
func (p *Installer) handleTouch(timer *pluginWorkerTimer) {
	p.mu.Lock()
	active := p.session != nil && p.state.Phase == Previewing
	p.mu.Unlock()
	if !active {
		return
	}

	_, previewIdle := p.durations()
	timer.start(previewIdle)
}

// handleCancel 释放目标代次的预览或重试失败清理；不覆盖已经发布的提交结果。
func (p *Installer) handleCancel(request pluginWorkerCancel, timer *pluginWorkerTimer) {
	p.mu.Lock()
	session := p.session
	phase := p.state.Phase
	if session == nil || p.sessionEpoch != request.epoch {
		p.mu.Unlock()

		return
	}
	timer.stop()
	p.mu.Unlock()

	err := p.closeSession(session)

	p.mu.Lock()
	if p.session != session || p.sessionEpoch != request.epoch {
		p.mu.Unlock()

		return
	}
	if err != nil {
		// 清理失败不能丢掉可重试的 owner，也不能谎报已取消。
		p.state.Phase = CleanupFailed
		p.state.Message = MessageCleanup
		p.state.Error = true
		p.mu.Unlock()
		p.publishState()

		return
	}

	p.session = nil
	p.sessionEpoch = 0
	p.state.Preview = nil
	if phase == Previewing || phase == CleanupFailed {
		p.state.Phase = Idle
		p.state.Message = MessageCanceled
		p.state.Error = false
	}
	p.mu.Unlock()
	p.publishState()
}

// handlePreviewTimeout 在闲置期限到达后只释放本会话资源。
func (p *Installer) handlePreviewTimeout(timer *pluginWorkerTimer) {
	timer.fired()

	p.mu.Lock()
	session := p.session
	if session == nil || p.state.Phase != Previewing {
		p.mu.Unlock()

		return
	}
	p.mu.Unlock()

	err := p.closeSession(session)

	p.mu.Lock()
	if p.session != session {
		p.mu.Unlock()

		return
	}
	if err != nil {
		p.state.Phase = CleanupFailed
		p.state.Message = MessageCleanup
		p.state.Error = true
		p.mu.Unlock()
		p.publishState()

		return
	}

	p.session = nil
	p.sessionEpoch = 0
	p.state.Preview = nil
	p.state.Phase = Idle
	p.state.Message = MessagePreviewTimeout
	p.state.Error = false
	p.mu.Unlock()
	p.publishState()
}

// finishFailure 发布失败状态；已有预览的后台刷新失败时保留预览。
func (p *Installer) finishFailure(err error, preserveActive bool) {
	phase, message, isError, blocked := failureState(err)

	p.mu.Lock()
	if !preserveActive || p.session == nil {
		p.session = nil
		p.sessionEpoch = 0
		p.state.Preview = nil
		p.state.Phase = phase
		p.state.Message = message
		p.state.Error = isError
	}
	p.state.RecoveryRequired = p.state.RecoveryRequired || blocked
	if blocked {
		p.blocked = true
	}
	p.pending = false
	p.mu.Unlock()
	p.publishState()
}
