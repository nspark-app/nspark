package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// ResourceVersion 是已安装插件包内资源 Host API 的独立版本。
	ResourceVersion = 1
	// ResourceReadMethod 读取当前插件固定安装事务中的单个资源。
	ResourceReadMethod = "plugin.resource.read"

	// ResourceMaxBytes 限制单次资源读取，避免 Base64 响应挤占 TSX 运行时内存。
	ResourceMaxBytes      int64 = 16 << 20
	resourceMaxPathLength       = 1024
	resourceMaxConcurrent       = 4
)

const resourceOperationTimeout = filesystemOperationTimeout

const (
	ResourceInvalidRequestCode = "ERR_NSPARK_RESOURCE_INVALID_REQUEST"
	ResourceClosedCode         = "ERR_NSPARK_RESOURCE_CLOSED"
	ResourceTooLargeCode       = "ERR_NSPARK_RESOURCE_TOO_LARGE"
	ResourceBusyCode           = "ERR_NSPARK_RESOURCE_BUSY"
	ResourceFailedCode         = "ERR_NSPARK_RESOURCE_FAILED"
)

var (
	ErrResourceInvalidRequest = errors.New("plugin runtime: invalid package resource request")
)

// ResourceReader 只读取宿主指定插件 ID 与安装事务中的包内资源。
type ResourceReader interface {
	ReadResource(ctx context.Context, id, expectedTransactionID, resourcePath string,
		policy install.ResourcePolicy) (install.Resource, error)
}

type resourceReadRequest struct {
	Version  int    `json:"version"`
	Path     string `json:"path"`
	MaxBytes int64  `json:"maxBytes,omitzero"`
}

type resourceReadResponse struct {
	Version int    `json:"version"`
	Data    string `json:"data"`
	Bytes   int64  `json:"bytes"`
}

type resourceHostContext struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// resourceBridge 只向普通已安装会话提供固定事务的包内资源，不授权用户文件访问。
type resourceBridge struct {
	mu       sync.Mutex
	closed   bool
	life     context.Context
	cancel   context.CancelFunc
	identity Identity
	reader   ResourceReader
	manifest int64
	slots    chan struct{}
	attached map[*core.Host]resourceHostContext
}

func newResourceBridge(life context.Context, identity Identity, reader ResourceReader, manifestBytes int64) *resourceBridge {
	resourceLife, cancel := context.WithCancel(life)
	return &resourceBridge{
		life: resourceLife, cancel: cancel, identity: identity, reader: reader, manifest: manifestBytes,
		slots: make(chan struct{}, resourceMaxConcurrent), attached: make(map[*core.Host]resourceHostContext),
	}
}

func (bridge *resourceBridge) methods() []string {
	if bridge == nil || bridge.reader == nil {
		return nil
	}
	return []string{ResourceReadMethod}
}

func (bridge *resourceBridge) attach(host *core.Host) {
	if bridge == nil || host == nil {
		return
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.closed || bridge.reader == nil {
		return
	}
	if _, exists := bridge.attached[host]; exists {
		return
	}
	hostLife, hostCancel := context.WithCancel(bridge.life)
	bridge.attached[host] = resourceHostContext{ctx: hostLife, cancel: hostCancel}
	host.Handle(ResourceReadMethod, func(call *core.HostCall) {
		bridge.handleRead(hostLife, call)
	})
}

func (bridge *resourceBridge) detach(host *core.Host) {
	if bridge == nil || host == nil {
		return
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	hostContext, exists := bridge.attached[host]
	if !exists {
		return
	}
	delete(bridge.attached, host)
	hostContext.cancel()
	host.RemoveHandler(ResourceReadMethod)
}

func (bridge *resourceBridge) handleRead(life context.Context, call *core.HostCall) {
	if life == nil || life.Err() != nil {
		call.Reject(resourceHostError(ResourceClosedCode, "resource access is closed"))
		return
	}
	request, err := decodeResourceReadRequest(call.Data)
	if err != nil {
		call.Reject(resourceOperationError(err))
		return
	}
	if life.Err() != nil {
		call.Reject(resourceHostError(ResourceClosedCode, "resource access is closed"))
		return
	}
	select {
	case bridge.slots <- struct{}{}:
	default:
		call.Reject(resourceHostError(ResourceBusyCode, "too many resource reads"))
		return
	}

	go func() {
		defer func() { <-bridge.slots }()
		ctx, cancel := context.WithTimeout(life, resourceOperationTimeout)
		defer cancel()
		resource, err := bridge.readResource(ctx, request)
		if err != nil {
			call.Reject(resourceOperationError(err))
			return
		}
		if err := ctx.Err(); err != nil {
			call.Reject(resourceOperationError(err))
			return
		}
		data := base64.StdEncoding.EncodeToString(resource.Data)
		if err := ctx.Err(); err != nil {
			call.Reject(resourceOperationError(err))
			return
		}
		call.Resolve(resourceReadResponse{
			Version: ResourceVersion,
			Data:    data,
			Bytes:   int64(len(resource.Data)),
		})
	}()
}

func (bridge *resourceBridge) readResource(ctx context.Context, request resourceReadRequest) (install.Resource, error) {
	if err := ctx.Err(); err != nil {
		return install.Resource{}, err
	}
	limit := request.MaxBytes
	if limit == 0 {
		limit = ResourceMaxBytes
	}
	if limit < 0 || limit > ResourceMaxBytes {
		return install.Resource{}, install.ErrResourceTooLarge
	}
	resource, err := bridge.reader.ReadResource(ctx, bridge.identity.PluginID, bridge.identity.TransactionID, request.Path,
		install.ResourcePolicy{
			ManifestBytes: bridge.manifest,
			ResourceBytes: limit,
			Host: manifest.Host{
				APIVersion: 1, NSGoVersion: "0.5.0", Capabilities: capability.Supported(),
			},
		})
	if err != nil {
		return install.Resource{}, err
	}
	if err := ctx.Err(); err != nil {
		return install.Resource{}, err
	}
	if resource.Record.Manifest.ID != bridge.identity.PluginID || resource.Record.TransactionID != bridge.identity.TransactionID ||
		resource.Path != request.Path {
		return install.Resource{}, fmt.Errorf("%w: resource reader identity mismatch", install.ErrInvalidResource)
	}
	if int64(len(resource.Data)) > limit {
		return install.Resource{}, install.ErrResourceTooLarge
	}

	return resource, nil
}

func (bridge *resourceBridge) close() {
	if bridge == nil {
		return
	}
	bridge.mu.Lock()
	if bridge.closed {
		bridge.mu.Unlock()
		return
	}
	bridge.closed = true
	if bridge.cancel != nil {
		bridge.cancel()
	}
	for host, hostContext := range bridge.attached {
		hostContext.cancel()
		host.RemoveHandler(ResourceReadMethod)
	}
	bridge.attached = make(map[*core.Host]resourceHostContext)
	bridge.mu.Unlock()
}

func decodeResourceReadRequest(data any) (resourceReadRequest, error) {
	schema, err := resolveResourceRequestSchema()
	if err != nil {
		return resourceReadRequest{}, fmt.Errorf("resource: resolve schema: %w", err)
	}
	if err := schema.Validate(data); err != nil {
		return resourceReadRequest{}, ErrResourceInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return resourceReadRequest{}, ErrResourceInvalidRequest
	}
	var request resourceReadRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil || request.Version != ResourceVersion {
		return resourceReadRequest{}, ErrResourceInvalidRequest
	}
	if err := validateResourceRequestPath(request.Path); err != nil {
		return resourceReadRequest{}, err
	}
	if request.MaxBytes < 0 || request.MaxBytes > ResourceMaxBytes {
		return resourceReadRequest{}, install.ErrResourceTooLarge
	}

	return request, nil
}

func validateResourceRequestPath(resourcePath string) error {
	if !utf8.ValidString(resourcePath) || utf8.RuneCountInString(resourcePath) > resourceMaxPathLength {
		return ErrResourceInvalidRequest
	}
	canonical, err := archive.NormalizePath(resourcePath)
	if err != nil || canonical != resourcePath {
		return ErrResourceInvalidRequest
	}

	return nil
}

var resolveResourceRequestSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version":  {Type: "integer", Enum: []any{ResourceVersion}},
			"path":     {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(resourceMaxPathLength)},
			"maxBytes": {Type: "integer"},
		},
		Required:             []string{"version", "path"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

func resourceHostError(code, message string) *core.Error {
	return &core.Error{Code: code, Message: message}
}

func resourceOperationError(err error) error {
	switch {
	case errors.Is(err, ErrResourceInvalidRequest), errors.Is(err, install.ErrInvalidResourcePath):
		return resourceHostError(ResourceInvalidRequestCode, "invalid resource request")
	case errors.Is(err, install.ErrResourceTooLarge):
		return resourceHostError(ResourceTooLargeCode, "resource exceeds the per-operation limit")
	case errors.Is(err, install.ErrStoreClosed), errors.Is(err, context.Canceled):
		return resourceHostError(ResourceClosedCode, "resource access is closed")
	case errors.Is(err, context.DeadlineExceeded):
		return resourceHostError(core.CodeTimedOut, "resource read timed out")
	case errors.Is(err, install.ErrMissingResource):
		return resourceHostError(core.CodeNotFound, "resource was not found")
	default:
		return resourceHostError(ResourceFailedCode, "resource could not be read")
	}
}
