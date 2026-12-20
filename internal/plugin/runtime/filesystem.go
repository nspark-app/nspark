package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

const (
	// FilesystemVersion 是通用文件 Host API 的独立版本，不等同于 NSGo 版本。
	FilesystemVersion = 1
	// FilesystemReadMethod 读取一个普通文件并以 base64 返回字节。
	FilesystemReadMethod = "filesystem.read"
	// FilesystemWriteMethod 将 UTF-8 或 base64 内容原子写入一个普通文件。
	FilesystemWriteMethod = "filesystem.write"
	// FilesystemPickMethod 使用系统文件选择器读取所选文件字节。
	FilesystemPickMethod = "filesystem.pick"
	// FilesystemSaveMethod 使用系统保存对话框写入插件提供的字节。
	FilesystemSaveMethod = "filesystem.save"

	// FilesystemMaxBytes 是一次读写允许处理的原始字节数；不构成每插件总配额。
	FilesystemMaxBytes int64 = 32 << 20
	// FilesystemMaxPathUTF16Units 限制路径输入，避免把超长路径交给 Windows API。
	FilesystemMaxPathUTF16Units = 32767
	filesystemOperationTimeout  = 25 * time.Second
	filesystemPickerTimeout     = 10 * time.Minute
	// filesystemMaxConcurrentOperations 限制单个会话同时进行的文件操作数。
	filesystemMaxConcurrentOperations = 4
)

var (
	// ErrFilesystemClosed 表示会话已经关闭，未完成的文件请求不会再提交结果。
	ErrFilesystemClosed = errors.New("plugin runtime: filesystem bridge is closed")
	// ErrFilesystemInvalidRequest 表示请求版本、路径、编码或大小不符合合同。
	ErrFilesystemInvalidRequest = errors.New("plugin runtime: invalid filesystem request")
	// ErrFilesystemTooLarge 表示文件或请求超过一次操作的字节上限。
	ErrFilesystemTooLarge = errors.New("plugin runtime: filesystem request is too large")
	// ErrFilesystemBusy 表示会话中的文件操作已达到并发上限。
	ErrFilesystemBusy = errors.New("plugin runtime: filesystem operation limit reached")
	// ErrFilesystemChanged 表示读取期间文件大小发生变化，结果被丢弃。
	ErrFilesystemChanged = errors.New("plugin runtime: filesystem file changed during read")
)

type filesystemReadRequest struct {
	Version  int    `json:"version"`
	Path     string `json:"path"`
	MaxBytes int64  `json:"maxBytes,omitzero"`
}

type filesystemReadResponse struct {
	Version int    `json:"version"`
	Data    string `json:"data"`
	Bytes   int64  `json:"bytes"`
}

type filesystemWriteRequest struct {
	Version  int    `json:"version"`
	Path     string `json:"path"`
	Data     string `json:"data"`
	Encoding string `json:"encoding,omitzero"`
}

type filesystemWriteResponse struct {
	Version int   `json:"version"`
	Bytes   int64 `json:"bytes"`
}

type filesystemPickRequest struct {
	Version   int      `json:"version"`
	Multiple  bool     `json:"multiple,omitzero"`
	Types     []string `json:"types,omitzero"`
	TypesName string   `json:"typesName,omitzero"`
	Title     string   `json:"title,omitzero"`
	Button    string   `json:"button,omitzero"`
	MaxBytes  int64    `json:"maxBytes,omitzero"`
}

type filesystemPickedFile struct {
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Data  string `json:"data"`
	Bytes int64  `json:"bytes"`
}

type filesystemPickResponse struct {
	Version  int                    `json:"version"`
	Canceled bool                   `json:"canceled,omitzero"`
	Files    []filesystemPickedFile `json:"files,omitzero"`
}

type filesystemSaveRequest struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	MIME    string `json:"mime,omitzero"`
	Data    string `json:"data"`
}

type filesystemSaveResponse struct {
	Version int   `json:"version"`
	Saved   bool  `json:"saved"`
	Bytes   int64 `json:"bytes"`
}

// filesystemBridge 是绑定一个 PluginSession 的窄 Host 桥。
//
// 它只在宿主已授予对应 capability 时注册方法；请求正文经过 JSON schema
// 和类型解码后才进入后台 I/O。桥不保存文件句柄、不接受 pluginID，错误也不
// 把绝对路径回显给插件。读写锁保证同一会话中的并发写入不会观察到半份文件。
type filesystemBridge struct {
	gate     *permissionGate
	mu       sync.Mutex
	closed   bool
	life     context.Context
	ioMu     sync.RWMutex
	slots    chan struct{}
	attached map[*core.Host]*core.Scope
	read     bool
	write    bool
}

func newFilesystemBridge(life context.Context, granted []string) *filesystemBridge {
	return &filesystemBridge{
		life:     life,
		slots:    make(chan struct{}, filesystemMaxConcurrentOperations),
		attached: make(map[*core.Host]*core.Scope),
		read:     containsCapability(granted, capability.FilesystemRead),
		write:    containsCapability(granted, capability.FilesystemWrite),
	}
}

func containsCapability(capabilities []string, wanted string) bool {
	for _, value := range capabilities {
		if value == wanted {
			return true
		}
	}

	return false
}

func (b *filesystemBridge) methods() []string {
	if b == nil {
		return nil
	}
	methods := make([]string, 0, 4)
	if b.read {
		methods = append(methods, FilesystemReadMethod, FilesystemPickMethod)
	}
	if b.write {
		methods = append(methods, FilesystemWriteMethod, FilesystemSaveMethod)
	}

	return methods
}

// attach 把固定处理器接到本会话最终使用的 Host。标题栏 Host 与入口 Host
// 都可能在 Mount 前确定，因此这里允许在未执行插件代码前切换一次承载 Host。
func (b *filesystemBridge) attach(host *core.Host, scope *core.Scope) {
	if b == nil || host == nil || scope == nil {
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
	b.attached[host] = scope
	read, write := b.read, b.write
	if read {
		host.Handle(FilesystemReadMethod, b.handleRead)
		host.Handle(FilesystemPickMethod, func(call *core.HostCall) { b.handlePick(scope, call) })
	}
	if write {
		host.Handle(FilesystemWriteMethod, b.handleWrite)
		host.Handle(FilesystemSaveMethod, func(call *core.HostCall) { b.handleSave(scope, call) })
	}
	b.mu.Unlock()
}

func (b *filesystemBridge) removeFrom(host *core.Host, read, write bool) {
	if host == nil {
		return
	}
	if read {
		host.RemoveHandler(FilesystemReadMethod)
		host.RemoveHandler(FilesystemPickMethod)
	}
	if write {
		host.RemoveHandler(FilesystemWriteMethod)
		host.RemoveHandler(FilesystemSaveMethod)
	}
}

// detach removes handlers for a view that has been disposed while the session
// remains alive. This keeps child-window Hosts from being retained until the
// whole plugin session closes.
func (b *filesystemBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if _, exists := b.attached[host]; !exists {
		b.mu.Unlock()
		return
	}
	delete(b.attached, host)
	read, write := b.read, b.write
	b.removeFrom(host, read, write)
	b.mu.Unlock()
}

func (b *filesystemBridge) handleRead(call *core.HostCall) {
	request, err := decodeFilesystemReadRequest(call.Data)
	if err != nil {
		call.Reject(filesystemOperationError(err))
		return
	}
	b.run(call, capability.FilesystemRead, func(ctx context.Context) (any, error) {
		data, err := b.readFile(ctx, request.Path, request.MaxBytes)
		if err != nil {
			return nil, err
		}

		return filesystemReadResponse{
			Version: FilesystemVersion,
			Data:    base64.StdEncoding.EncodeToString(data),
			Bytes:   int64(len(data)),
		}, nil
	})
}

func (b *filesystemBridge) handleWrite(call *core.HostCall) {
	request, err := decodeFilesystemWriteRequest(call.Data)
	if err != nil {
		call.Reject(filesystemOperationError(err))
		return
	}
	data, err := decodeFilesystemData(request.Data, request.Encoding)
	if err != nil {
		call.Reject(filesystemOperationError(err))
		return
	}
	b.run(call, capability.FilesystemWrite, func(ctx context.Context) (any, error) {
		if err := b.writeFile(ctx, request.Path, data); err != nil {
			return nil, err
		}

		return filesystemWriteResponse{Version: FilesystemVersion, Bytes: int64(len(data))}, nil
	})
}

func (b *filesystemBridge) handlePick(scope *core.Scope, call *core.HostCall) {
	request, err := decodeFilesystemPickRequest(call.Data)
	if err != nil {
		call.Reject(filesystemOperationError(err))
		return
	}
	b.runPicker(call, scope, capability.FilesystemRead, func(ctx context.Context, finish func(any, error)) {
		scope.PickFiles(core.PickFilesOptions{Multiple: request.Multiple, Limit: 4, Types: request.Types,
			TypesName: request.TypesName, Title: request.Title, Button: request.Button}, func(files []core.File, err error) {
			if err != nil {
				finish(nil, err)
				return
			}
			if len(files) == 0 {
				finish(filesystemPickResponse{Version: FilesystemVersion, Canceled: true}, nil)
				return
			}
			go func() {
				picked := make([]filesystemPickedFile, 0, len(files))
				limit, limitErr := filesystemLimit(request.MaxBytes)
				if limitErr != nil {
					finish(nil, limitErr)
					return
				}
				var total int64
				for _, file := range files {
					data, readErr := readPickedFile(ctx, file, limit-total)
					if readErr != nil {
						finish(nil, readErr)
						return
					}
					total += int64(len(data))
					picked = append(picked, filesystemPickedFile{Name: file.Name, MIME: file.MIME,
						Data: base64.StdEncoding.EncodeToString(data), Bytes: int64(len(data))})
				}
				finish(filesystemPickResponse{Version: FilesystemVersion, Files: picked}, nil)
			}()
		})
	})
}

func (b *filesystemBridge) handleSave(scope *core.Scope, call *core.HostCall) {
	request, err := decodeFilesystemSaveRequest(call.Data)
	if err != nil {
		call.Reject(filesystemOperationError(err))
		return
	}
	data, err := base64.StdEncoding.DecodeString(request.Data)
	if err != nil || int64(len(data)) > FilesystemMaxBytes {
		call.Reject(filesystemOperationError(ErrFilesystemInvalidRequest))
		return
	}
	b.runPicker(call, scope, capability.FilesystemWrite, func(_ context.Context, finish func(any, error)) {
		scope.SaveFile(core.SaveOptions{Name: request.Name, MIME: request.MIME, Data: data}, func(saved bool, _ string, err error) {
			if err != nil {
				finish(nil, err)
				return
			}
			finish(filesystemSaveResponse{Version: FilesystemVersion, Saved: saved, Bytes: int64(len(data))}, nil)
		})
	})
}

// runPicker waits off the engine goroutine for permission, then posts the
// system picker request to its owning scope. The host call is answered from
// the completion callback or canceled with the plugin session.
func (b *filesystemBridge) runPicker(call *core.HostCall, scope *core.Scope, permission string, start func(context.Context, func(any, error))) {
	if scope == nil {
		call.Reject(filesystemHostError(FilesystemFailedCode, "system file picker is unavailable"))
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		call.Reject(filesystemHostError(FilesystemClosedCode, "filesystem is closed"))
		return
	}
	life := b.life
	b.mu.Unlock()
	if life == nil {
		life = context.Background()
	}
	select {
	case b.slots <- struct{}{}:
	default:
		call.Reject(filesystemOperationError(ErrFilesystemBusy))
		return
	}
	go func() {
		defer func() { <-b.slots }()
		ctx, cancel := context.WithTimeout(life, filesystemPickerTimeout)
		defer cancel()
		stopScope := context.AfterFunc(scope.Context(), cancel)
		defer stopScope()
		if !b.gate.allow(ctx, permission) {
			call.Reject(filesystemHostError("EACCES", "filesystem permission denied"))
			return
		}
		completed := make(chan pickerResult, 1)
		var completedOnce sync.Once
		finish := func(value any, err error) {
			completedOnce.Do(func() {
				completed <- pickerResult{value: value, err: err}
			})
		}
		scope.Post(func() {
			if err := ctx.Err(); err != nil {
				finish(nil, err)
				return
			}
			start(ctx, finish)
		})
		select {
		case result := <-completed:
			if result.err != nil {
				call.Reject(filesystemOperationError(result.err))
			} else {
				call.Resolve(result.value)
			}
		case <-ctx.Done():
			call.Reject(filesystemOperationError(ctx.Err()))
		}
	}()
}

type pickerResult struct {
	value any
	err   error
}

func readPickedFile(ctx context.Context, file core.File, limit int64) ([]byte, error) {
	if limit < 0 || file.Size < 0 || file.Size > limit {
		return nil, ErrFilesystemTooLarge
	}
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrFilesystemTooLarge
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

func (b *filesystemBridge) run(call *core.HostCall, name string, operation func(context.Context) (any, error)) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		call.Reject(filesystemHostError(FilesystemClosedCode, "filesystem is closed"))
		return
	}
	life := b.life
	b.mu.Unlock()
	if life == nil {
		life = context.Background()
	}
	select {
	case b.slots <- struct{}{}:
	default:
		call.Reject(filesystemOperationError(ErrFilesystemBusy))
		return
	}

	go func() {
		defer func() { <-b.slots }()
		ctx, cancel := context.WithTimeout(life, filesystemOperationTimeout)
		defer cancel()
		if !b.gate.allow(ctx, name) {
			call.Reject(filesystemHostError("EACCES", "filesystem permission denied"))
			return
		}
		result, err := operation(ctx)
		if err != nil {
			call.Reject(filesystemOperationError(err))
			return
		}
		call.Resolve(result)
	}()
}

// close 先移除 Host 处理器，再由 Session 取消 life；已经开始的 I/O 会在
// 返回前检查 context，迟到结果只会以关闭/取消错误结束。
func (b *filesystemBridge) close() {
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
	b.attached = make(map[*core.Host]*core.Scope)
	read, write := b.read, b.write
	for _, host := range hosts {
		b.removeFrom(host, read, write)
	}
	b.mu.Unlock()
}

func (b *filesystemBridge) readFile(ctx context.Context, path string, requestedLimit int64) (data []byte, retErr error) {
	path, err := validateFilesystemPath(path)
	if err != nil {
		return nil, err
	}
	limit, err := filesystemLimit(requestedLimit)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("filesystem: target is not a regular file")
	}

	b.ioMu.RLock()
	defer b.ioMu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := file.Close(); err != nil {
			retErr = errors.Join(retErr, err)
		}
		if retErr != nil {
			data = nil
		}
	}()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("filesystem: target is not a regular file")
	}
	if info.Size() < 0 || info.Size() > limit {
		return nil, ErrFilesystemTooLarge
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrFilesystemTooLarge
	}
	if int64(len(data)) != info.Size() {
		return nil, ErrFilesystemChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return data, nil
}

func (b *filesystemBridge) writeFile(ctx context.Context, path string, data []byte) error {
	path, err := validateFilesystemPath(path)
	if err != nil {
		return err
	}
	if int64(len(data)) > FilesystemMaxBytes {
		return ErrFilesystemTooLarge
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	b.ioMu.Lock()
	defer b.ioMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("filesystem: target is not a regular file")
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	temp, err := os.CreateTemp(parent, ".nspark-filesystem-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tempName)
		}
	}()
	if err := writeFilesystemData(ctx, temp, data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	removeTemp = false

	return nil
}

func writeFilesystemData(ctx context.Context, dst io.Writer, data []byte) error {
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		written, err := dst.Write(data)
		if err != nil {
			return err
		}
		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}
		data = data[written:]
	}

	return ctx.Err()
}

// validateFilesystemPath 只做输入规范化，不把用户文件路径限制在某个宿主目录。
// 选择器只负责产生路径；此 API 的访问边界仍由用户对插件的信任决定。
func validateFilesystemPath(path string) (string, error) {
	if path == "" || !utf8.ValidString(path) || strings.IndexByte(path, 0) >= 0 ||
		len(utf16.Encode([]rune(path))) > FilesystemMaxPathUTF16Units || !filepath.IsAbs(path) {
		return "", ErrFilesystemInvalidRequest
	}
	// Windows 设备命名空间不是普通用户文件，拒绝它避免把 Host API 变成设备 I/O。
	volume := strings.ToLower(filepath.VolumeName(path))
	if strings.HasPrefix(volume, `\\.\`) || strings.HasPrefix(volume, `\\?\`) {
		return "", ErrFilesystemInvalidRequest
	}
	clean := filepath.Clean(path)
	if clean == "." || !filepath.IsAbs(clean) {
		return "", ErrFilesystemInvalidRequest
	}

	return clean, nil
}

func filesystemLimit(requested int64) (int64, error) {
	if requested == 0 {
		return FilesystemMaxBytes, nil
	}
	if requested < 0 || requested > FilesystemMaxBytes {
		return 0, ErrFilesystemTooLarge
	}

	return requested, nil
}

func decodeFilesystemReadRequest(data any) (filesystemReadRequest, error) {
	schema, err := filesystemRequestSchema(FilesystemReadMethod)
	if err != nil {
		return filesystemReadRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return filesystemReadRequest{}, ErrFilesystemInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return filesystemReadRequest{}, ErrFilesystemInvalidRequest
	}
	var request filesystemReadRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil ||
		request.Version != FilesystemVersion {
		return filesystemReadRequest{}, ErrFilesystemInvalidRequest
	}
	if _, err := validateFilesystemPath(request.Path); err != nil {
		return filesystemReadRequest{}, err
	}
	if request.MaxBytes < 0 || request.MaxBytes > FilesystemMaxBytes {
		return filesystemReadRequest{}, ErrFilesystemTooLarge
	}

	return request, nil
}

func decodeFilesystemWriteRequest(data any) (filesystemWriteRequest, error) {
	schema, err := filesystemRequestSchema(FilesystemWriteMethod)
	if err != nil {
		return filesystemWriteRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return filesystemWriteRequest{}, ErrFilesystemInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return filesystemWriteRequest{}, ErrFilesystemInvalidRequest
	}
	var request filesystemWriteRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil ||
		request.Version != FilesystemVersion {
		return filesystemWriteRequest{}, ErrFilesystemInvalidRequest
	}
	if _, err := validateFilesystemPath(request.Path); err != nil {
		return filesystemWriteRequest{}, err
	}
	if request.Encoding == "" {
		request.Encoding = "utf8"
	}
	if request.Encoding != "utf8" && request.Encoding != "base64" {
		return filesystemWriteRequest{}, ErrFilesystemInvalidRequest
	}
	if request.Encoding == "base64" && len(request.Data) > base64.StdEncoding.EncodedLen(int(FilesystemMaxBytes)) {
		return filesystemWriteRequest{}, ErrFilesystemTooLarge
	}
	if request.Encoding == "utf8" && int64(len(request.Data)) > FilesystemMaxBytes {
		return filesystemWriteRequest{}, ErrFilesystemTooLarge
	}

	return request, nil
}

func decodeFilesystemPickRequest(data any) (filesystemPickRequest, error) {
	schema, err := filesystemRequestSchema(FilesystemPickMethod)
	if err != nil {
		return filesystemPickRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return filesystemPickRequest{}, ErrFilesystemInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return filesystemPickRequest{}, ErrFilesystemInvalidRequest
	}
	var request filesystemPickRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil || request.Version != FilesystemVersion {
		return filesystemPickRequest{}, ErrFilesystemInvalidRequest
	}
	if len(request.Types) > 16 || len([]rune(request.TypesName)) > 128 || len([]rune(request.Title)) > 128 || len([]rune(request.Button)) > 64 {
		return filesystemPickRequest{}, ErrFilesystemInvalidRequest
	}
	if request.MaxBytes < 0 || request.MaxBytes > FilesystemMaxBytes {
		return filesystemPickRequest{}, ErrFilesystemTooLarge
	}
	for _, value := range request.Types {
		if strings.TrimSpace(value) == "" || len([]rune(value)) > 128 {
			return filesystemPickRequest{}, ErrFilesystemInvalidRequest
		}
	}
	return request, nil
}

func decodeFilesystemSaveRequest(data any) (filesystemSaveRequest, error) {
	schema, err := filesystemRequestSchema(FilesystemSaveMethod)
	if err != nil {
		return filesystemSaveRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return filesystemSaveRequest{}, ErrFilesystemInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return filesystemSaveRequest{}, ErrFilesystemInvalidRequest
	}
	var request filesystemSaveRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil || request.Version != FilesystemVersion {
		return filesystemSaveRequest{}, ErrFilesystemInvalidRequest
	}
	if strings.ContainsAny(request.Name, "\x00/\\") || request.Name == "." || request.Name == ".." || len([]rune(request.Name)) > 255 || len([]rune(request.MIME)) > 255 || len(request.Data) > base64.StdEncoding.EncodedLen(int(FilesystemMaxBytes)) {
		return filesystemSaveRequest{}, ErrFilesystemInvalidRequest
	}
	return request, nil
}

func decodeFilesystemData(data, encoding string) ([]byte, error) {
	switch encoding {
	case "utf8":
		if !utf8.ValidString(data) {
			return nil, ErrFilesystemInvalidRequest
		}
		return []byte(data), nil
	case "base64":
		decoded, err := base64.StdEncoding.DecodeString(data)
		if err != nil || int64(len(decoded)) > FilesystemMaxBytes {
			return nil, ErrFilesystemInvalidRequest
		}
		return decoded, nil
	default:
		return nil, ErrFilesystemInvalidRequest
	}
}

const (
	FilesystemInvalidRequestCode = "ERR_NSPARK_FILESYSTEM_INVALID_REQUEST"
	FilesystemClosedCode         = "ERR_NSPARK_FILESYSTEM_CLOSED"
	FilesystemTooLargeCode       = "ERR_NSPARK_FILESYSTEM_TOO_LARGE"
	FilesystemBusyCode           = "ERR_NSPARK_FILESYSTEM_BUSY"
	FilesystemFailedCode         = "ERR_NSPARK_FILESYSTEM_FAILED"
)

func filesystemHostError(code, message string) *core.Error {
	return &core.Error{Code: code, Message: message}
}

func filesystemOperationError(err error) error {
	switch {
	case errors.Is(err, ErrFilesystemInvalidRequest):
		return filesystemHostError(FilesystemInvalidRequestCode, "invalid filesystem request")
	case errors.Is(err, ErrFilesystemTooLarge):
		return filesystemHostError(FilesystemTooLargeCode, "filesystem data exceeds the per-operation limit")
	case errors.Is(err, ErrFilesystemBusy):
		return filesystemHostError(FilesystemBusyCode, "too many filesystem operations")
	case errors.Is(err, ErrFilesystemChanged):
		return filesystemHostError(FilesystemFailedCode, "file changed during read")
	case errors.Is(err, context.Canceled):
		return filesystemHostError(FilesystemClosedCode, "filesystem operation was canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return filesystemHostError(core.CodeTimedOut, "filesystem operation timed out")
	case errors.Is(err, os.ErrNotExist):
		return filesystemHostError(core.CodeNotFound, "file was not found")
	case errors.Is(err, os.ErrPermission):
		return filesystemHostError(core.CodeDenied, "file access was denied")
	default:
		return filesystemHostError(FilesystemFailedCode, "filesystem operation failed")
	}
}

var filesystemSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	path := &jsonschema.Schema{
		Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(FilesystemMaxPathUTF16Units),
	}
	version := &jsonschema.Schema{Type: "integer", Enum: []any{FilesystemVersion}}
	read, err := (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version": version, "path": path,
			"maxBytes": {Type: "integer"},
		},
		Required: []string{"version", "path"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	write, err := (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version": version, "path": path,
			"data":     {Type: "string"},
			"encoding": {Type: "string", Enum: []any{"utf8", "base64"}},
		},
		Required: []string{"version", "path", "data"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}

	pick, err := (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version": version, "multiple": {Type: "boolean"},
			"types":     {Type: "array", MaxItems: jsonschema.Ptr(16), Items: &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128)}},
			"typesName": {Type: "string", MaxLength: jsonschema.Ptr(128)}, "title": {Type: "string", MaxLength: jsonschema.Ptr(128)},
			"button": {Type: "string", MaxLength: jsonschema.Ptr(64)}, "maxBytes": {Type: "integer"},
		}, Required: []string{"version"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	save, err := (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"version": version, "name": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(255)},
			"mime": {Type: "string", MaxLength: jsonschema.Ptr(255)},
			"data": {Type: "string", MaxLength: jsonschema.Ptr(base64.StdEncoding.EncodedLen(int(FilesystemMaxBytes)))},
		}, Required: []string{"version", "name", "data"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}

	return map[string]*jsonschema.Resolved{
		FilesystemReadMethod: read, FilesystemWriteMethod: write,
		FilesystemPickMethod: pick, FilesystemSaveMethod: save,
	}, nil
})

func filesystemRequestSchema(method string) (*jsonschema.Resolved, error) {
	schemas, err := filesystemSchemas()
	if err != nil {
		return nil, err
	}
	schema := schemas[method]
	if schema == nil {
		return nil, ErrFilesystemInvalidRequest
	}
	return schema, nil
}
