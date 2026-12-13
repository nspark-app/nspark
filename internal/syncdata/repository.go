package syncdata

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
)

var (
	// ErrInvalidContext 表示调用方没有提供可用的 context.Context。
	ErrInvalidContext = errors.New("syncdata: invalid context")
	// ErrRecordNotFound 表示请求的自定义数据记录不存在。
	ErrRecordNotFound = errors.New("syncdata: record not found")
)

// SecretMetadata 是秘密的可展示元数据，不包含秘密值。
type SecretMetadata struct {
	ID   string
	Kind string
}

// View 是供普通业务页面使用的自定义数据视图；秘密只返回 ID 和类型。
type View struct {
	Revision string
	Commands []Command
	Aliases  []Alias
	Secrets  []SecretMetadata
}

// Clone 返回不共享切片的视图副本。
func (view View) Clone() View {
	return View{
		Revision: view.Revision,
		Commands: slices.Clone(view.Commands),
		Aliases:  slices.Clone(view.Aliases),
		Secrets:  slices.Clone(view.Secrets),
	}
}

// Repository 提供自定义数据的本地业务读写入口。
// Store 负责加密和持久化，Repository 负责记录类型的 CRUD 与秘密展示边界。
type Repository struct {
	store *Store
}

// NewRepository 从已经打开的 Store 创建业务数据入口。
func NewRepository(store *Store) *Repository {
	return &Repository{store: store}
}

// NewID 生成可用于指令、别名或秘密记录的随机稳定 ID。
func NewID() string {
	return strings.ToLower(rand.Text())
}

// Snapshot 返回完整本地状态，包含秘密值；调用方只能在同步或明确的秘密业务边界使用。
func (repository *Repository) Snapshot() (StoreState, error) {
	if repository == nil || repository.store == nil {
		return StoreState{}, ErrStore
	}
	return repository.store.Snapshot()
}

// View 返回不含秘密值的普通业务视图。
func (repository *Repository) View() (View, error) {
	state, err := repository.Snapshot()
	if err != nil {
		return View{}, err
	}
	defer clearSecretValues(&state.Records)
	return viewFromState(state), nil
}

// Secret 按稳定 ID 读取一条秘密；调用方使用完 Value 后应尽快释放引用。
func (repository *Repository) Secret(id string) (Secret, error) {
	state, err := repository.Snapshot()
	if err != nil {
		return Secret{}, err
	}
	var result Secret
	found := false
	for _, secret := range state.Records.Secrets {
		if secret.ID == id {
			result, found = secret, true
			break
		}
	}
	clearSecretValues(&state.Records)
	if !found {
		return Secret{}, ErrRecordNotFound
	}
	return result, nil
}

// Replace 以 expected 修订号替换完整本地数据。
func (repository *Repository) Replace(ctx context.Context, expected string, records Records) (string, error) {
	if err := validRepositoryContext(ctx); err != nil {
		return "", err
	}
	if repository == nil || repository.store == nil {
		return "", ErrStore
	}
	state, err := repository.store.Replace(ctx, expected, records)
	if err != nil {
		return "", err
	}
	clearSecretValues(&state.Records)
	return state.Revision, nil
}

// CreateCommand 新增一条指令；ID 已存在时拒绝覆盖。
func (repository *Repository) CreateCommand(ctx context.Context, expected string, command Command) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		if containsCommand(records.Commands, command.ID) {
			return ErrDuplicateID
		}
		records.Commands = append(records.Commands, command)
		return nil
	})
}

// UpdateCommand 更新一条已有指令；不会因输入 ID 不存在而创建记录。
func (repository *Repository) UpdateCommand(ctx context.Context, expected string, command Command) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Commands {
			if records.Commands[index].ID == command.ID {
				records.Commands[index] = command
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

// DeleteCommand 删除一条已有指令；删除不存在的记录会返回 ErrRecordNotFound。
func (repository *Repository) DeleteCommand(ctx context.Context, expected, id string) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Commands {
			if records.Commands[index].ID == id {
				records.Commands = slices.Delete(records.Commands, index, index+1)
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

// CreateAlias 新增一条别名；ID 已存在时拒绝覆盖。
func (repository *Repository) CreateAlias(ctx context.Context, expected string, alias Alias) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		if containsAlias(records.Aliases, alias.ID) {
			return ErrDuplicateID
		}
		records.Aliases = append(records.Aliases, alias)
		return nil
	})
}

// UpdateAlias 更新一条已有别名；不会因输入 ID 不存在而创建记录。
func (repository *Repository) UpdateAlias(ctx context.Context, expected string, alias Alias) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Aliases {
			if records.Aliases[index].ID == alias.ID {
				records.Aliases[index] = alias
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

// DeleteAlias 删除一条已有别名；删除不存在的记录会返回 ErrRecordNotFound。
func (repository *Repository) DeleteAlias(ctx context.Context, expected, id string) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Aliases {
			if records.Aliases[index].ID == id {
				records.Aliases = slices.Delete(records.Aliases, index, index+1)
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

// CreateSecret 新增一条秘密；ID 已存在时拒绝覆盖。
func (repository *Repository) CreateSecret(ctx context.Context, expected string, secret Secret) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		if containsSecret(records.Secrets, secret.ID) {
			return ErrDuplicateID
		}
		records.Secrets = append(records.Secrets, secret)
		return nil
	})
}

// UpdateSecret 更新一条已有秘密；不会因输入 ID 不存在而创建记录。
func (repository *Repository) UpdateSecret(ctx context.Context, expected string, secret Secret) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Secrets {
			if records.Secrets[index].ID == secret.ID {
				records.Secrets[index] = secret
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

// DeleteSecret 删除一条已有秘密；删除不存在的记录会返回 ErrRecordNotFound。
func (repository *Repository) DeleteSecret(ctx context.Context, expected, id string) (string, error) {
	return repository.change(ctx, expected, func(records *Records) error {
		for index := range records.Secrets {
			if records.Secrets[index].ID == id {
				records.Secrets = slices.Delete(records.Secrets, index, index+1)
				return nil
			}
		}
		return ErrRecordNotFound
	})
}

func (repository *Repository) change(
	ctx context.Context,
	expected string,
	mutate func(*Records) error,
) (string, error) {
	if err := validRepositoryContext(ctx); err != nil {
		return "", err
	}
	if repository == nil || repository.store == nil {
		return "", ErrStore
	}
	state, err := repository.store.Snapshot()
	if err != nil {
		return "", err
	}
	defer clearSecretValues(&state.Records)
	if state.Revision != expected {
		return "", ErrStoreConflict
	}
	records := cloneRecords(state.Records)
	defer clearSecretValues(&records)
	if err := mutate(&records); err != nil {
		return "", err
	}
	next, err := repository.store.Replace(ctx, expected, records)
	if err != nil {
		return "", err
	}
	clearSecretValues(&next.Records)
	return next.Revision, nil
}

func clearSecretValues(records *Records) {
	if records == nil {
		return
	}
	for index := range records.Secrets {
		records.Secrets[index].Value = ""
	}
}

func viewFromState(state StoreState) View {
	view := View{
		Revision: state.Revision,
		Commands: slices.Clone(state.Records.Commands),
		Aliases:  slices.Clone(state.Records.Aliases),
		Secrets:  make([]SecretMetadata, 0, len(state.Records.Secrets)),
	}
	for _, secret := range state.Records.Secrets {
		view.Secrets = append(view.Secrets, SecretMetadata{ID: secret.ID, Kind: secret.Kind})
	}
	return view
}

func validRepositoryContext(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalidContext
	}
	return ctx.Err()
}

func containsCommand(commands []Command, id string) bool {
	for _, command := range commands {
		if command.ID == id {
			return true
		}
	}
	return false
}

func containsAlias(aliases []Alias, id string) bool {
	for _, alias := range aliases {
		if alias.ID == id {
			return true
		}
	}
	return false
}

func containsSecret(secrets []Secret, id string) bool {
	for _, secret := range secrets {
		if secret.ID == id {
			return true
		}
	}
	return false
}
