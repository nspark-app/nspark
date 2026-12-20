package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/net/websocket"
)

const (
	websocketConnectMethod = "websocket.connect"
	websocketSendMethod    = "websocket.send"
	websocketCloseMethod   = "websocket.close"
	websocketEventName     = "websocket.event"
	websocketMaxMessage    = 1 << 20
	websocketDialTimeout   = 10 * time.Second
	websocketWriteTimeout  = 10 * time.Second
)

type websocketConnectRequest struct {
	Version   int      `json:"version"`
	URL       string   `json:"url"`
	Origin    string   `json:"origin,omitzero"`
	Protocols []string `json:"protocols,omitzero"`
}

type websocketConnectResponse struct {
	Version   int  `json:"version"`
	Connected bool `json:"connected"`
}

type websocketSendRequest struct {
	Version int    `json:"version"`
	Data    string `json:"data"`
}

type websocketCloseRequest struct {
	Version int `json:"version"`
}

type websocketEvent struct {
	Version int    `json:"version"`
	Type    string `json:"type"`
	Data    string `json:"data,omitzero"`
}

// websocketBridge 把一条原生 WebSocket 连接绑定到已授权的插件会话。
// 它不持有安装器或应用对象；URL 只能由用户信任且获 network 能力的插件提交。
type websocketBridge struct {
	life         context.Context
	mu           sync.Mutex
	connectSlots chan struct{}
	closed       bool
	generation   uint64
	dialCancel   context.CancelFunc
	conn         *websocket.Conn
	host         *core.Host
	attached     map[*core.Host]struct{}
}

func newWebsocketBridge(life context.Context) *websocketBridge {
	return &websocketBridge{life: life, connectSlots: make(chan struct{}, 1), attached: make(map[*core.Host]struct{})}
}

func (b *websocketBridge) methods() []string {
	if b == nil {
		return nil
	}
	return []string{websocketConnectMethod, websocketSendMethod, websocketCloseMethod}
}

func (b *websocketBridge) attach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if _, exists := b.attached[host]; exists {
		b.mu.Unlock()
		return
	}
	b.attached[host] = struct{}{}
	host.Handle(websocketConnectMethod, func(call *core.HostCall) { b.handleConnect(host, call) })
	host.Handle(websocketSendMethod, b.handleSend)
	host.Handle(websocketCloseMethod, b.handleClose)
	b.mu.Unlock()
}

func (b *websocketBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	var conn *websocket.Conn
	var cancel context.CancelFunc
	if _, exists := b.attached[host]; exists {
		delete(b.attached, host)
		host.RemoveHandler(websocketConnectMethod)
		host.RemoveHandler(websocketSendMethod)
		host.RemoveHandler(websocketCloseMethod)
		if b.host == host {
			b.generation++
			conn, cancel = b.conn, b.dialCancel
			b.conn, b.host, b.dialCancel = nil, nil, nil
		}
	}
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	closeWebsocketConnection(conn)
}

func (b *websocketBridge) handleConnect(host *core.Host, call *core.HostCall) {
	request, err := decodeWebsocketConnectRequest(call.Data)
	if err != nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_INVALID_REQUEST", "invalid WebSocket request"))
		return
	}
	if b == nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	select {
	case b.connectSlots <- struct{}{}:
	default:
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_BUSY", "a WebSocket connection is already starting"))
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		<-b.connectSlots
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	b.generation++
	generation := b.generation
	previous, cancel := b.conn, b.dialCancel
	// 握手期间也记录所属视图，视图退出时必须取消仍在启动的连接。
	b.conn, b.host, b.dialCancel = nil, host, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	closeWebsocketConnection(previous)
	go b.connect(generation, host, call, request)
}

// connect 在后台进行有时限的 RFC 6455 握手，成功后把读取工作交给会话生命周期控制的 goroutine。
func (b *websocketBridge) connect(generation uint64, host *core.Host, call *core.HostCall, request websocketConnectRequest) {
	defer func() { <-b.connectSlots }()
	if b.life.Err() != nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	location, _ := url.ParseRequestURI(request.URL)
	origin := request.Origin
	if origin == "" {
		scheme := "http"
		if location.Scheme == "wss" {
			scheme = "https"
		}
		origin = scheme + "://" + location.Host
	}
	config, err := websocket.NewConfig(location.String(), origin)
	if err != nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_INVALID_REQUEST", "invalid WebSocket URL or origin"))
		return
	}
	config.Protocol = request.Protocols
	ctx, cancel := context.WithTimeout(b.life, websocketDialTimeout)
	defer cancel()
	b.mu.Lock()
	if b.closed || b.generation != generation {
		b.mu.Unlock()
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket connection was canceled"))
		return
	}
	b.dialCancel = cancel
	b.mu.Unlock()
	conn, err := config.DialContext(ctx)
	if err != nil {
		b.mu.Lock()
		if b.generation == generation {
			b.dialCancel = nil
			b.host = nil
		}
		b.mu.Unlock()
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CONNECT_FAILED", "WebSocket connection failed"))
		return
	}
	conn.MaxPayloadBytes = websocketMaxMessage
	conn.PayloadType = websocket.TextFrame
	b.mu.Lock()
	if b.closed || b.generation != generation || b.life.Err() != nil {
		b.mu.Unlock()
		closeWebsocketConnection(conn)
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	b.dialCancel = nil
	b.conn, b.host = conn, host
	b.mu.Unlock()
	call.Resolve(websocketConnectResponse{Version: 1, Connected: true})
	go b.readMessages(conn, host)
}

func (b *websocketBridge) readMessages(conn *websocket.Conn, host *core.Host) {
	defer closeWebsocketConnection(conn)
	for {
		var message []byte
		if err := websocket.Message.Receive(conn, &message); err != nil {
			b.connectionEnded(conn, host, true)
			return
		}
		if len(message) > websocketMaxMessage {
			b.connectionEnded(conn, host, false)
			return
		}
		kind, data := "message", string(message)
		if !utf8.Valid(message) {
			kind, data = "binary", base64.StdEncoding.EncodeToString(message)
		}
		if err := host.Send(websocketEventName, websocketEvent{Version: 1, Type: kind, Data: data}); err != nil {
			b.connectionEnded(conn, host, false)
			return
		}
	}
}

func (b *websocketBridge) connectionEnded(conn *websocket.Conn, host *core.Host, notify bool) {
	b.mu.Lock()
	current := b.conn == conn
	if current {
		b.conn, b.host = nil, nil
	}
	b.mu.Unlock()
	if current && notify && b.life.Err() == nil {
		_ = host.Send(websocketEventName, websocketEvent{Version: 1, Type: "closed"})
	}
}

func (b *websocketBridge) handleSend(call *core.HostCall) {
	request, err := decodeWebsocketSendRequest(call.Data)
	if err != nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_INVALID_REQUEST", "invalid WebSocket message"))
		return
	}
	b.mu.Lock()
	conn := b.conn
	closed := b.closed
	b.mu.Unlock()
	if closed {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	if conn == nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_NOT_CONNECTED", "WebSocket is not connected"))
		return
	}
	go func() {
		_ = conn.SetWriteDeadline(time.Now().Add(websocketWriteTimeout))
		if err := websocket.Message.Send(conn, request.Data); err != nil {
			call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_SEND_FAILED", "WebSocket send failed"))
			return
		}
		call.Resolve(map[string]any{"version": 1, "sent": len(request.Data)})
	}()
}

func (b *websocketBridge) handleClose(call *core.HostCall) {
	_, err := decodeWebsocketCloseRequest(call.Data)
	if err != nil {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_INVALID_REQUEST", "invalid WebSocket close request"))
		return
	}
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		call.Reject(websocketError("ERR_NSPARK_WEBSOCKET_CLOSED", "WebSocket session is closed"))
		return
	}
	b.mu.Lock()
	b.generation++
	conn, cancel := b.conn, b.dialCancel
	b.conn, b.host, b.dialCancel = nil, nil, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	closeWebsocketConnection(conn)
	call.Resolve(map[string]any{"version": 1, "closed": true})
}

func (b *websocketBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.generation++
	hosts := make([]*core.Host, 0, len(b.attached))
	for host := range b.attached {
		hosts = append(hosts, host)
	}
	b.attached = make(map[*core.Host]struct{})
	conn := b.conn
	cancel := b.dialCancel
	b.conn, b.host = nil, nil
	b.dialCancel = nil
	b.mu.Unlock()
	for _, host := range hosts {
		host.RemoveHandler(websocketConnectMethod)
		host.RemoveHandler(websocketSendMethod)
		host.RemoveHandler(websocketCloseMethod)
	}
	closeWebsocketConnection(conn)
	if cancel != nil {
		cancel()
	}
}

// closeWebsocketConnection 先打断读写，避免关闭帧等待无响应对端时阻塞图线程。
func closeWebsocketConnection(conn *websocket.Conn) {
	if conn != nil {
		_ = conn.SetDeadline(time.Now())
		_ = conn.Close()
	}
}

func decodeWebsocketConnectRequest(data any) (websocketConnectRequest, error) {
	schema, err := websocketRequestSchema(websocketConnectMethod)
	if err != nil || schema.Validate(data) != nil {
		return websocketConnectRequest{}, errors.New("invalid request")
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return websocketConnectRequest{}, errors.New("invalid request")
	}
	var request websocketConnectRequest
	if json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)) != nil || request.Version != 1 {
		return websocketConnectRequest{}, errors.New("invalid request")
	}
	location, err := url.ParseRequestURI(request.URL)
	if err != nil || (location.Scheme != "ws" && location.Scheme != "wss") || location.Host == "" || location.User != nil || location.Fragment != "" || strings.ContainsRune(request.URL, '#') {
		return websocketConnectRequest{}, errors.New("invalid request")
	}
	if request.Origin != "" {
		origin, err := url.ParseRequestURI(request.Origin)
		if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.Path != "" {
			return websocketConnectRequest{}, errors.New("invalid request")
		}
	}
	for _, protocol := range request.Protocols {
		if protocol == "" || len(protocol) > 128 || !websocketProtocolToken(protocol) {
			return websocketConnectRequest{}, errors.New("invalid request")
		}
	}
	return request, nil
}

// websocketProtocolToken 只接受 RFC 6455 子协议 token 字符，避免把任意头字段交给握手器。
func websocketProtocolToken(protocol string) bool {
	for _, value := range []byte(protocol) {
		if 'a' <= value && value <= 'z' || 'A' <= value && value <= 'Z' || '0' <= value && value <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(value)) {
			continue
		}
		return false
	}
	return true
}

func decodeWebsocketSendRequest(data any) (websocketSendRequest, error) {
	schema, err := websocketRequestSchema(websocketSendMethod)
	if err != nil || schema.Validate(data) != nil {
		return websocketSendRequest{}, errors.New("invalid request")
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return websocketSendRequest{}, errors.New("invalid request")
	}
	var request websocketSendRequest
	if json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)) != nil || request.Version != 1 || len(request.Data) > websocketMaxMessage || !utf8.ValidString(request.Data) {
		return websocketSendRequest{}, errors.New("invalid request")
	}
	return request, nil
}

func decodeWebsocketCloseRequest(data any) (websocketCloseRequest, error) {
	schema, err := websocketRequestSchema(websocketCloseMethod)
	if err != nil || schema.Validate(data) != nil {
		return websocketCloseRequest{}, errors.New("invalid request")
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return websocketCloseRequest{}, errors.New("invalid request")
	}
	var request websocketCloseRequest
	if json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)) != nil || request.Version != 1 {
		return websocketCloseRequest{}, errors.New("invalid request")
	}
	return request, nil
}

func websocketRequestSchema(method string) (*jsonschema.Resolved, error) {
	version := &jsonschema.Schema{Type: "integer", Enum: []any{1}}
	properties := map[string]*jsonschema.Schema{"version": version}
	var required []string
	switch method {
	case websocketConnectMethod:
		properties["url"] = &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(2048)}
		properties["origin"] = &jsonschema.Schema{Type: "string", MaxLength: jsonschema.Ptr(2048)}
		properties["protocols"] = &jsonschema.Schema{Type: "array", MaxItems: jsonschema.Ptr(16), Items: &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128)}}
		required = []string{"version", "url"}
	case websocketSendMethod:
		properties["data"] = &jsonschema.Schema{Type: "string", MaxLength: jsonschema.Ptr(websocketMaxMessage)}
		required = []string{"version", "data"}
	case websocketCloseMethod:
		required = []string{"version"}
	default:
		return nil, errors.New("unknown WebSocket method")
	}
	return (&jsonschema.Schema{Type: "object", Properties: properties, Required: required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}).Resolve(nil)
}

func websocketError(code, message string) *core.Error {
	return &core.Error{Code: code, Message: message}
}
