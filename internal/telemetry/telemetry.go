// Package telemetry 提供 NSpark 匿名统计的本地事件边界与有界发送 Worker。
//
// 本包只处理事件最小化、匿名安装 ID、开关和发送生命周期，不选择远端服务或
// 网络协议。调用方通过 Sender 注入传输适配器；没有适配器时事件直接丢弃，
// 不影响主应用、插件安装或插件运行。
package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// InstallIDKey 是匿名安装 ID 在应用本地设置存储中的键名。
	InstallIDKey = "telemetry.install-id"

	defaultQueueSize   = 32
	defaultSendTimeout = 10 * time.Second
	maxQueueSize       = 1024
	maxOSVersionRunes  = 64
	maxPluginIDRunes   = 128
	maxPluginVerRunes  = 64
)

var (
	// ErrInvalidContext 表示 Worker 没有收到可取消的生命周期 context。
	ErrInvalidContext = errors.New("telemetry: context is required")
	// ErrDisabled 表示用户已经关闭匿名统计，事件不会进入队列。
	ErrDisabled = errors.New("telemetry: reporting is disabled")
	// ErrQueueFull 表示有限队列已满；统计丢弃不会影响业务功能。
	ErrQueueFull = errors.New("telemetry: event queue is full")
	// ErrClosed 表示 Worker 已关闭。
	ErrClosed = errors.New("telemetry: worker is closed")
	// ErrInvalidEvent 表示事件类型或允许字段不满足统计合同。
	ErrInvalidEvent = errors.New("telemetry: invalid event")
)

// EventType 是首发允许的匿名事件类型。
type EventType string

const (
	EventInstall EventType = "install"
	EventUpdate  EventType = "update"
	EventUse     EventType = "use"
)

// Event 是调用方可以提交的最小事件载荷。
//
// 不提供搜索词、插件输入、剪贴板正文、文件内容、凭据、绝对路径或任意扩展
// 元数据字段，避免传输适配器意外扩大统计范围。发生时间由 Worker 生成。
type Event struct {
	Type          EventType
	PluginID      string
	PluginVersion string
}

// Report 是 Sender 接收的完整匿名报告；InstallID 不能由插件或调用方事件覆盖。
type Report struct {
	InstallID     string
	OS            string
	OSVersion     string
	Architecture  string
	Type          EventType
	PluginID      string
	PluginVersion string
	OccurredAt    time.Time
}

// Store 是保存匿名安装 ID 所需的最小本地存储接口。
//
// 接口形状与 NSGo 应用存储兼容，但本包不依赖 UI 或 NSGo，便于在测试和其他
// 本地配置后端中复用。Set 失败时 Worker 仍可使用本次生成的临时 ID。
type Store interface {
	GetItem(key string) (string, bool)
	SetItem(key, value string) error
}

// Sender 是实际上报适配器的消费接口。实现必须尊重 ctx 的取消；发送失败由
// Worker 丢弃，不重试、不阻塞主应用，也不把错误写入产品统计日志。
type Sender interface {
	Send(context.Context, Report) error
}

// Options 配置 Worker 的本地行为；不会改变事件字段集合。
type Options struct {
	// Disabled 显式关闭统计；默认启用。关闭时事件立即拒绝且队列被清空。
	Disabled bool
	// OSVersion 由应用组合根提供。为空时报告中保持空值，不自行采集设备信息。
	OSVersion string
	// QueueSize 是有限内存队列长度；0 使用默认值。
	QueueSize int
	// SendTimeout 限制单次 Sender 调用；0 使用默认值。
	SendTimeout time.Duration
}

type queuedReport struct {
	report     Report
	generation uint64
}

// Manager 管理匿名事件的本地状态和发送生命周期。
//
// Manager 不应复制。Record、SetEnabled、ResetInstallID、Enabled、InstallID 和
// Close 可以从任意 goroutine 调用；Close 返回后不会再调用 Sender。
type Manager struct {
	resetMu     sync.Mutex
	mu          sync.Mutex
	installID   string
	persistent  bool
	osVersion   string
	enabled     bool
	closed      bool
	queue       chan queuedReport
	generation  uint64
	sender      Sender
	sendTimeout time.Duration
	sendCancel  context.CancelFunc
	life        context.Context
	stop        chan struct{}
	done        chan struct{}
	cancel      context.CancelFunc
}

// New 创建匿名统计 Worker。
//
// store 或 sender 可以为 nil。store 为 nil 时使用只在本次进程有效的匿名 ID；
// sender 为 nil 时事件会在 Record 成功后被丢弃，不创建后台 goroutine。统计初始化
// 不应阻断主应用，因此本地 ID 写入失败只标记为临时 ID，不作为构造错误返回。
func New(ctx context.Context, store Store, sender Sender, options Options) (*Manager, error) {
	if ctx == nil {
		return nil, ErrInvalidContext
	}

	installID, persistent, err := loadInstallID(store)
	if err != nil {
		return nil, fmt.Errorf("telemetry: generate install id: %w", err)
	}
	if options.QueueSize <= 0 {
		options.QueueSize = defaultQueueSize
	}
	if options.QueueSize > maxQueueSize {
		options.QueueSize = maxQueueSize
	}
	if options.SendTimeout <= 0 {
		options.SendTimeout = defaultSendTimeout
	}
	if options.OSVersion != "" && utf8.RuneCountInString(options.OSVersion) > maxOSVersionRunes {
		options.OSVersion = string([]rune(options.OSVersion)[:maxOSVersionRunes])
	}

	enabled := !options.Disabled
	life, cancel := context.WithCancel(ctx)
	manager := &Manager{
		installID:   installID,
		persistent:  persistent,
		osVersion:   options.OSVersion,
		enabled:     enabled,
		queue:       make(chan queuedReport, options.QueueSize),
		sender:      sender,
		sendTimeout: options.SendTimeout,
		life:        life,
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
		cancel:      cancel,
	}
	if sender == nil {
		close(manager.done)
		return manager, nil
	}
	go manager.run(life)

	return manager, nil
}

// Enabled 报告当前是否允许事件入队和上报。
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled && !m.closed && m.life.Err() == nil
}

// InstallID 返回当前匿名安装 ID。该值不包含设备指纹，用户可通过
// ResetInstallID 主动重置。
func (m *Manager) InstallID() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installID
}

// InstallIDPersistent 报告 ID 是否成功保存到本地 Store。
func (m *Manager) InstallIDPersistent() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persistent
}

// SetEnabled 更新统计开关。关闭时立即取消正在进行的发送并清空待发送队列。
func (m *Manager) SetEnabled(enabled bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.life.Err() != nil {
		m.mu.Unlock()
		return
	}
	m.enabled = enabled
	if !enabled {
		m.discardLocked()
	}
	m.mu.Unlock()
}

// Record 将一个已限定字段的事件放入有限队列。
//
// ErrDisabled、ErrQueueFull 和 ErrClosed 都是可忽略的统计结果，不应改变调用方
// 的安装、启动或插件行为。发送器失败同样只会丢弃该事件。
func (m *Manager) Record(event Event) error {
	if m == nil {
		return ErrClosed
	}
	if err := validateEvent(event); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.life.Err() != nil {
		return ErrClosed
	}
	if !m.enabled {
		return ErrDisabled
	}
	if m.sender == nil {
		return nil
	}
	report := Report{
		InstallID:     m.installID,
		OS:            runtime.GOOS,
		OSVersion:     m.osVersion,
		Architecture:  runtime.GOARCH,
		Type:          event.Type,
		PluginID:      event.PluginID,
		PluginVersion: event.PluginVersion,
		OccurredAt:    time.Now().UTC(),
	}
	select {
	case m.queue <- queuedReport{report: report, generation: m.generation}:
		return nil
	default:
		return ErrQueueFull
	}
}

// ResetInstallID 生成并保存新的匿名安装 ID，并清空仍未上报的旧 ID 事件。
func (m *Manager) ResetInstallID(store Store) error {
	if m == nil {
		return ErrClosed
	}
	// 串行提交重置，避免存储和内存的更新顺序相反。写入期间仍可关闭统计。
	m.resetMu.Lock()
	defer m.resetMu.Unlock()

	m.mu.Lock()
	if m.closed || m.life.Err() != nil {
		m.mu.Unlock()
		return ErrClosed
	}
	m.mu.Unlock()
	installID, err := newInstallID()
	if err != nil {
		return fmt.Errorf("telemetry: generate install id: %w", err)
	}
	persistent := false
	if store != nil {
		if err := store.SetItem(InstallIDKey, installID); err != nil {
			return fmt.Errorf("telemetry: save install id: %w", err)
		}
		persistent = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.life.Err() != nil {
		return ErrClosed
	}
	m.discardLocked()
	m.installID = installID
	m.persistent = persistent
	return nil
}

// Close 停止 Worker，并等待当前 Sender 返回。Sender 必须尊重 context，否则
// 调用方无法获得确定的清理路径。
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		done := m.done
		m.mu.Unlock()
		<-done
		return
	}
	m.closed = true
	if m.sendCancel != nil {
		m.sendCancel()
	}
	m.cancel()
	close(m.stop)
	done := m.done
	m.mu.Unlock()
	<-done
}

func (m *Manager) run(ctx context.Context) {
	defer func() {
		m.mu.Lock()
		m.closed = true
		if m.sendCancel != nil {
			m.sendCancel()
			m.sendCancel = nil
		}
		drainReports(m.queue)
		m.mu.Unlock()
		close(m.done)
	}()
	for {
		select {
		case <-m.stop:
			return
		case <-ctx.Done():
			return
		case report := <-m.queue:
			m.send(ctx, report)
		}
	}
}

func (m *Manager) send(parent context.Context, pending queuedReport) {
	m.mu.Lock()
	if m.closed || !m.enabled || m.life.Err() != nil || pending.generation != m.generation {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(parent, m.sendTimeout)
	m.sendCancel = cancel
	sender := m.sender
	m.mu.Unlock()

	_ = sender.Send(ctx, pending.report)
	cancel()

	m.mu.Lock()
	m.sendCancel = nil
	m.mu.Unlock()
}

func loadInstallID(store Store) (string, bool, error) {
	if store != nil {
		if value, ok := store.GetItem(InstallIDKey); ok && validInstallID(value) {
			return value, true, nil
		}
	}
	value, err := newInstallID()
	if err != nil {
		return "", false, err
	}
	if store == nil {
		return value, false, nil
	}
	if err := store.SetItem(InstallIDKey, value); err != nil {
		return value, false, nil
	}
	return value, true, nil
}

func newInstallID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return "ins_" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:]), nil
}

func validInstallID(value string) bool {
	if len(value) != len("ins_")+26 || !strings.HasPrefix(value, "ins_") {
		return false
	}
	for _, character := range value[len("ins_"):] {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", character) {
			return false
		}
	}
	return true
}

func validateEvent(event Event) error {
	switch event.Type {
	case EventInstall, EventUpdate, EventUse:
	default:
		return fmt.Errorf("%w: unsupported type %q", ErrInvalidEvent, event.Type)
	}
	if !validIdentifier(event.PluginID, maxPluginIDRunes) {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidEvent)
	}
	if !validIdentifier(event.PluginVersion, maxPluginVerRunes) {
		return fmt.Errorf("%w: invalid plugin version", ErrInvalidEvent)
	}
	return nil
}

func validIdentifier(value string, maxRunes int) bool {
	if value == "" || utf8.RuneCountInString(value) > maxRunes || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsAny(value, "\\/\x00\r\n\t")
}

func (m *Manager) discardLocked() {
	// 已出队但尚未获得发送锁的报告也必须失效，即使统计随即重新开启。
	m.generation++
	if m.sendCancel != nil {
		m.sendCancel()
	}
	drainReports(m.queue)
}

func drainReports(queue <-chan queuedReport) {
	for {
		select {
		case <-queue:
		default:
			return
		}
	}
}
