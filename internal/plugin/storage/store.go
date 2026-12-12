package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	pluginDataDirname = "plugin-data"
	keyValueDirname   = "kv"
	entryExtension    = ".kv"
	tempPrefix        = ".nspark-tmp-"
	entryMagic        = "NSKV\x01"
	entryHeaderSize   = len(entryMagic) + 8 + 8
)

var (
	// ErrInvalidRoot 表示插件安装根目录无效，或固定数据目录不安全。
	ErrInvalidRoot = errors.New("plugin storage: invalid root")
	// ErrInvalidPluginID 表示插件 ID 不能作为存储 namespace。
	ErrInvalidPluginID = errors.New("plugin storage: invalid plugin id")
	// ErrClosed 表示 Registry 已关闭。
	ErrClosed = errors.New("plugin storage: registry is closed")
	// ErrCorruptEntry 表示键值文件损坏或其路径与内容身份不符。
	ErrCorruptEntry = errors.New("plugin storage: corrupt entry")
	// ErrInvalidEntry 表示键或值不是有效 UTF-8。
	ErrInvalidEntry = errors.New("plugin storage: key or value is not valid UTF-8")
	// ErrUnsafeEntry 表示键值目录中包含链接、重解析点或特殊文件。
	ErrUnsafeEntry = errors.New("plugin storage: unsafe entry")
)

// Registry 持有插件数据目录与每插件存储对象；数据独立于 NSGo 全局 Store。
type Registry struct {
	mu      sync.RWMutex
	root    *os.Root
	plugins map[string]*Plugin
	closed  bool
	// installRoot 只存在于正式数据 Registry；迁移快照没有临时目录访问权。
	installRoot *os.Root
	temporaryMu sync.Mutex
	temporary   map[string]os.FileInfo
}

// Plugin 是按插件 ID 隔离、供该插件多实例共享的持久化键值空间。
type Plugin struct {
	registry *Registry
	id       string
	mu       sync.Mutex
}

// Open 在安装根下打开固定 plugin-data 目录；不接受调用方提供的相对路径。
func Open(installRoot string) (*Registry, error) {
	if installRoot == "" || !filepath.IsAbs(installRoot) {
		return nil, fmt.Errorf("%w: root must be absolute", ErrInvalidRoot)
	}
	info, err := os.Lstat(installRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: inspect root: %w", ErrInvalidRoot, err)
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return nil, fmt.Errorf("%w: root is not a real directory", ErrInvalidRoot)
	}

	root, err := os.OpenRoot(installRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: open root: %w", ErrInvalidRoot, err)
	}
	if err := ensureDataRoot(root); err != nil {
		return nil, errors.Join(err, root.Close())
	}
	dataRoot, err := root.OpenRoot(pluginDataDirname)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: open data directory: %w", ErrInvalidRoot, err), root.Close())
	}

	registry := newRegistry(dataRoot)
	registry.installRoot = root
	registry.temporary = make(map[string]os.FileInfo)
	return registry, nil
}

// newRegistry 以已经打开的数据根创建 Registry；调用方负责确认根目录形态。
func newRegistry(root *os.Root) *Registry {
	return &Registry{root: root, plugins: make(map[string]*Plugin)}
}

// Plugin 返回指定插件的共享存储对象，不接受路径或插件传入的 namespace。
func (r *Registry) Plugin(id string) (*Plugin, error) {
	if r == nil || !manifest.ValidID(id) {
		return nil, ErrInvalidPluginID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	if plugin := r.plugins[id]; plugin != nil {
		return plugin, nil
	}
	plugin := &Plugin{registry: r, id: id}
	r.plugins[id] = plugin
	return plugin, nil
}

// RemovePluginData 删除该插件的全部持久化数据；操作与该插件的写入串行化。
func (r *Registry) RemovePluginData(ctx context.Context, id string) error {
	plugin, err := r.Plugin(id)
	if err != nil {
		return err
	}
	return plugin.removeData(ctx)
}

// Close 关闭数据根；重复关闭安全，并等待正在执行的文件操作结束。
func (r *Registry) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	var errs []error
	if r.installRoot != nil {
		errs = append(errs, r.closeTemporaryDirectories(), r.installRoot.Close())
		r.installRoot = nil
	}
	if r.root != nil {
		errs = append(errs, r.root.Close())
		r.root = nil
	}
	return errors.Join(errs...)
}

// GetItem 读取一个键；键不存在时 found 为 false。
func (p *Plugin) GetItem(ctx context.Context, key string) (value string, found bool, retErr error) {
	if p == nil || p.registry == nil {
		return "", false, ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return withRoot(p.registry, func(root *os.Root) (value string, found bool, resultErr error) {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		pluginRoot, err := openKVRoot(root, p.id, false)
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		defer func() { resultErr = errors.Join(resultErr, pluginRoot.Close()) }()

		filename := entryFilename(key)
		info, err := pluginRoot.Lstat(filename)
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("plugin storage: inspect entry: %w", err)
		}
		if unsafeFileInfo(info) || !info.Mode().IsRegular() {
			return "", false, ErrUnsafeEntry
		}
		file, err := pluginRoot.Open(filename)
		if err != nil {
			return "", false, fmt.Errorf("plugin storage: open entry: %w", err)
		}
		defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
		info, err = file.Stat()
		if err != nil {
			return "", false, fmt.Errorf("plugin storage: stat entry: %w", err)
		}
		if unsafeFileInfo(info) || !info.Mode().IsRegular() {
			return "", false, ErrUnsafeEntry
		}
		storedKey, valueLength, err := readEntryHeader(file, info.Size())
		if err != nil {
			return "", false, err
		}
		if storedKey != key || entryFilename(storedKey) != filename {
			return "", false, ErrCorruptEntry
		}
		valueData := make([]byte, int(valueLength))
		if _, err := io.ReadFull(file, valueData); err != nil {
			return "", false, fmt.Errorf("%w: read value: %w", ErrCorruptEntry, err)
		}
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		return string(valueData), true, nil
	})
}

// SetItem 以同目录临时文件和原子替换提交一个键值。
func (p *Plugin) SetItem(ctx context.Context, key, value string) (retErr error) {
	if p == nil || p.registry == nil {
		return ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !utf8.ValidString(key) || !utf8.ValidString(value) {
		return ErrInvalidEntry
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _, err := withRoot(p.registry, func(root *os.Root) (_ struct{}, _ bool, resultErr error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		pluginRoot, err := openKVRoot(root, p.id, true)
		if err != nil {
			return struct{}{}, false, err
		}
		defer func() { resultErr = errors.Join(resultErr, pluginRoot.Close()) }()

		filename := entryFilename(key)
		if info, statErr := pluginRoot.Lstat(filename); statErr == nil {
			if unsafeFileInfo(info) || !info.Mode().IsRegular() {
				return struct{}{}, false, ErrUnsafeEntry
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return struct{}{}, false, fmt.Errorf("plugin storage: inspect entry: %w", statErr)
		}
		tempName := tempPrefix + rand.Text()
		file, err := pluginRoot.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: create temporary entry: %w", err)
		}
		writeErr := writeEntry(file, key, value)
		syncErr := file.Sync()
		closeErr := file.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			removeErr := pluginRoot.Remove(tempName)
			return struct{}{}, false, errors.Join(fmt.Errorf("plugin storage: persist entry: %w", err), removeErr)
		}
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, errors.Join(err, pluginRoot.Remove(tempName))
		}
		if err := pluginRoot.Rename(tempName, filename); err != nil {
			return struct{}{}, false, errors.Join(fmt.Errorf("plugin storage: commit entry: %w", err), pluginRoot.Remove(tempName))
		}
		return struct{}{}, true, nil
	})
	return err
}

// RemoveItem 删除一个键；键不存在时成功。
func (p *Plugin) RemoveItem(ctx context.Context, key string) (retErr error) {
	if p == nil || p.registry == nil {
		return ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _, err := withRoot(p.registry, func(root *os.Root) (_ struct{}, _ bool, resultErr error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		pluginRoot, err := openKVRoot(root, p.id, false)
		if errors.Is(err, fs.ErrNotExist) {
			return struct{}{}, true, nil
		}
		if err != nil {
			return struct{}{}, false, err
		}
		defer func() { resultErr = errors.Join(resultErr, pluginRoot.Close()) }()
		filename := entryFilename(key)
		info, err := pluginRoot.Lstat(filename)
		if errors.Is(err, fs.ErrNotExist) {
			return struct{}{}, true, nil
		}
		if err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: inspect entry: %w", err)
		}
		if unsafeFileInfo(info) || !info.Mode().IsRegular() {
			return struct{}{}, false, ErrUnsafeEntry
		}
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		if err := pluginRoot.Remove(filename); err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: remove entry: %w", err)
		}
		return struct{}{}, true, nil
	})
	return err
}

// Keys 返回当前插件空间中的全部键，并按 UTF-8 字节序排序。
func (p *Plugin) Keys(ctx context.Context) (keys []string, retErr error) {
	if p == nil || p.registry == nil {
		return nil, ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	keys, _, err := withRoot(p.registry, func(root *os.Root) (keys []string, found bool, resultErr error) {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		pluginRoot, err := openKVRoot(root, p.id, false)
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, true, nil
		}
		if err != nil {
			return nil, false, err
		}
		defer func() { resultErr = errors.Join(resultErr, pluginRoot.Close()) }()
		directory, err := pluginRoot.Open(".")
		if err != nil {
			return nil, false, fmt.Errorf("plugin storage: list entries: %w", err)
		}
		entries, readErr := directory.ReadDir(-1)
		closeErr := directory.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return nil, false, fmt.Errorf("plugin storage: list entries: %w", err)
		}
		keys = make([]string, 0, len(entries))
		for _, item := range entries {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			name := item.Name()
			if strings.HasPrefix(name, tempPrefix) {
				continue
			}
			if !validEntryFilename(name) || item.Type()&os.ModeType != 0 {
				return nil, false, ErrUnsafeEntry
			}
			info, err := pluginRoot.Lstat(name)
			if err != nil {
				return nil, false, fmt.Errorf("plugin storage: inspect entry: %w", err)
			}
			if unsafeFileInfo(info) || !info.Mode().IsRegular() {
				return nil, false, ErrUnsafeEntry
			}
			file, err := pluginRoot.Open(name)
			if err != nil {
				return nil, false, fmt.Errorf("plugin storage: open entry: %w", err)
			}
			info, statErr := file.Stat()
			storedKey, _, readErr := readEntryHeader(file, fileSize(info, statErr))
			closeErr := file.Close()
			if err := errors.Join(statErr, readErr, closeErr); err != nil {
				return nil, false, err
			}
			if !validEntryFilename(name) || entryFilename(storedKey) != name {
				return nil, false, ErrCorruptEntry
			}
			keys = append(keys, storedKey)
		}
		slices.Sort(keys)
		return keys, true, nil
	})
	return keys, err
}

// Clear 删除该插件的全部 KV 数据，不影响其附件等其他持久化数据。
func (p *Plugin) Clear(ctx context.Context) error {
	if p == nil || p.registry == nil {
		return ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _, err := withRoot(p.registry, func(root *os.Root) (_ struct{}, _ bool, resultErr error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		pluginRoot, err := openPluginRoot(root, p.id, false)
		if errors.Is(err, fs.ErrNotExist) {
			return struct{}{}, true, nil
		}
		if err != nil {
			return struct{}{}, false, err
		}
		defer func() { resultErr = errors.Join(resultErr, pluginRoot.Close()) }()
		info, err := pluginRoot.Lstat(keyValueDirname)
		if errors.Is(err, fs.ErrNotExist) {
			return struct{}{}, true, nil
		}
		if err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: inspect key-value data: %w", err)
		}
		if unsafeFileInfo(info) || !info.IsDir() {
			return struct{}{}, false, ErrUnsafeEntry
		}
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		if err := pluginRoot.RemoveAll(keyValueDirname); err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: clear key-value data: %w", err)
		}
		return struct{}{}, true, nil
	})
	return err
}

func (p *Plugin) removeData(ctx context.Context) error {
	if p == nil || p.registry == nil {
		return ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _, err := withRoot(p.registry, func(root *os.Root) (struct{}, bool, error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		info, err := root.Lstat(p.id)
		if errors.Is(err, fs.ErrNotExist) {
			return struct{}{}, true, nil
		}
		if err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: inspect plugin data: %w", err)
		}
		if unsafeFileInfo(info) || !info.IsDir() {
			return struct{}{}, false, ErrUnsafeEntry
		}
		if err := ctx.Err(); err != nil {
			return struct{}{}, false, err
		}
		if err := root.RemoveAll(p.id); err != nil {
			return struct{}{}, false, fmt.Errorf("plugin storage: remove plugin data: %w", err)
		}
		return struct{}{}, true, nil
	})
	return err
}

func withRoot[T any](r *Registry, fn func(*os.Root) (T, bool, error)) (T, bool, error) {
	if r == nil {
		var zero T
		return zero, false, ErrClosed
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed || r.root == nil {
		var zero T
		return zero, false, ErrClosed
	}
	return fn(r.root)
}

func openPluginRoot(root *os.Root, id string, create bool) (*os.Root, error) {
	info, err := root.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := root.Mkdir(id, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("plugin storage: create plugin data: %w", err)
		}
		info, err = root.Lstat(id)
	}
	if err != nil {
		return nil, err
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return nil, ErrUnsafeEntry
	}
	pluginRoot, err := root.OpenRoot(id)
	if err != nil {
		return nil, fmt.Errorf("plugin storage: open plugin data: %w", err)
	}
	return pluginRoot, nil
}

func openKVRoot(root *os.Root, id string, create bool) (*os.Root, error) {
	pluginRoot, err := openPluginRoot(root, id, create)
	if err != nil {
		return nil, err
	}
	info, err := pluginRoot.Lstat(keyValueDirname)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := pluginRoot.Mkdir(keyValueDirname, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, errors.Join(fmt.Errorf("plugin storage: create key-value data: %w", err), pluginRoot.Close())
		}
		info, err = pluginRoot.Lstat(keyValueDirname)
	}
	if err != nil {
		return nil, errors.Join(err, pluginRoot.Close())
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return nil, errors.Join(ErrUnsafeEntry, pluginRoot.Close())
	}
	keyValueRoot, err := pluginRoot.OpenRoot(keyValueDirname)
	closeErr := pluginRoot.Close()
	if err != nil || closeErr != nil {
		if keyValueRoot != nil {
			closeErr = errors.Join(closeErr, keyValueRoot.Close())
		}
		var openErr error
		if err != nil {
			openErr = fmt.Errorf("plugin storage: open key-value data: %w", err)
		}
		return nil, errors.Join(openErr, closeErr)
	}
	return keyValueRoot, nil
}

func ensureDataRoot(root *os.Root) error {
	info, err := root.Lstat(pluginDataDirname)
	if errors.Is(err, fs.ErrNotExist) {
		if err := root.Mkdir(pluginDataDirname, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: create data directory: %w", ErrInvalidRoot, err)
		}
		info, err = root.Lstat(pluginDataDirname)
	}
	if err != nil {
		return fmt.Errorf("%w: inspect data directory: %w", ErrInvalidRoot, err)
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return fmt.Errorf("%w: data directory is not a real directory", ErrInvalidRoot)
	}
	return nil
}

func writeEntry(writer io.Writer, key, value string) error {
	var header [entryHeaderSize]byte
	copy(header[:len(entryMagic)], entryMagic)
	binary.BigEndian.PutUint64(header[len(entryMagic):], uint64(len(key)))
	binary.BigEndian.PutUint64(header[len(entryMagic)+8:], uint64(len(value)))
	if _, err := writer.Write(header[:]); err != nil {
		return err
	}
	if _, err := io.WriteString(writer, key); err != nil {
		return err
	}
	_, err := io.WriteString(writer, value)
	return err
}

func readEntryHeader(file *os.File, fileSize int64) (string, uint64, error) {
	if fileSize < int64(entryHeaderSize) {
		return "", 0, ErrCorruptEntry
	}
	var header [entryHeaderSize]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return "", 0, fmt.Errorf("%w: read header: %w", ErrCorruptEntry, err)
	}
	if string(header[:len(entryMagic)]) != entryMagic {
		return "", 0, ErrCorruptEntry
	}
	keyLength := binary.BigEndian.Uint64(header[len(entryMagic):])
	valueLength := binary.BigEndian.Uint64(header[len(entryMagic)+8:])
	remaining := uint64(fileSize - int64(entryHeaderSize))
	if keyLength > remaining || valueLength != remaining-keyLength ||
		keyLength > uint64(maxInt()) || valueLength > uint64(maxInt()) {
		return "", 0, ErrCorruptEntry
	}
	key := make([]byte, int(keyLength))
	if _, err := io.ReadFull(file, key); err != nil {
		return "", 0, fmt.Errorf("%w: read key: %w", ErrCorruptEntry, err)
	}
	if !utf8.Valid(key) {
		return "", 0, ErrCorruptEntry
	}
	return string(key), valueLength, nil
}

func maxInt() int {
	return int(^uint(0) >> 1)
}

func fileSize(info os.FileInfo, err error) int64 {
	if err != nil || info == nil {
		return -1
	}
	return info.Size()
}

func entryFilename(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:]) + entryExtension
}

func validEntryFilename(filename string) bool {
	if len(filename) != sha256.Size*2+len(entryExtension) || !strings.HasSuffix(filename, entryExtension) {
		return false
	}
	_, err := hex.DecodeString(strings.TrimSuffix(filename, entryExtension))
	return err == nil
}
