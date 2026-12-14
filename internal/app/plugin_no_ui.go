package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	noUIEntryTimeout         = 30 * time.Second
	maxConcurrentNoUIEntries = 4
	noUIFailureID            = "NSP-PLUGIN-004"
	noUITimeoutID            = "NSP-PLUGIN-005"
)

var (
	errPluginNoUIUnavailable = errors.New("app: no-ui plugin entry is unavailable")
	errPluginNoUIBusy        = errors.New("app: no-ui plugin entry limit reached")
)

type noUIEntryOpener func(context.Context, catalog.Record, pluginEntryPayload, pluginPermissionSnapshot) (pluginSession, error)

type noUIEntryMounter func(pluginSession) (*core.Window, error)

type noUICompletionSession interface {
	pluginSession
	EntryCompleted() <-chan struct{}
}

type noUIEntryTask struct {
	record        catalog.Record
	payload       pluginEntryPayload
	openingGrants []string
	ctx           context.Context
	cancel        context.CancelFunc
	session       pluginSession
	window        *core.Window
	stopped       bool
}

type noUIEntryHost struct {
	cx      *core.Scope
	parent  context.Context
	log     *slog.Logger
	onError func(string)
	open    noUIEntryOpener
	mount   noUIEntryMounter
	timeout time.Duration
	tasks   map[*noUIEntryTask]struct{}
	// taskRevision 让设置页在任务结束时移除旧授权提示。
	taskRevision *core.Signal[uint64]
	closed       bool
}

func newNoUIEntryHost(cx *core.Scope, log *slog.Logger, open noUIEntryOpener, mount noUIEntryMounter) *noUIEntryHost {
	// 在应用作用域取上下文。选择入口后搜索框会销毁，不能沿用按键事件的作用域。
	return &noUIEntryHost{
		cx: cx, parent: cx.Context(), log: log, open: open, mount: mount,
		timeout:      noUIEntryTimeout,
		tasks:        make(map[*noUIEntryTask]struct{}),
		taskRevision: core.NewSignal(cx, uint64(0)),
	}
}

// Start 在后台读取并启动一个已显式触发的无界面入口。
func (h *noUIEntryHost) Start(record catalog.Record, payload pluginEntryPayload, permissions pluginPermissionSnapshot) error {
	if h == nil || h.cx == nil || h.open == nil || h.mount == nil || h.closed || h.cx.Disposed() ||
		!record.Enabled || !payload.runWithoutUI || !recordHasNoUIEntry(record, payload.code) {
		return errPluginNoUIUnavailable
	}
	if len(h.tasks) >= maxConcurrentNoUIEntries {
		return errPluginNoUIBusy
	}

	ctx, cancel := context.WithTimeout(h.parent, h.timeout)
	task := &noUIEntryTask{record: record.Clone(), payload: payload, ctx: ctx, cancel: cancel}
	// 显式空名单表示撤销全部权限，nil 则沿用安装声明。启动前固定快照并保留两者区别。
	permissions.granted = slices.Clone(permissions.granted)
	permissions.pending = slices.Clone(permissions.pending)
	task.openingGrants = permissions.granted
	h.tasks[task] = struct{}{}
	h.taskRevision.Update(func(value uint64) uint64 { return value + 1 })
	go func() {
		session, err := h.open(ctx, task.record.Clone(), task.payload, permissions)
		if ctx.Err() != nil && session != nil {
			session.Close()
		}
		h.cx.Post(func() { h.opened(task, session, err) })
	}()

	return nil
}

// opened 在图线程挂载隐藏会话，并等待插件显式完成、超时或会话关闭。
func (h *noUIEntryHost) opened(task *noUIEntryTask, session pluginSession, err error) {
	if _, active := h.tasks[task]; !active || h.closed || task.stopped {
		if session != nil {
			session.Close()
		}
		return
	}
	if task.ctx.Err() != nil {
		err = task.ctx.Err()
	}
	if err == nil && session == nil {
		err = errPluginNoUIUnavailable
	}
	if err != nil || session == nil {
		if session != nil {
			session.Close()
		}
		h.finish(task, nil, err)
		return
	}
	completion, ok := session.(noUICompletionSession)
	if !ok || completion.EntryCompleted() == nil {
		session.Close()
		h.finish(task, session, errPluginNoUIUnavailable)
		return
	}
	window, err := h.mount(session)
	if err != nil {
		session.Close()
		h.finish(task, session, err)
		return
	}
	task.session, task.window = session, window
	if err := task.ctx.Err(); err != nil {
		session.Close()
	}
	go func() {
		var cause error
		select {
		case <-completion.EntryCompleted():
			session.Close()
		case <-session.Done():
			cause = task.ctx.Err()
		case <-task.ctx.Done():
			// 主动关闭可能产生正常终态，先固定宿主观察到的超时原因。
			cause = task.ctx.Err()
			session.Close()
		}
		<-session.Done()
		if cause == nil {
			cause = session.State().Err
		}
		h.cx.Post(func() { h.finish(task, session, cause) })
	}()
}

func recordHasNoUIEntry(record catalog.Record, code string) bool {
	if code == "" {
		return false
	}
	for _, entry := range record.Manifest.Entries {
		if entry.Code == code {
			return entry.Mode == manifest.EntryModeNone && !record.Manifest.IsDataMigrationEntry(code)
		}
	}
	return false
}

// finish 释放已结束任务拥有的会话、窗口和 context。
func (h *noUIEntryHost) finish(task *noUIEntryTask, session pluginSession, err error) {
	if _, active := h.tasks[task]; !active {
		return
	}
	h.removeTask(task)
	if task.window != nil {
		task.window.Close()
		task.window = nil
	}
	if task.session != nil && task.session != session {
		task.session.Close()
	}
	task.session = nil
	task.cancel()
	if err == nil || task.stopped || h.closed || h.parent.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	reason, errorID := "failed", noUIFailureID
	message := "无界面插件任务执行失败。"
	if errors.Is(err, context.DeadlineExceeded) {
		reason, errorID = "timeout", noUITimeoutID
		message = "无界面插件任务超时，已结束。"
	}
	if h.onError != nil {
		h.onError(message + "(" + errorID + ")")
	}
	if h.log != nil {
		h.log.Warn("无界面插件入口未正常完成",
			"plugin_id", task.record.Manifest.ID, "entry_code", task.payload.code, "reason", reason, "error_id", errorID)
	}
}

func (h *noUIEntryHost) removeTask(task *noUIEntryTask) {
	delete(h.tasks, task)
	if !h.closed {
		h.taskRevision.Update(func(value uint64) uint64 { return value + 1 })
	}
}

// SyncRecords 关闭已禁用、移除或版本变化的插件任务。
func (h *noUIEntryHost) SyncRecords(records []catalog.Record) {
	if h == nil || len(h.tasks) == 0 {
		return
	}
	current := make(map[string]string, len(records))
	for _, record := range records {
		if record.Enabled {
			current[record.Manifest.ID] = record.TransactionID
		}
	}
	for task := range h.tasks {
		if tx, ok := current[task.record.Manifest.ID]; ok && tx == task.record.TransactionID {
			continue
		}
		h.stop(task)
		h.removeTask(task)
	}
}

// ClosePlugin 在卸载或清除插件数据前取消该插件的全部无界面任务。
func (h *noUIEntryHost) ClosePlugin(id string) {
	if h == nil || id == "" {
		return
	}
	for task := range h.tasks {
		if task.record.Manifest.ID != id {
			continue
		}
		h.stop(task)
		h.removeTask(task)
	}
}

// Close 取消应用退出时仍存活的任务。
func (h *noUIEntryHost) Close() {
	if h == nil || h.closed {
		return
	}
	h.closed = true
	for task := range h.tasks {
		h.stop(task)
	}
	clear(h.tasks)
}

func (h *noUIEntryHost) stop(task *noUIEntryTask) {
	task.stopped = true
	task.cancel()
	if task.session != nil {
		task.session.Close()
	}
	if task.window != nil {
		task.window.Close()
		task.window = nil
	}
}
