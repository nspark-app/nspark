package settings

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/nsgo-dev/nsgo/core"
)

const preferenceStoreProblem = "设置持久化不可用，已停止写入；请重启后核对"

var preferenceOwner = core.NewKey[*preferenceBinding]("nspark.preferences", nil)

type preferenceBinding struct {
	store   *PreferenceStore
	state   *core.Signal[PreferenceState]
	problem *core.Signal[string]
	failure error
	update  *PreferenceUpdate
	guard   *PreferenceGuard
}

// BindLocalPreferences 在应用图线程、读取任何偏好前安装受检存储；由根作用域负责关闭。
// 首次只迁移六项白名单，保留原 NSGo KV 作为旧版数据；后续以新文件为唯一依据。
// 初始化失败也安装只读失败状态，不悄悄回退到异步写入或覆盖损坏文件。
func BindLocalPreferences(scope *core.Scope) error {
	if scope == nil || preferenceOwner.Use(scope) != nil {
		return ErrPreferenceStore
	}
	binding := &preferenceBinding{
		state: core.NewSignalFunc(scope, PreferenceState{Values: make(map[string]string)}, func(left, right PreferenceState) bool {
			return left.Revision == right.Revision
		}),
		problem: core.NewSignal(scope, ""),
	}
	preferenceOwner.Provide(scope, binding)
	fail := func(err error) error {
		binding.failure = err
		binding.problem.Set(preferenceStoreProblem)
		return err
	}
	if err := scope.Context().Err(); err != nil {
		return fail(err)
	}
	directory, err := localPreferenceDirectory(scope.Context(), scope.DataDir())
	if err != nil {
		return fail(err)
	}
	store, err := OpenPreferenceStore(scope.Context(), directory)
	if err != nil {
		return fail(err)
	}
	binding.store = store
	scope.Cleanup(func() { _ = store.Close() })
	state, err := store.Snapshot()
	if err != nil {
		return fail(err)
	}
	if state.Revision == "" {
		values := make(map[string]string, len(backupKeys))
		legacy := scope.Storage()
		for _, key := range backupKeys {
			if value, found := legacy.GetItem(key); found {
				values[key] = value
			}
		}
		if legacy.Err() != nil {
			return fail(ErrPreferenceStore)
		}
		state, err = store.Replace(scope.Context(), "", values)
		if err != nil {
			return fail(err)
		}
	}
	binding.state.Set(state)
	return nil
}

func localPreferenceDirectory(ctx context.Context, dataDir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !preferencePlatformSupported || dataDir == "" || !filepath.IsAbs(dataDir) {
		return "", ErrPreferenceStore
	}
	dataDir = filepath.Clean(dataDir)
	for current := filepath.Dir(dataDir); ; current = filepath.Dir(current) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		info, err := os.Lstat(current)
		if err != nil || preferenceUnsafeInfo(info) || !info.IsDir() {
			return "", ErrPreferenceStore
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	info, err := os.Lstat(dataDir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := os.Mkdir(dataDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", ErrPreferenceStore
		}
		info, err = os.Lstat(dataDir)
	}
	if err != nil || preferenceUnsafeInfo(info) || !info.IsDir() {
		return "", ErrPreferenceStore
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return "", ErrPreferenceStore
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(info, rootInfo) {
		return "", ErrPreferenceStore
	}
	info, err = root.Lstat("preferences")
	if errors.Is(err, fs.ErrNotExist) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := root.Mkdir("preferences", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", ErrPreferenceStore
		}
		info, err = root.Lstat("preferences")
	}
	if err != nil || preferenceUnsafeInfo(info) || !info.IsDir() {
		return "", ErrPreferenceStore
	}
	return filepath.Join(dataDir, "preferences"), ctx.Err()
}

func preferenceValue(scope *core.Scope, key string) (string, bool) {
	if binding := preferenceOwner.Use(scope); binding != nil {
		value, found := binding.state.Get().Values[key]
		return value, found
	}
	return scope.Storage().GetItem(key)
}

func savePreferenceValue(scope *core.Scope, key, value string, remove bool) error {
	if binding := preferenceOwner.Use(scope); binding != nil {
		values := maps.Clone(binding.state.GetUntracked().Values)
		if remove {
			delete(values, key)
		} else {
			values[key] = value
		}
		return binding.replace(scope, values)
	}
	storage := scope.Storage()
	if remove {
		storage.RemoveItem(key)
		return storage.Err()
	}
	if err := storage.SetItem(key, value); err != nil {
		return err
	}
	return storage.Err()
}

func (binding *preferenceBinding) replace(scope *core.Scope, values map[string]string) error {
	if binding.update != nil || binding.guard != nil {
		return ErrPreferenceBusy
	}
	_, err := binding.persist(scope.Context(), binding.state.GetUntracked().Revision, values)
	return err
}

func (binding *preferenceBinding) persist(ctx context.Context, revision string, values map[string]string) (PreferenceState, error) {
	if binding.failure != nil {
		return PreferenceState{}, binding.failure
	}
	state, err := binding.store.Replace(ctx, revision, values)
	if err != nil {
		if errors.Is(err, ErrPreferenceUncertain) {
			binding.failure = err
			binding.problem.Set(preferenceStoreProblem)
		}
		return PreferenceState{}, err
	}
	binding.state.Set(state)
	return state.Clone(), nil
}

func preferenceStoreNotice(scope *core.Scope, colors settingsTheme) core.Node {
	return core.Dynamic(func(*core.Scope) core.Node {
		binding := preferenceOwner.Use(scope)
		if binding == nil || binding.problem.Get() == "" {
			return nil
		}
		return core.Text{
			TestID: "app-settings-preference-store-error", Role: core.RoleAlert, Content: binding.problem.Get(),
			Style: core.Style{Color: colors.danger, FontSize: 12},
		}
	})
}
