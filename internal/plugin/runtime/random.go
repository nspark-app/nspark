package runtime

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	// PluginRandomBytesMethod 向普通插件会话提供受长度上限约束的安全随机字节。
	PluginRandomBytesMethod = "plugin.random.bytes"
	pluginRandomVersion     = 1
	pluginRandomMaxBytes    = 4096
)

var (
	ErrRandomInvalidRequest = errors.New("plugin runtime: invalid random request")
	ErrRandomClosed         = errors.New("plugin runtime: random bridge is closed")
)

type randomBytesRequest struct {
	Version int `json:"version"`
	Length  int `json:"length"`
}

type randomBytesResponse struct {
	Version int   `json:"version"`
	Bytes   []int `json:"bytes"`
}

type randomBridge struct {
	mu       sync.Mutex
	closed   bool
	attached map[*core.Host]struct{}
}

func newRandomBridge() *randomBridge {
	return &randomBridge{attached: make(map[*core.Host]struct{})}
}

func (*randomBridge) methods() []string { return []string{PluginRandomBytesMethod} }

func (b *randomBridge) attach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if _, exists := b.attached[host]; exists {
		return
	}
	b.attached[host] = struct{}{}
	host.Handle(PluginRandomBytesMethod, b.handle)
}

func (b *randomBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if _, exists := b.attached[host]; exists {
		delete(b.attached, host)
		host.RemoveHandler(PluginRandomBytesMethod)
	}
	b.mu.Unlock()
}

func (b *randomBridge) handle(call *core.HostCall) {
	request, err := decodeRandomBytesRequest(call.Data)
	if err != nil {
		call.Reject(&core.Error{Code: "ERR_NSPARK_RANDOM_INVALID_REQUEST", Message: ErrRandomInvalidRequest.Error()})
		return
	}
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		call.Reject(&core.Error{Code: "ERR_NSPARK_RANDOM_CLOSED", Message: ErrRandomClosed.Error()})
		return
	}
	go func() {
		bytes := make([]byte, request.Length)
		if _, err := rand.Read(bytes); err != nil {
			call.Reject(&core.Error{Code: "ERR_NSPARK_RANDOM_FAILED", Message: "secure random generation failed"})
			return
		}
		values := make([]int, len(bytes))
		for index, value := range bytes {
			values[index] = int(value)
		}
		call.Resolve(randomBytesResponse{Version: pluginRandomVersion, Bytes: values})
	}()
}

func (b *randomBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	hosts := make([]*core.Host, 0, len(b.attached))
	for host := range b.attached {
		hosts = append(hosts, host)
	}
	b.attached = make(map[*core.Host]struct{})
	b.mu.Unlock()
	for _, host := range hosts {
		host.RemoveHandler(PluginRandomBytesMethod)
	}
}

func decodeRandomBytesRequest(data any) (randomBytesRequest, error) {
	schema, err := (&jsonschema.Schema{
		Type: "object", Required: []string{"version", "length"},
		Properties: map[string]*jsonschema.Schema{
			"version": {Type: "integer", Enum: []any{pluginRandomVersion}},
			"length":  {Type: "integer", Minimum: jsonschema.Ptr(float64(1)), Maximum: jsonschema.Ptr(float64(pluginRandomMaxBytes))},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil || schema.Validate(data) != nil {
		return randomBytesRequest{}, ErrRandomInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return randomBytesRequest{}, ErrRandomInvalidRequest
	}
	var request randomBytesRequest
	if json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)) != nil || request.Version != pluginRandomVersion {
		return randomBytesRequest{}, ErrRandomInvalidRequest
	}
	return request, nil
}
