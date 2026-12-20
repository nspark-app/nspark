package runtime

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/pkg"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	pluginwindow "github.com/nspark-dev/nspark/internal/window"
)

const (
	// WindowVersion 是插件子窗口 Host API 的独立版本。
	WindowVersion = 1
	// WindowCreateMethod 请求宿主创建一个归属当前插件实例的原生窗口。
	WindowCreateMethod = "window.create"
	// WindowManageMethod 请求宿主执行受限的窗口操作。
	WindowManageMethod  = "window.manage"
	WindowDefaultWidth  = 480
	WindowDefaultHeight = 320
	WindowMaxWidth      = 4096
	WindowMaxHeight     = 4096
	WindowMaxTitleRunes = 128
)

const (
	WindowInvalidRequestCode = "ERR_NSPARK_WINDOW_INVALID_REQUEST"
	WindowClosedCode         = "ERR_NSPARK_WINDOW_CLOSED"
	WindowLimitCode          = "ERR_NSPARK_WINDOW_LIMIT"
	WindowNotFoundCode       = "ERR_NSPARK_WINDOW_NOT_FOUND"
	WindowUnsupportedCode    = "ERR_NSPARK_WINDOW_UNSUPPORTED"
	WindowFailedCode         = "ERR_NSPARK_WINDOW_FAILED"
)

var (
	ErrWindowInvalidRequest = errors.New("plugin runtime: invalid window request")
	ErrWindowClosed         = errors.New("plugin runtime: window bridge is closed")
	ErrWindowNotFound       = errors.New("plugin runtime: window is not registered")
	ErrWindowUnsupported    = errors.New("plugin runtime: native windows are unavailable")
)

type windowCreateRequest struct {
	Version  int            `json:"version"`
	Title    string         `json:"title,omitzero"`
	Width    int            `json:"width,omitzero"`
	Height   int            `json:"height,omitzero"`
	ParentID string         `json:"parentId,omitzero"`
	Hidden   bool           `json:"hidden,omitzero"`
	Export   string         `json:"export,omitzero"`
	Props    map[string]any `json:"props,omitzero"`
}

type windowCreateResponse struct {
	Version  int    `json:"version"`
	WindowID string `json:"windowId"`
}

type windowManageRequest struct {
	Version   int    `json:"version"`
	WindowID  string `json:"windowId"`
	Operation string `json:"operation"`
}

type windowManageResponse struct {
	Version  int    `json:"version"`
	WindowID string `json:"windowId"`
	Closed   bool   `json:"closed"`
}

type windowContext struct {
	owner    *core.Scope
	parent   *desktop.Window
	parentID string
}

// windowBridge 是绑定单个 Session 的宿主窗口桥。每个 TSX 视图使用自己的
// core.Host，但所有视图共享同一 owner registry 和插件实例身份。
type windowBridge struct {
	mu       sync.Mutex
	closed   bool
	ownerID  string
	registry *pluginwindow.Registry
	session  *Session
	hosts    map[*core.Host]*windowContext
	owners   map[string]*core.Scope
}

func newWindowBridge(ownerID string, session *Session) *windowBridge {
	return &windowBridge{
		ownerID: ownerID, session: session, registry: pluginwindow.New(16),
		hosts: make(map[*core.Host]*windowContext), owners: make(map[string]*core.Scope),
	}
}

func (b *windowBridge) methods() []string {
	if b == nil {
		return nil
	}
	return []string{WindowCreateMethod, WindowManageMethod}
}

// attach 为一个 TSX view 注册固定 handler，并绑定它能创建的父窗口。
func (b *windowBridge) attach(host *core.Host, owner *core.Scope, parent *desktop.Window) {
	if b == nil || host == nil || owner == nil || owner.Disposed() {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	ctx := &windowContext{owner: owner, parent: parent}
	if parent != nil {
		ctx.parentID = b.registry.IDFor(b.ownerID, parent)
	}
	b.hosts[host] = ctx
	host.Handle(WindowCreateMethod, func(call *core.HostCall) {
		b.handleCreate(ctx, call)
	})
	host.Handle(WindowManageMethod, func(call *core.HostCall) {
		b.handleManage(ctx, call)
	})
	b.mu.Unlock()
	owner.Cleanup(func() { b.detach(host) })
}

func (b *windowBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	delete(b.hosts, host)
	host.RemoveHandler(WindowCreateMethod)
	host.RemoveHandler(WindowManageMethod)
	b.mu.Unlock()
}

func (b *windowBridge) handleCreate(ctx *windowContext, call *core.HostCall) {
	request, err := decodeWindowCreateRequest(call.Data)
	if err != nil {
		call.Reject(windowHostError(WindowInvalidRequestCode, "invalid window request"))
		return
	}
	if !b.contextOpen(ctx) {
		call.Reject(windowHostError(WindowClosedCode, "window bridge is closed"))
		return
	}
	ctx.owner.Post(func() { b.create(ctx, request, call) })
}

func (b *windowBridge) create(ctx *windowContext, request windowCreateRequest, call *core.HostCall) {
	if !b.contextOpen(ctx) {
		call.Reject(windowHostError(WindowClosedCode, "window bridge is closed"))
		return
	}
	parent := ctx.parent
	parentID := ctx.parentID
	if request.ParentID != "" {
		record, err := b.registry.Lookup(b.ownerID, request.ParentID)
		if err != nil {
			call.Reject(windowHostError(WindowNotFoundCode, "window was not found"))
			return
		}
		var ok bool
		parent, ok = record.Handle.(*desktop.Window)
		if !ok || parent.Closed() {
			call.Reject(windowHostError(WindowNotFoundCode, "window was not found"))
			return
		}
		parentID = request.ParentID
	}

	var id string
	window := desktop.OpenWindow(ctx.owner, desktop.WindowOptions{
		Title: request.Title, Width: core.Points(request.Width), Height: core.Points(request.Height),
		Hidden: request.Hidden, Parent: parent,
	}, func(windowScope *core.Scope) core.Node {
		current := desktop.CurrentWindow(windowScope)
		childHost := core.NewHost()
		b.attach(childHost, windowScope, current)
		// 程序化关闭不会触发 OnClosing。跟随子窗口回收登记，避免父作用域持有已关闭的窗口。
		windowScope.Cleanup(func() { b.unregister(id) })
		windowScope.Cleanup(func() {
			if b.session != nil {
				b.session.detachEntryHost(childHost)
				b.session.detachStorageHost(childHost)
				b.session.detachFilesystemHost(childHost)
				b.session.detachRandomHost(childHost)
				b.session.detachWebsocketHost(childHost)
				b.session.detachResourceHost(childHost)
				b.session.detachProcessHost(childHost)
			}
		})
		return core.Catch{
			Try: func(cx *core.Scope) core.Node {
				b.session.mu.Lock()
				identity, source := b.session.identity, b.session.bundleSource
				b.session.mu.Unlock()
				if source == "" {
					panic(ErrWindowClosed)
				}
				return tsx.Sandboxed(identity.PluginID+"/"+identity.InstanceID, source, b.session.subwindowSandbox(childHost, cx), tsx.ViewOptions{
					Export: request.Export, Props: request.Props,
				})(cx)
			},
			Fallback: func(_ *core.Scope, err error, _ func()) core.Node {
				if current != nil {
					current.Close()
				}
				return nil
			},
		}
	})
	if window == nil {
		call.Reject(windowHostError(WindowUnsupportedCode, "native windows are unavailable"))
		return
	}
	// OpenWindow 期间会话可能开始退出，登记和保存 owner 必须与 close 互斥。
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		window.Close()
		call.Reject(windowHostError(WindowClosedCode, "window bridge is closed"))
		return
	}
	id, err := b.registry.Register(b.ownerID, parentID, window)
	if err == nil {
		b.owners[id] = ctx.owner
	}
	b.mu.Unlock()
	if err != nil {
		window.Close()
		if errors.Is(err, pluginwindow.ErrLimit) {
			call.Reject(windowHostError(WindowLimitCode, "too many plugin windows"))
			return
		}
		call.Reject(windowHostError(WindowFailedCode, "window could not be registered"))
		return
	}
	call.Resolve(windowCreateResponse{Version: WindowVersion, WindowID: id})
}

func (b *windowBridge) handleManage(ctx *windowContext, call *core.HostCall) {
	request, err := decodeWindowManageRequest(call.Data)
	if err != nil {
		call.Reject(windowHostError(WindowInvalidRequestCode, "invalid window request"))
		return
	}
	if !b.contextOpen(ctx) {
		call.Reject(windowHostError(WindowClosedCode, "window bridge is closed"))
		return
	}
	ctx.owner.Post(func() {
		if request.WindowID == "self" && request.Operation == "hide" && ctx.parent != nil {
			ctx.parent.Hide()
			call.Resolve(windowManageResponse{Version: WindowVersion, WindowID: "self"})
			return
		}
		record, lookupErr := b.registry.Lookup(b.ownerID, request.WindowID)
		if lookupErr != nil {
			call.Reject(windowHostError(WindowNotFoundCode, "window was not found"))
			return
		}
		switch request.Operation {
		case "show":
			record.Handle.Show()
		case "hide":
			record.Handle.Hide()
		case "focus":
			record.Handle.Focus()
		case "close":
			record.Handle.Close()
		default:
			call.Reject(windowHostError(WindowInvalidRequestCode, "invalid window operation"))
			return
		}
		call.Resolve(windowManageResponse{
			Version: WindowVersion, WindowID: request.WindowID, Closed: record.Handle.Closed(),
		})
	})
}

func (b *windowBridge) contextOpen(ctx *windowContext) bool {
	if b == nil || ctx == nil || ctx.owner == nil || ctx.owner.Disposed() {
		return false
	}
	b.mu.Lock()
	open := !b.closed
	b.mu.Unlock()
	return open
}

// close 先撤销所有 Host handler，再在各自 owner 上安排窗口关闭。
func (b *windowBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	hosts := make(map[*core.Host]*windowContext, len(b.hosts))
	for host, ctx := range b.hosts {
		hosts[host] = ctx
	}
	b.hosts = make(map[*core.Host]*windowContext)
	owners := b.owners
	b.owners = make(map[string]*core.Scope)
	for host := range hosts {
		host.RemoveHandler(WindowCreateMethod)
		host.RemoveHandler(WindowManageMethod)
	}
	b.mu.Unlock()
	for _, record := range b.registry.RemoveOwner(b.ownerID) {
		owner := owners[record.ID]
		if owner == nil || owner.Disposed() {
			// owner 已销毁时，NSGo 已按 owner 生命周期回收窗口；这里保持
			// registry 清空，不在后台 goroutine 直接触碰 Window。
			continue
		}
		owner.Post(record.Handle.Close)
	}
}

func (b *windowBridge) unregister(id string) {
	if b == nil || id == "" {
		return
	}
	b.registry.Remove(id)
	b.mu.Lock()
	delete(b.owners, id)
	b.mu.Unlock()
}

func windowHostError(code, message string) *core.Error {
	return &core.Error{Code: code, Message: message}
}

func decodeWindowCreateRequest(data any) (windowCreateRequest, error) {
	schema, err := windowRequestSchema(WindowCreateMethod)
	if err != nil {
		return windowCreateRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return windowCreateRequest{}, ErrWindowInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return windowCreateRequest{}, ErrWindowInvalidRequest
	}
	var request windowCreateRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil || request.Version != WindowVersion {
		return windowCreateRequest{}, ErrWindowInvalidRequest
	}
	if !utf8.ValidString(request.Title) || len([]rune(request.Title)) > WindowMaxTitleRunes ||
		request.Width < 0 || request.Width > WindowMaxWidth || request.Height < 0 || request.Height > WindowMaxHeight {
		return windowCreateRequest{}, ErrWindowInvalidRequest
	}
	if request.Width == 0 {
		request.Width = WindowDefaultWidth
	}
	if request.Height == 0 {
		request.Height = WindowDefaultHeight
	}
	if request.Export == "" || len([]rune(request.Export)) > WindowMaxTitleRunes || !utf8.ValidString(request.Export) {
		return windowCreateRequest{}, ErrWindowInvalidRequest
	}
	return request, nil
}

func decodeWindowManageRequest(data any) (windowManageRequest, error) {
	schema, err := windowRequestSchema(WindowManageMethod)
	if err != nil {
		return windowManageRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return windowManageRequest{}, ErrWindowInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return windowManageRequest{}, ErrWindowInvalidRequest
	}
	var request windowManageRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil || request.Version != WindowVersion {
		return windowManageRequest{}, ErrWindowInvalidRequest
	}
	if request.WindowID == "" || !slices.Contains([]string{"show", "hide", "focus", "close"}, request.Operation) {
		return windowManageRequest{}, ErrWindowInvalidRequest
	}
	return request, nil
}

var windowSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	version := &jsonschema.Schema{Type: "integer", Enum: []any{WindowVersion}}
	create, err := (&jsonschema.Schema{
		Type: "object", Properties: map[string]*jsonschema.Schema{
			"version": version, "title": {Type: "string", MaxLength: jsonschema.Ptr(WindowMaxTitleRunes)},
			"width": {Type: "integer"}, "height": {Type: "integer"},
			"parentId": {Type: "string"}, "hidden": {Type: "boolean"},
			"export": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(WindowMaxTitleRunes)},
			"props":  {Type: "object"},
		}, Required: []string{"version", "export"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	manage, err := (&jsonschema.Schema{
		Type: "object", Properties: map[string]*jsonschema.Schema{
			"version": version, "windowId": {Type: "string", MinLength: jsonschema.Ptr(1)},
			"operation": {Type: "string", Enum: []any{"show", "hide", "focus", "close"}},
		}, Required: []string{"version", "windowId", "operation"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	return map[string]*jsonschema.Resolved{WindowCreateMethod: create, WindowManageMethod: manage}, nil
})

func windowRequestSchema(method string) (*jsonschema.Resolved, error) {
	schemas, err := windowSchemas()
	if err != nil {
		return nil, fmt.Errorf("window: resolve schema: %w", err)
	}
	schema := schemas[method]
	if schema == nil {
		return nil, ErrWindowInvalidRequest
	}
	return schema, nil
}

// subwindowSandbox 为插件创建的每个原生窗口建立独立 TSX runtime，继承会话
// 的能力快照和插件存储空间；窗口之间不共享 JS realm 或 Host app 指针。
func (s *Session) subwindowSandbox(host *core.Host, scopes ...*core.Scope) tsx.Sandbox {
	var cx *core.Scope
	if len(scopes) > 0 {
		cx = scopes[0]
	}
	s.mu.Lock()
	granted := slices.Clone(s.capabilities)
	entry := s.entry
	storage := s.storage
	filesystem := s.filesystem
	random := s.random
	websocket := s.websocket
	resources := s.resources
	windows := s.windows
	processes := s.processes
	s.mu.Unlock()

	var services pkg.Capabilities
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
	methods := make([]string, 0, 4)
	if storage != nil {
		storage.attach(host)
		methods = append(methods, storage.methods()...)
	}
	if filesystem != nil {
		if cx != nil {
			filesystem.attach(host, cx)
		}
		methods = append(methods, filesystem.methods()...)
	}
	if random != nil {
		random.attach(host)
		methods = append(methods, random.methods()...)
	}
	if websocket != nil {
		websocket.attach(host)
		methods = append(methods, websocket.methods()...)
	}
	if resources != nil {
		resources.attach(host)
		methods = append(methods, resources.methods()...)
	}
	if windows != nil {
		methods = append(methods, windows.methods()...)
	}
	if processes != nil {
		processes.attach(host)
		methods = append(methods, processes.methods()...)
	}
	if entry != nil && entry.addHost(host) == nil {
		methods = append(methods, entry.methods()...)
	}
	capabilities := &pkg.Capabilities{Host: methods, Clipboard: services.Clipboard, Network: services.Network, OpenURL: services.OpenURL, FS: services.FS}
	grant := &pkg.Capabilities{Host: slices.Clone(methods), Clipboard: services.Clipboard, Network: services.Network, OpenURL: services.OpenURL, FS: services.FS}
	return tsx.Sandbox{
		Capabilities: capabilities, Grant: grant, Host: host,
		Modules: []string{"nspark/native"},
		Storage: "", DisableStorage: true,
		Limits: &tsx.Limits{Load: 10 * time.Second, Call: 2 * time.Second, Harden: true,
			Nodes: 200_000, Timers: 10_000, Requests: 32, Sounds: 256,
			Body: 64 << 20, Memory: 64 << 20, Storage: 0},
	}
}
