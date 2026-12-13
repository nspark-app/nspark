package syncprofile

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/syncflow"
)

const (
	selectionFilename = "active.json"
	enabledFilename   = "enabled.json"
	targetPrefix      = "target-"
)

// OpenSelected 保留首个目标的原目录。后续目标各自拥有不可变身份、凭据 ID 和日志。
func OpenSelected(ctx context.Context, home string) (*Profile, error) {
	selected, err := readSelection(ctx, home)
	if err != nil {
		return nil, err
	}
	directory, err := targetDirectory(ctx, home, selected.Target)
	if err != nil {
		return nil, err
	}
	profile, err := Open(ctx, directory)
	if errors.Is(err, ErrNotConfigured) {
		return nil, ErrInvalidProfile
	}
	if err != nil {
		return nil, err
	}
	profile.home, profile.lifetime = home, ctx
	if err := profile.Check(ctx); err != nil || profile.document != selected {
		_ = profile.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrChanged
	}
	return profile, nil
}

// CreateSelected 只能初始化未配置的首个目标，不覆盖已有选择。
func CreateSelected(ctx context.Context, home string, target Target) (*Profile, error) {
	if _, err := readSelection(ctx, home); !errors.Is(err, ErrNotConfigured) {
		if err != nil {
			return nil, err
		}
		return nil, ErrExists
	}
	profile, err := Create(ctx, home, target)
	if err != nil {
		return nil, err
	}
	profile.home, profile.lifetime = home, ctx
	return profile, nil
}

func readSelection(ctx context.Context, home string) (document, error) {
	root, err := openRoot(ctx, home)
	if err != nil {
		return document{}, err
	}
	defer root.Close()
	selected, err := readDocument(ctx, root, selectionFilename)
	if !errors.Is(err, ErrNotConfigured) {
		return selected, err
	}
	// 旧版只有一个目标。已有其他目标却缺少选择记录时，不猜测使用哪个账号。
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return document{}, ErrIO
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), targetPrefix) {
			return document{}, ErrInvalidProfile
		}
	}
	return readProfile(ctx, root)
}

func targetDirectory(ctx context.Context, home string, target Target) (string, error) {
	root, err := openRoot(ctx, home)
	if err != nil {
		return "", err
	}
	defer root.Close()
	first, err := readProfile(ctx, root)
	if errors.Is(err, ErrNotConfigured) {
		return "", ErrInvalidProfile
	}
	if err != nil {
		return "", err
	}
	if first.Target == target {
		return home, nil
	}
	name, err := profileID("directory", target)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, targetPrefix+name), nil
}

// Targets 只读枚举已保存的目标。目录名必须与完整目标一致，不能通过目录名指定任意路径。
func (profile *Profile) Targets(ctx context.Context) ([]Target, error) {
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	root, err := openRoot(operation, profile.home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	first, err := readProfile(operation, root)
	if err != nil {
		return nil, err
	}
	targets := []Target{first.Target}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, ErrIO
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), targetPrefix) {
			continue
		}
		directory := filepath.Join(profile.home, entry.Name())
		child, err := openRoot(operation, directory)
		if err != nil {
			return nil, err
		}
		item, err := readProfile(operation, child)
		_ = child.Close()
		if errors.Is(err, ErrNotConfigured) {
			continue
		}
		if err != nil {
			return nil, err
		}
		expected, err := targetDirectory(operation, profile.home, item.Target)
		if err != nil || expected != directory {
			return nil, ErrInvalidProfile
		}
		targets = append(targets, item.Target)
	}
	return targets, operation.Err()
}

// Switch 由宿主在无同步任务时调用。成功后调用方需关闭旧句柄，失败时保留原目录及日志。
func (profile *Profile) Switch(ctx context.Context, target Target) (*Profile, error) {
	if profile == nil || profile.home == "" {
		return nil, ErrInvalidProfile
	}
	if err := target.Validate(); err != nil {
		return nil, err
	}
	profile.switchMu.Lock()
	defer profile.switchMu.Unlock()
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if profile.Target() == target {
		return nil, ErrExists
	}
	state, err := profile.journal.Load(operation)
	if err != nil {
		return nil, err
	}
	if state.Pending != nil {
		return nil, syncflow.ErrRecoveryRequired
	}
	root, err := openRoot(operation, profile.home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, err := root.Lstat(selectionFilename); errors.Is(err, fs.ErrNotExist) {
		if err := saveDocument(operation, root, selectionFilename, profile.document); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, ErrIO
	}
	directory, err := targetDirectory(operation, profile.home, target)
	if err != nil {
		return nil, err
	}
	if directory != profile.home {
		if _, err := EnsureDirectory(operation, profile.home, filepath.Base(directory)); err != nil {
			return nil, err
		}
	}
	next, err := Open(profile.lifetime, directory)
	if errors.Is(err, ErrNotConfigured) && directory != profile.home {
		next, err = Create(profile.lifetime, directory, target)
	}
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = next.Close()
		}
	}()
	if next.Target() != target {
		return nil, ErrChanged
	}
	if _, err := next.HasPendingRecovery(operation); err != nil {
		return nil, err
	}
	if err := profile.Check(operation); err != nil {
		return nil, err
	}
	if err := saveDocument(operation, root, selectionFilename, next.document); err != nil {
		return nil, err
	}
	next.home, next.lifetime = profile.home, profile.lifetime
	ready = true
	return next, nil
}

// Enabled 仅读取本机启用标记。未显式启用的目标默认关闭，其他目标的标记无效。
func (profile *Profile) Enabled(ctx context.Context) (bool, error) {
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return false, err
	}
	defer finish()
	return profile.readEnabled(operation)
}

func (profile *Profile) readEnabled(ctx context.Context) (bool, error) {
	marker, err := readDocument(ctx, profile.root, enabledFilename)
	if errors.Is(err, ErrNotConfigured) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if marker != profile.document {
		return false, ErrChanged
	}
	return true, nil
}

// SetEnabled 只变更当前身份的本机标记，不连接远端或清除凭据、基线与恢复记录。
func (profile *Profile) SetEnabled(ctx context.Context, enabled bool) error {
	if profile == nil {
		return ErrClosed
	}
	profile.switchMu.Lock()
	defer profile.switchMu.Unlock()
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	current, err := profile.readEnabled(operation)
	if err != nil || enabled == current {
		return err
	}
	if enabled {
		return saveDocument(operation, profile.root, enabledFilename, profile.document)
	}
	if err := operation.Err(); err != nil {
		return err
	}
	if err := profile.root.Remove(enabledFilename); err != nil {
		return ErrIO
	}
	return nil
}

func saveDocument(ctx context.Context, root *os.Root, filename string, selected document) error {
	data, err := json.Marshal(selected)
	if err != nil {
		return ErrInvalidProfile
	}
	name := ".profile-" + rand.Text()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrIO
	}
	defer root.Remove(name)
	_, writeErr := file.Write(data)
	if errors.Join(writeErr, file.Sync(), file.Close()) != nil {
		return ErrIO
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Rename(name, filename); err != nil {
		return ErrIO
	}
	return nil
}
