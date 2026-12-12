package runtime

import (
	"errors"
	"maps"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx/pkg"
)

const (
	// EntryInfoMethod 返回本次打开的入口 code、静态参数与内容输入。
	EntryInfoMethod = "plugin.entry"
	// EntryCompleteMethod 通知宿主一次性无界面入口已经完成。
	EntryCompleteMethod = "plugin.entry.complete"
	// EntryUpdateEvent 在单例实例收到新的入口调用时通知插件。
	EntryUpdateEvent = "plugin.entry.update"
	// EntryUpdateVersion 是单例重入参数事件的协议版本。
	EntryUpdateVersion  = 1
	entryUnavailable    = "ERR_PLUGIN_ENTRY_UNAVAILABLE"
	entryInvalidRequest = "ERR_PLUGIN_ENTRY_INVALID_REQUEST"
)

// ErrEntryUpdateUnavailable 表示当前会话不能接受单例入口更新。
var ErrEntryUpdateUnavailable = errors.New("plugin runtime: singleton entry updates are unavailable")

type entryInfo struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
	Input  *entryInputJSON   `json:"input,omitempty"`
}

type entryUpdate struct {
	Version int               `json:"version"`
	Code    string            `json:"code"`
	Params  map[string]string `json:"params,omitempty"`
	Input   *entryInputJSON   `json:"input,omitempty"`
}

type entryBridge struct {
	mu         sync.Mutex
	host       *core.Host
	additional map[*core.Host]struct{}
	code       string
	params     map[string]string
	input      *EntryInput
	hasInfo    bool
	canUpdate  bool
	updated    bool
	closed     bool
	runOnce    bool
	completed  bool
	completion chan struct{}
}

func newEntryBridge(host *core.Host, code string, params map[string]string, input *EntryInput, canUpdate, runOnce bool) *entryBridge {
	if host == nil {
		host = core.NewHost()
	}
	bridge := &entryBridge{
		host: host, additional: make(map[*core.Host]struct{}),
		code: code, params: maps.Clone(params), input: cloneEntryInput(input),
		hasInfo:   code != "" || input != nil || canUpdate || runOnce,
		canUpdate: canUpdate, runOnce: runOnce,
	}
	if runOnce {
		bridge.completion = make(chan struct{})
	}
	bridge.registerHandler(host)

	return bridge
}

func (bridge *entryBridge) methods() []string {
	if bridge == nil {
		return nil
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	methods := make([]string, 0, 3)
	if bridge.hasInfo || bridge.canUpdate {
		methods = append(methods, EntryInfoMethod)
	}
	if bridge.canUpdate {
		methods = append(methods, EntryUpdateEvent)
	}
	if bridge.runOnce {
		methods = append(methods, EntryCompleteMethod)
	}

	return methods
}

func (bridge *entryBridge) capabilities() *pkg.Capabilities {
	return &pkg.Capabilities{Host: bridge.methods()}
}

func (bridge *entryBridge) attach(host *core.Host) error {
	if bridge == nil || host == nil {
		return ErrClosed
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.closed {
		return ErrClosed
	}
	if bridge.host == host {
		return nil
	}
	if bridge.host != nil {
		bridge.host.RemoveHandler(EntryInfoMethod)
		bridge.host.RemoveHandler(EntryCompleteMethod)
	}
	bridge.host = host
	bridge.registerHandler(host)
	if bridge.updated && bridge.canUpdate {
		return host.Send(EntryUpdateEvent, bridge.updatePayload())
	}

	return nil
}

func (bridge *entryBridge) addHost(host *core.Host) error {
	if bridge == nil || host == nil {
		return ErrClosed
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.closed {
		return ErrClosed
	}
	if bridge.host == host {
		return nil
	}
	if _, exists := bridge.additional[host]; exists {
		return nil
	}
	bridge.additional[host] = struct{}{}
	bridge.registerHandler(host)
	if bridge.updated && bridge.canUpdate {
		return host.Send(EntryUpdateEvent, bridge.updatePayload())
	}

	return nil
}

func (bridge *entryBridge) detachHost(host *core.Host) {
	if bridge == nil || host == nil {
		return
	}
	bridge.mu.Lock()
	if _, exists := bridge.additional[host]; exists {
		delete(bridge.additional, host)
		host.RemoveHandler(EntryInfoMethod)
		host.RemoveHandler(EntryCompleteMethod)
	}
	bridge.mu.Unlock()
}

func (bridge *entryBridge) update(code string, params map[string]string, input *EntryInput) error {
	if bridge == nil {
		return ErrEntryUpdateUnavailable
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.closed {
		return ErrClosed
	}
	if !bridge.canUpdate {
		return ErrEntryUpdateUnavailable
	}
	bridge.code = code
	bridge.params = maps.Clone(params)
	bridge.input = cloneEntryInput(input)
	bridge.hasInfo = true
	bridge.updated = true
	if bridge.host == nil {
		return ErrClosed
	}
	payload := bridge.updatePayload()
	if err := bridge.host.Send(EntryUpdateEvent, payload); err != nil {
		return err
	}
	for host := range bridge.additional {
		if err := host.Send(EntryUpdateEvent, payload); err != nil {
			return err
		}
	}

	return nil
}

func (bridge *entryBridge) registerHandler(host *core.Host) {
	if bridge.hasInfo || bridge.canUpdate {
		host.Handle(EntryInfoMethod, bridge.handle)
	}
	if bridge.runOnce {
		host.Handle(EntryCompleteMethod, bridge.complete)
	}
}

func (bridge *entryBridge) complete(call *core.HostCall) {
	bridge.mu.Lock()
	if bridge.closed || !bridge.runOnce {
		bridge.mu.Unlock()
		call.Reject(ErrClosed)
		return
	}
	if call.Data != nil {
		bridge.mu.Unlock()
		call.Reject(&core.Error{Code: entryInvalidRequest, Message: "plugin entry completion takes no payload"})
		return
	}
	first := !bridge.completed
	bridge.completed = true
	bridge.mu.Unlock()

	if !call.IsPost() {
		call.Resolve(map[string]any{"version": 1, "completed": true})
	}
	if first {
		close(bridge.completion)
	}
}

func (bridge *entryBridge) completedSignal() <-chan struct{} {
	if bridge == nil {
		return nil
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if !bridge.runOnce {
		return nil
	}
	return bridge.completion
}

func (bridge *entryBridge) handle(call *core.HostCall) {
	bridge.mu.Lock()
	if bridge.closed {
		bridge.mu.Unlock()
		call.Reject(ErrClosed)
		return
	}
	if !bridge.hasInfo {
		bridge.mu.Unlock()
		call.Reject(&core.Error{Code: entryUnavailable, Message: "plugin entry is unavailable"})
		return
	}
	info := bridge.info()
	bridge.mu.Unlock()
	call.Resolve(info)
}

func (bridge *entryBridge) info() entryInfo {
	return entryInfo{Code: bridge.code, Params: maps.Clone(bridge.params), Input: inputJSON(bridge.input)}
}

func (bridge *entryBridge) updatePayload() entryUpdate {
	info := bridge.info()
	return entryUpdate{
		Version: EntryUpdateVersion, Code: info.Code, Params: info.Params, Input: info.Input,
	}
}

func (bridge *entryBridge) close() {
	if bridge == nil {
		return
	}
	bridge.mu.Lock()
	if bridge.closed {
		bridge.mu.Unlock()
		return
	}
	bridge.closed = true
	host := bridge.host
	bridge.host = nil
	additional := bridge.additional
	bridge.additional = nil
	bridge.mu.Unlock()
	if host != nil {
		host.RemoveHandler(EntryInfoMethod)
		host.RemoveHandler(EntryCompleteMethod)
	}
	for host := range additional {
		host.RemoveHandler(EntryInfoMethod)
		host.RemoveHandler(EntryCompleteMethod)
	}
}

func cloneEntryInput(input *EntryInput) *EntryInput {
	if input == nil {
		return nil
	}
	clone := *input
	clone.ImagePNG = append([]byte(nil), input.ImagePNG...)
	clone.Files = append([]EntryInputFile(nil), input.Files...)
	if input.Dynamic != nil {
		dynamic := *input.Dynamic
		clone.Dynamic = &dynamic
	}

	return &clone
}
