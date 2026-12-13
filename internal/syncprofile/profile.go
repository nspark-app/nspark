package syncprofile

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nspark-dev/nspark/internal/syncjournal"
)

// Profile 拥有一个固定目标及同目录恢复日志，复用日志的 Windows 进程独占锁。
// ctx 是宿主分配给整个 profile 的生命周期，不是页面或单次网络请求的上下文。
// 宿主必须 Close；Close 取消并等待已进入的操作后再关闭文件，不自动删除凭据或旧日志。
type Profile struct {
	mu        sync.Mutex
	workers   sync.WaitGroup
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	closeOnce sync.Once
	closeErr  error
	root      *os.Root
	journal   *syncjournal.Store
	document  document
	home      string
	lifetime  context.Context
	switchMu  sync.Mutex
}

// Create 在宿主指定的已存在独占绝对目录内创建不可变 profile，不创建父目录。
// 失败保留写入现场，不能假定文件未创建；须 Open 核对，不覆盖或自动清理。
func Create(ctx context.Context, directory string, target Target) (*Profile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := target.Validate(); err != nil {
		return nil, err
	}
	root, err := openRoot(ctx, directory)
	if err != nil {
		return nil, err
	}
	ready := false
	var journal *syncjournal.Store
	defer func() {
		if !ready {
			if journal != nil {
				_ = journal.Close()
			}
			_ = root.Close()
		}
	}()
	if _, err := root.Lstat(profileFilename); err == nil {
		return nil, ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrIO
	}
	profile := document{Format: "nspark.sync.profile", Version: 1, Instance: rand.Text(), Target: target}
	profile.ID, err = profileID(profile.Instance, target)
	if err != nil {
		return nil, err
	}
	journal, err = syncjournal.Open(directory, profile.ID)
	if err != nil {
		return nil, err
	}
	if err := journal.CheckDirectory(ctx, root); err != nil {
		return nil, err
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return nil, err
	}
	if state.Revision != "" {
		return nil, ErrExists
	}
	data, err := json.Marshal(profile)
	if err != nil {
		return nil, ErrInvalidProfile
	}
	if _, err := decodeProfile(data); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 不可变身份只允许独占创建。部分写入会被严格解码拒绝，绝不重建成空目标。
	file, err := root.OpenFile(profileFilename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, ErrExists
	}
	if err != nil {
		return nil, ErrIO
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if errors.Join(writeErr, syncErr, closeErr) != nil {
		return nil, ErrIO
	}
	ready = true
	return newProfile(ctx, root, journal, profile), nil
}

// Open 只打开已有身份；缺失、损坏、链接或日志属于另一身份时拒绝，不隐式迁移。
func Open(ctx context.Context, directory string) (*Profile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := openRoot(ctx, directory)
	if err != nil {
		return nil, err
	}
	ready := false
	var journal *syncjournal.Store
	defer func() {
		if !ready {
			if journal != nil {
				_ = journal.Close()
			}
			_ = root.Close()
		}
	}()
	profile, err := readProfile(ctx, root)
	if err != nil {
		return nil, err
	}
	journal, err = syncjournal.Open(directory, profile.ID)
	if err != nil {
		return nil, err
	}
	if err := journal.CheckDirectory(ctx, root); err != nil {
		return nil, err
	}
	locked, err := readProfile(ctx, root)
	if err != nil {
		return nil, err
	}
	if locked != profile {
		return nil, ErrChanged
	}
	ready = true
	return newProfile(ctx, root, journal, profile), nil
}

// EnsureDirectory 只在经过逐级检查的现有目录下创建一个固定末级目录。
// 它不清理目录、不覆盖文件；并发创建时重新核对最终类型。
func EnsureDirectory(ctx context.Context, parent, name string) (string, error) {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name ||
		strings.ContainsAny(name, `/\\`) {
		return "", ErrInvalidProfile
	}
	root, err := openRoot(ctx, parent)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", ErrIO
	}
	info, err := root.Lstat(name)
	if err != nil || unsafeInfo(info) || !info.IsDir() {
		return "", ErrInvalidProfile
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return "", ErrInvalidProfile
	}
	defer child.Close()
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return "", ErrInvalidProfile
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return filepath.Join(parent, name), nil
}

func newProfile(ctx context.Context, root *os.Root, journal *syncjournal.Store, data document) *Profile {
	lifetime, cancel := context.WithCancel(ctx)
	return &Profile{ctx: lifetime, cancel: cancel, root: root, journal: journal, document: data}
}

// ID 同时用作此目标在 synccredential.Store 中的凭据 ID，不含账号或地址。
func (profile *Profile) ID() string {
	if profile == nil {
		return ""
	}
	return profile.document.ID
}

func (profile *Profile) Target() Target {
	if profile == nil {
		return Target{}
	}
	return profile.document.Target
}

// Check 核对 profile 生命周期和磁盘身份，不联网或读取访问凭据。
func (profile *Profile) Check(ctx context.Context) error {
	_, finish, err := profile.begin(ctx)
	if err != nil {
		return err
	}
	finish()
	return nil
}

// HasPendingRecovery 只读取本机日志标记，让宿主在用户输入同步口令前显示恢复入口。
func (profile *Profile) HasPendingRecovery(ctx context.Context) (bool, error) {
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return false, err
	}
	defer finish()
	state, err := profile.journal.Load(operation)
	if err != nil {
		return false, err
	}
	return state.Pending != nil, operation.Err()
}

func (profile *Profile) Close() error {
	if profile == nil {
		return nil
	}
	profile.closeOnce.Do(func() {
		profile.mu.Lock()
		profile.closed = true
		if profile.cancel != nil {
			profile.cancel()
		}
		profile.mu.Unlock()
		profile.workers.Wait()
		if profile.journal != nil {
			profile.closeErr = profile.journal.Close()
		}
		if profile.root != nil && profile.root.Close() != nil {
			profile.closeErr = ErrIO
		}
	})
	return profile.closeErr
}

// begin 在文件/网络操作期间登记生命周期，不在 I/O 期间持有互斥锁。
// 每次复查目标文件，外部修改不能让旧连接向新地址写入旧基线。
func (profile *Profile) begin(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if profile == nil {
		return nil, nil, ErrClosed
	}
	profile.mu.Lock()
	if profile.closed || profile.ctx == nil || profile.ctx.Err() != nil {
		profile.mu.Unlock()
		return nil, nil, ErrClosed
	}
	profile.workers.Add(1)
	profile.mu.Unlock()
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(profile.ctx, cancel)
	finish := func() {
		stop()
		cancel()
		profile.workers.Done()
	}
	current, err := readProfile(operation, profile.root)
	if err == nil && current != profile.document {
		err = ErrChanged
	}
	if err == nil && profile.home != "" {
		var selected document
		selected, err = readSelection(operation, profile.home)
		if err == nil && selected != profile.document {
			err = ErrChanged
		}
	}
	if err == nil {
		err = profile.ctx.Err()
	}
	if err != nil {
		finish()
		return nil, nil, err
	}
	return operation, finish, nil
}

func openRoot(ctx context.Context, directory string) (*os.Root, error) {
	if !supportedPlatform {
		return nil, ErrUnsupportedPlatform
	}
	if directory == "" || !filepath.IsAbs(directory) {
		return nil, ErrInvalidProfile
	}
	var directoryInfo fs.FileInfo
	for current := filepath.Clean(directory); ; current = filepath.Dir(current) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Lstat(current)
		if err != nil || unsafeInfo(info) || !info.IsDir() {
			return nil, ErrInvalidProfile
		}
		if directoryInfo == nil {
			directoryInfo = info
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, ErrIO
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(directoryInfo, info) {
		_ = root.Close()
		return nil, ErrInvalidProfile
	}
	return root, nil
}

func readProfile(ctx context.Context, root *os.Root) (document, error) {
	return readDocument(ctx, root, profileFilename)
}

func readDocument(ctx context.Context, root *os.Root, name string) (document, error) {
	if err := ctx.Err(); err != nil {
		return document{}, err
	}
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		// 已有固定日志却缺少目标身份属于损坏，不是可重新配置的空目录。
		if name == profileFilename {
			if _, stateErr := root.Lstat("state.json"); !errors.Is(stateErr, fs.ErrNotExist) {
				return document{}, ErrInvalidProfile
			}
		}
		return document{}, ErrNotConfigured
	}
	if err != nil || unsafeInfo(info) || !info.Mode().IsRegular() || info.Size() > maxProfileBytes {
		return document{}, ErrInvalidProfile
	}
	file, err := root.Open(name)
	if err != nil {
		return document{}, ErrIO
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return document{}, ErrInvalidProfile
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err != nil {
		return document{}, ErrIO
	}
	if err := ctx.Err(); err != nil {
		return document{}, err
	}
	return decodeProfile(data)
}
