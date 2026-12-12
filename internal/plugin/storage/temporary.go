package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const pluginTemporaryDirname = "plugin-temp"

// ErrTemporaryUnavailable 表示受控迁移代次等没有临时目录访问能力。
var ErrTemporaryUnavailable = errors.New("plugin storage: temporary directory is unavailable")

// HasTemporaryDirectory 仅描述 Registry 的能力，不创建目录或向插件暴露路径。
func (plugin *Plugin) HasTemporaryDirectory() bool {
	if plugin == nil || plugin.registry == nil {
		return false
	}
	registry := plugin.registry
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	return !registry.closed && registry.installRoot != nil
}

// TemporaryDirectory 返回宿主管理的共享临时目录；命名空间只取宿主绑定的插件 ID。
// 本次 Registry 首次访问先清理该 ID 的旧残留，随后多实例共享；Close 或卸载清理。
// 目录路径不授予通用文件读写权限，也不是针对辅助程序或同用户进程的 OS 沙箱。
func (plugin *Plugin) TemporaryDirectory(ctx context.Context) (directory string, resultErr error) {
	if plugin == nil || plugin.registry == nil {
		return "", ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	registry := plugin.registry
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	if registry.closed {
		return "", ErrClosed
	}
	if registry.installRoot == nil {
		return "", ErrTemporaryUnavailable
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	registry.temporaryMu.Lock()
	defer registry.temporaryMu.Unlock()
	root, err := openTemporaryRoot(registry.installRoot, true)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	info, err := root.Lstat(plugin.id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err == nil && (unsafeFileInfo(info) || !info.IsDir()) {
		return "", ErrUnsafeEntry
	}
	if owned := registry.temporary[plugin.id]; owned != nil {
		if err != nil || !os.SameFile(owned, info) {
			return "", ErrUnsafeEntry
		}
	} else {
		if err == nil {
			if err := root.RemoveAll(plugin.id); err != nil {
				return "", fmt.Errorf("plugin storage: remove stale temporary directory: %w", err)
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := root.Mkdir(plugin.id, 0o700); err != nil {
			return "", fmt.Errorf("plugin storage: create temporary directory: %w", err)
		}
		opened, err := root.Open(plugin.id)
		if err != nil {
			return "", err
		}
		info, statErr := opened.Stat()
		if err := errors.Join(statErr, opened.Close()); err != nil {
			return "", err
		}
		current, err := root.Lstat(plugin.id)
		if err != nil {
			return "", err
		}
		if unsafeFileInfo(current) || !current.IsDir() || !os.SameFile(info, current) {
			return "", ErrUnsafeEntry
		}
		registry.temporary[plugin.id] = info
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return filepath.Join(registry.installRoot.Name(), pluginTemporaryDirname, plugin.id), nil
}

// RemovePluginTemp 与同插件的目录查询串行化；既不删除 KV，也不改变其他插件目录。
func (registry *Registry) RemovePluginTemp(ctx context.Context, id string) (resultErr error) {
	plugin, err := registry.Plugin(id)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	if registry.closed {
		return ErrClosed
	}
	if registry.installRoot == nil {
		return ErrTemporaryUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	registry.temporaryMu.Lock()
	defer registry.temporaryMu.Unlock()
	root, err := openTemporaryRoot(registry.installRoot, false)
	if errors.Is(err, fs.ErrNotExist) {
		delete(registry.temporary, id)
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	if err := removeTemporaryDirectory(root, id, registry.temporary[id]); err != nil {
		return err
	}
	delete(registry.temporary, id)
	return nil
}

// closeTemporaryDirectories 在 Registry 写锁内执行，仅清理本次确实交付过的目录。
func (registry *Registry) closeTemporaryDirectories() (resultErr error) {
	if len(registry.temporary) == 0 {
		return nil
	}
	root, err := openTemporaryRoot(registry.installRoot, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	var errs []error
	for id, identity := range registry.temporary {
		errs = append(errs, removeTemporaryDirectory(root, id, identity))
	}
	registry.temporary = nil
	return errors.Join(errs...)
}

func removeTemporaryDirectory(root *os.Root, id string, identity os.FileInfo) error {
	info, err := root.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if unsafeFileInfo(info) || !info.IsDir() || identity != nil && !os.SameFile(identity, info) {
		return ErrUnsafeEntry
	}
	return root.RemoveAll(id)
}

func openTemporaryRoot(installRoot *os.Root, create bool) (*os.Root, error) {
	current, err := os.Lstat(installRoot.Name())
	if err != nil {
		return nil, err
	}
	opened, err := installRoot.Stat(".")
	if err != nil {
		return nil, err
	}
	if unsafeFileInfo(current) || !current.IsDir() || !os.SameFile(current, opened) {
		return nil, ErrUnsafeEntry
	}
	info, err := installRoot.Lstat(pluginTemporaryDirname)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := installRoot.Mkdir(pluginTemporaryDirname, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = installRoot.Lstat(pluginTemporaryDirname)
	}
	if err != nil {
		return nil, err
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return nil, ErrUnsafeEntry
	}
	root, err := installRoot.OpenRoot(pluginTemporaryDirname)
	if err != nil {
		return nil, err
	}
	bound, err := root.Stat(".")
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	if !os.SameFile(info, bound) {
		return nil, errors.Join(ErrUnsafeEntry, root.Close())
	}
	return root, nil
}
