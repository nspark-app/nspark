// Package window 管理 NSpark 宿主窗口与插件实例 owner 的登记关系。
//
// 本包只保存宿主生成的不透明窗口 ID 和内部窗口句柄，不向插件暴露
// NSGo Window 或操作系统句柄。实际窗口操作由调用方在正确的图线程执行。
package window

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
)

const defaultMaxWindows = 16

var (
	ErrInvalidOwner       = errors.New("window: owner is required")
	ErrInvalidHandle      = errors.New("window: window handle is required")
	ErrInvalidID          = errors.New("window: window id is required")
	ErrLimit              = errors.New("window: window limit reached")
	ErrNotFound           = errors.New("window: window is not registered")
	ErrNotOwner           = errors.New("window: window belongs to another owner")
	ErrUnsupportedCommand = errors.New("window: unsupported command")
)

// Handle 是 registry 所需的最小窗口操作集合。
//
// 方法应由上层安排在 NSGo 图线程执行；Registry 只负责 owner 校验和登记。
type Handle interface {
	Show()
	Hide()
	Focus()
	Close()
	Closed() bool
}

// Record 是登记项的值复制，不包含插件可见的宿主对象。
type Record struct {
	ID       string
	OwnerID  string
	ParentID string
	Handle   Handle
}

// Registry 是进程内的窗口 owner 登记表。它可以为每个 Session 建立一个
// 实例，也可以由应用级窗口协调器共享；owner 校验规则保持一致。
type Registry struct {
	mu      sync.Mutex
	max     int
	windows map[string]Record
}

// New 创建窗口登记表。max <= 0 使用保守的默认上限。
func New(max int) *Registry {
	if max <= 0 {
		max = defaultMaxWindows
	}
	return &Registry{max: max, windows: make(map[string]Record)}
}

// Register 登记一个已经由宿主创建的窗口并返回新的不透明 ID。
func (r *Registry) Register(ownerID, parentID string, handle Handle) (string, error) {
	if r == nil || ownerID == "" {
		return "", ErrInvalidOwner
	}
	if handle == nil {
		return "", ErrInvalidHandle
	}
	if handle.Closed() {
		return "", ErrInvalidHandle
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.windows) >= r.max {
		return "", ErrLimit
	}
	for range 4 {
		id := "win_" + rand.Text()
		if _, exists := r.windows[id]; exists {
			continue
		}
		r.windows[id] = Record{ID: id, OwnerID: ownerID, ParentID: parentID, Handle: handle}
		return id, nil
	}

	return "", fmt.Errorf("window: could not allocate a unique window id")
}

// Lookup 返回 owner 能访问的登记项。跨 owner 查询按未找到处理，避免把其他
// 插件窗口的存在暴露给调用方。
func (r *Registry) Lookup(ownerID, id string) (Record, error) {
	if r == nil || ownerID == "" {
		return Record{}, ErrInvalidOwner
	}
	if id == "" {
		return Record{}, ErrInvalidID
	}

	r.mu.Lock()
	record, ok := r.windows[id]
	r.mu.Unlock()
	if !ok || record.OwnerID != ownerID {
		return Record{}, ErrNotFound
	}
	if record.Handle == nil || record.Handle.Closed() {
		r.Remove(id)
		return Record{}, ErrNotFound
	}

	return record, nil
}

// IDFor 返回 owner 下与内部窗口句柄对应的不透明 ID。
func (r *Registry) IDFor(ownerID string, handle Handle) string {
	if r == nil || ownerID == "" || handle == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, record := range r.windows {
		if record.OwnerID == ownerID && record.Handle == handle {
			return id
		}
	}
	return ""
}

// Remove 删除登记项；它不关闭窗口，调用方可按需要先后安排关闭。
func (r *Registry) Remove(id string) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	delete(r.windows, id)
	r.mu.Unlock()
}

// RemoveOwner 删除 owner 的全部登记项并返回原记录。调用方负责在合适的
// NSGo 图线程关闭返回的窗口。
func (r *Registry) RemoveOwner(ownerID string) []Record {
	if r == nil || ownerID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var records []Record
	for id, record := range r.windows {
		if record.OwnerID == ownerID {
			records = append(records, record)
			delete(r.windows, id)
		}
	}
	return records
}

// Count 返回当前登记项数量，主要供宿主测试和诊断使用。
func (r *Registry) Count() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.windows)
}

// OwnerCount 返回 owner 当前登记的窗口数。
func (r *Registry) OwnerCount(ownerID string) int {
	if r == nil || ownerID == "" {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, record := range r.windows {
		if record.OwnerID == ownerID {
			count++
		}
	}
	return count
}

// IDs 返回 owner 的窗口 ID 快照，顺序稳定，便于诊断和测试。
func (r *Registry) IDs(ownerID string) []string {
	if r == nil || ownerID == "" {
		return nil
	}
	r.mu.Lock()
	ids := make([]string, 0)
	for id, record := range r.windows {
		if record.OwnerID == ownerID {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	slices.Sort(ids)
	return ids
}
