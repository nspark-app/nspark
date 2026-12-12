package runtime

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

const (
	// PluginStorageVersion 是持久化键值 Host API 的独立版本。
	PluginStorageVersion = 1
	// PluginStorageGetItemMethod 读取当前插件空间中的一个键。
	PluginStorageGetItemMethod = "plugin.storage.getItem"
	// PluginStorageSetItemMethod 原子提交一个键值。
	PluginStorageSetItemMethod = "plugin.storage.setItem"
	// PluginStorageRemoveItemMethod 删除当前插件空间中的一个键。
	PluginStorageRemoveItemMethod = "plugin.storage.removeItem"
	// PluginStorageKeysMethod 列出当前插件空间中的键。
	PluginStorageKeysMethod = "plugin.storage.keys"
	// PluginStorageClearMethod 清空当前插件空间的 KV 数据。
	PluginStorageClearMethod = "plugin.storage.clear"
	// PluginStorageGetTempDirectoryMethod 查询当前插件共享的宿主管理临时目录。
	PluginStorageGetTempDirectoryMethod = "plugin.storage.getTempDirectory"

	storageOperationTimeout        = 25 * time.Second
	storageMaxConcurrentOperations = 4
)

var (
	// ErrStorageInvalidRequest 表示请求版本、字段或字段类型不符合合同。
	ErrStorageInvalidRequest = errors.New("plugin runtime: invalid storage request")
	// ErrStorageClosed 表示当前会话已关闭或取消。
	ErrStorageClosed = errors.New("plugin runtime: storage bridge is closed")
	// ErrStorageBusy 表示当前会话并发存储请求已达到上限。
	ErrStorageBusy = errors.New("plugin runtime: storage operation limit reached")
	// ErrStorageFailed 表示本地存储读写或数据校验失败。
	ErrStorageFailed = errors.New("plugin runtime: storage operation failed")
)

type storageRequest struct {
	Version int    `json:"version"`
	Key     string `json:"key,omitzero"`
	Value   string `json:"value,omitzero"`
}

type storageMutationResponse struct {
	Version int `json:"version"`
}

type storageGetItemResponse struct {
	Version int    `json:"version"`
	Found   bool   `json:"found"`
	Value   string `json:"value"`
}

type storageKeysResponse struct {
	Version int      `json:"version"`
	Keys    []string `json:"keys"`
}

type storageTempDirectoryResponse struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
}

type storageBridge struct {
	mu        sync.Mutex
	closed    bool
	life      context.Context
	store     *pluginstorage.Plugin
	slots     chan struct{}
	attached  map[*core.Host]struct{}
	temporary bool
}

func newStorageBridge(life context.Context, store *pluginstorage.Plugin) *storageBridge {
	return &storageBridge{
		life: life, store: store, slots: make(chan struct{}, storageMaxConcurrentOperations),
		attached:  make(map[*core.Host]struct{}),
		temporary: store.HasTemporaryDirectory(),
	}
}

// newMigrationStorageBridge 不因调用方误传正式存储而把临时目录开放给迁移代码。
func newMigrationStorageBridge(life context.Context, store *pluginstorage.Plugin) *storageBridge {
	bridge := newStorageBridge(life, store)
	bridge.temporary = false
	return bridge
}

func (b *storageBridge) methods() []string {
	if b == nil || b.store == nil {
		return nil
	}
	methods := []string{
		PluginStorageGetItemMethod, PluginStorageSetItemMethod, PluginStorageRemoveItemMethod,
		PluginStorageKeysMethod, PluginStorageClearMethod,
	}
	if b.temporary {
		methods = append(methods, PluginStorageGetTempDirectoryMethod)
	}
	return methods
}

func (b *storageBridge) attach(host *core.Host) {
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
	host.Handle(PluginStorageGetItemMethod, b.handleGetItem)
	host.Handle(PluginStorageSetItemMethod, b.handleSetItem)
	host.Handle(PluginStorageRemoveItemMethod, b.handleRemoveItem)
	host.Handle(PluginStorageKeysMethod, b.handleKeys)
	host.Handle(PluginStorageClearMethod, b.handleClear)
	if b.temporary {
		host.Handle(PluginStorageGetTempDirectoryMethod, b.handleGetTempDirectory)
	}
}

func (b *storageBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if _, exists := b.attached[host]; exists {
		delete(b.attached, host)
		b.removeFrom(host)
	}
	b.mu.Unlock()
}

func (b *storageBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	for host := range b.attached {
		b.removeFrom(host)
	}
	b.attached = make(map[*core.Host]struct{})
	b.mu.Unlock()
}

func (b *storageBridge) removeFrom(host *core.Host) {
	host.RemoveHandler(PluginStorageGetItemMethod)
	host.RemoveHandler(PluginStorageSetItemMethod)
	host.RemoveHandler(PluginStorageRemoveItemMethod)
	host.RemoveHandler(PluginStorageKeysMethod)
	host.RemoveHandler(PluginStorageClearMethod)
	host.RemoveHandler(PluginStorageGetTempDirectoryMethod)
}

func (b *storageBridge) handleGetItem(call *core.HostCall) {
	request, err := decodeStorageRequest(call.Data, PluginStorageGetItemMethod)
	if err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	b.run(call, func(ctx context.Context) (any, error) {
		value, found, err := b.store.GetItem(ctx, request.Key)
		if err != nil {
			return nil, err
		}
		return storageGetItemResponse{Version: PluginStorageVersion, Found: found, Value: value}, nil
	})
}

func (b *storageBridge) handleSetItem(call *core.HostCall) {
	request, err := decodeStorageRequest(call.Data, PluginStorageSetItemMethod)
	if err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	b.run(call, func(ctx context.Context) (any, error) {
		if err := b.store.SetItem(ctx, request.Key, request.Value); err != nil {
			return nil, err
		}
		return storageMutationResponse{Version: PluginStorageVersion}, nil
	})
}

func (b *storageBridge) handleRemoveItem(call *core.HostCall) {
	request, err := decodeStorageRequest(call.Data, PluginStorageRemoveItemMethod)
	if err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	b.run(call, func(ctx context.Context) (any, error) {
		if err := b.store.RemoveItem(ctx, request.Key); err != nil {
			return nil, err
		}
		return storageMutationResponse{Version: PluginStorageVersion}, nil
	})
}

func (b *storageBridge) handleKeys(call *core.HostCall) {
	if _, err := decodeStorageRequest(call.Data, PluginStorageKeysMethod); err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	b.run(call, func(ctx context.Context) (any, error) {
		keys, err := b.store.Keys(ctx)
		if err != nil {
			return nil, err
		}
		return storageKeysResponse{Version: PluginStorageVersion, Keys: keys}, nil
	})
}

func (b *storageBridge) handleClear(call *core.HostCall) {
	if _, err := decodeStorageRequest(call.Data, PluginStorageClearMethod); err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	b.run(call, func(ctx context.Context) (any, error) {
		if err := b.store.Clear(ctx); err != nil {
			return nil, err
		}
		return storageMutationResponse{Version: PluginStorageVersion}, nil
	})
}

func (bridge *storageBridge) handleGetTempDirectory(call *core.HostCall) {
	if !bridge.temporary {
		call.Reject(&core.Error{Code: core.CodeDenied, Message: "temporary directory is unavailable"})
		return
	}
	if _, err := decodeStorageRequest(call.Data, PluginStorageGetTempDirectoryMethod); err != nil {
		call.Reject(storageOperationError(err))
		return
	}
	bridge.run(call, func(ctx context.Context) (any, error) {
		directory, err := bridge.store.TemporaryDirectory(ctx)
		if err != nil {
			return nil, err
		}
		return storageTempDirectoryResponse{Version: PluginStorageVersion, Path: directory}, nil
	})
}

func (b *storageBridge) run(call *core.HostCall, operation func(context.Context) (any, error)) {
	if call.IsPost() {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		call.Reject(storageOperationError(ErrStorageClosed))
		return
	}
	life := b.life
	b.mu.Unlock()
	select {
	case b.slots <- struct{}{}:
	default:
		call.Reject(storageOperationError(ErrStorageBusy))
		return
	}

	go func() {
		defer func() { <-b.slots }()
		ctx, cancel := context.WithTimeout(life, storageOperationTimeout)
		defer cancel()
		result, err := operation(ctx)
		if err != nil {
			call.Reject(storageOperationError(err))
			return
		}
		call.Resolve(result)
	}()
}

func (s *Session) migrateLegacyStorage(cx *core.Scope) (retErr error) {
	if s == nil || cx == nil || s.storage == nil {
		return nil
	}
	cx.Run(func() {
		legacyScope := cx.Child()
		legacyScope.Run(func() {
			legacyScope.ProvideStorage(s.identity.PluginID, 0)
			legacy := legacyScope.Storage()
			keys := legacy.Keys()
			if err := legacy.Err(); err != nil {
				retErr = fmt.Errorf("plugin runtime: read legacy plugin storage: %w", err)
				return
			}
			for _, key := range keys {
				if err := s.life.Err(); err != nil {
					retErr = context.Cause(s.life)
					return
				}
				if _, found, err := s.storage.store.GetItem(s.life, key); err != nil {
					retErr = fmt.Errorf("plugin runtime: inspect migrated plugin storage: %w", err)
					return
				} else if found {
					continue
				}
				value, found := legacy.GetItem(key)
				if !found {
					continue
				}
				if err := s.storage.store.SetItem(s.life, key, value); err != nil {
					retErr = fmt.Errorf("plugin runtime: migrate plugin storage: %w", err)
					return
				}
			}
			if retErr == nil && len(keys) != 0 {
				legacy.Clear()
				if err := legacy.Err(); err != nil {
					retErr = fmt.Errorf("plugin runtime: clear legacy plugin storage: %w", err)
				}
			}
		})
		legacyScope.Dispose()
	})
	return retErr
}

func decodeStorageRequest(data any, method string) (storageRequest, error) {
	schema, err := storageRequestSchema(method)
	if err != nil {
		return storageRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return storageRequest{}, ErrStorageInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return storageRequest{}, ErrStorageInvalidRequest
	}
	var request storageRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil ||
		request.Version != PluginStorageVersion {
		return storageRequest{}, ErrStorageInvalidRequest
	}
	return request, nil
}

func storageOperationError(err error) error {
	switch {
	case errors.Is(err, ErrStorageInvalidRequest), errors.Is(err, pluginstorage.ErrInvalidEntry):
		return &core.Error{Code: StorageInvalidRequestCode, Message: "invalid storage request"}
	case errors.Is(err, ErrStorageBusy):
		return &core.Error{Code: StorageBusyCode, Message: "too many storage operations"}
	case errors.Is(err, ErrStorageClosed), errors.Is(err, context.Canceled), errors.Is(err, pluginstorage.ErrClosed):
		return &core.Error{Code: StorageClosedCode, Message: "storage is closed"}
	case errors.Is(err, context.DeadlineExceeded):
		return &core.Error{Code: core.CodeTimedOut, Message: "storage operation timed out"}
	case errors.Is(err, os.ErrPermission):
		return &core.Error{Code: core.CodeDenied, Message: "storage access was denied"}
	default:
		return &core.Error{Code: StorageFailedCode, Message: "storage operation failed"}
	}
}

const (
	StorageInvalidRequestCode = "ERR_NSPARK_STORAGE_INVALID_REQUEST"
	StorageClosedCode         = "ERR_NSPARK_STORAGE_CLOSED"
	StorageBusyCode           = "ERR_NSPARK_STORAGE_BUSY"
	StorageFailedCode         = "ERR_NSPARK_STORAGE_FAILED"
)

var storageSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	version := &jsonschema.Schema{Type: "integer", Enum: []any{PluginStorageVersion}}
	key := &jsonschema.Schema{Type: "string"}
	value := &jsonschema.Schema{Type: "string"}
	schemas := make(map[string]*jsonschema.Resolved, 6)
	for method, fields := range map[string]map[string]*jsonschema.Schema{
		PluginStorageGetItemMethod:          {"version": version, "key": key},
		PluginStorageSetItemMethod:          {"version": version, "key": key, "value": value},
		PluginStorageRemoveItemMethod:       {"version": version, "key": key},
		PluginStorageKeysMethod:             {"version": version},
		PluginStorageClearMethod:            {"version": version},
		PluginStorageGetTempDirectoryMethod: {"version": version},
	} {
		required := make([]string, 0, len(fields))
		for name := range fields {
			required = append(required, name)
		}
		schema, err := (&jsonschema.Schema{
			Type: "object", Properties: fields, Required: required,
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		}).Resolve(nil)
		if err != nil {
			return nil, err
		}
		schemas[method] = schema
	}
	return schemas, nil
})

func storageRequestSchema(method string) (*jsonschema.Resolved, error) {
	schemas, err := storageSchemas()
	if err != nil {
		return nil, fmt.Errorf("plugin storage: resolve schema: %w", err)
	}
	schema := schemas[method]
	if schema == nil {
		return nil, ErrStorageInvalidRequest
	}
	return schema, nil
}
