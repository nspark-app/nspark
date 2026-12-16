package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/githubaccount"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncprofile"
)

type credentialVault interface {
	Get(string) ([]byte, error)
	Set(string, []byte) error
	Delete(string) error
}

type githubAccountClient interface {
	Authorize(context.Context, func(githubaccount.DevicePrompt)) (githubaccount.AccessToken, error)
	CurrentUser(context.Context, []byte) (githubaccount.User, error)
	ListPrivateRepositories(context.Context, []byte) ([]githubaccount.Repository, error)
	CreatePrivateRepository(context.Context, []byte, githubaccount.RepositoryInput) (githubaccount.Repository, error)
}

// syncTargetHost 在图线程串行接受动作；后台只处理文件与凭据，不等待图线程回调。
// profile 只由唯一 worker 访问，Close 取消并等待 worker 后释放；页面销毁不销毁长期 profile。
type syncTargetHost struct {
	owner              *core.Scope
	ctx                context.Context
	cancel             context.CancelFunc
	dataDir            string
	credentials        credentialVault
	githubClient       githubAccountClient
	customGitHubClient bool
	githubState        *core.Signal[*settingsview.GitHubAccountState]
	githubToken        []byte
	githubCancel       context.CancelFunc
	githubGeneration   uint64
	state              *core.Signal[settingsview.SyncTargetState]
	customDataState    *core.Signal[*settingsview.CustomDataState]
	workers            sync.WaitGroup
	profile            *syncprofile.Profile
	customDataStore    *syncdata.Store
	customDataRepo     *syncdata.Repository
	recoveryJob        *syncPreviewJob
	recoveryRevision   string
	recoveryDiscard    syncflow.RecoveryDiscard
	installer          *installflow.Installer
	previewJob         *syncPreviewJob
	httpClient         *http.Client
	applyPreferences   settingsview.PreferenceApplier
	busy               bool
	closed             bool
}

func newSyncTargetHost(owner *core.Scope, credentials credentialVault) *syncTargetHost {
	ctx, cancel := context.WithCancel(owner.Context())
	if credentials == nil {
		credentials = synccredential.New()
	}
	host := &syncTargetHost{
		owner: owner, ctx: ctx, cancel: cancel, dataDir: owner.DataDir(), credentials: credentials,
		state:           core.NewSignal(owner, settingsview.SyncTargetState{}),
		customDataState: core.NewSignal(owner, &settingsview.CustomDataState{Busy: true}),
		githubState:     core.NewSignal(owner, &settingsview.GitHubAccountState{}),
	}
	owner.Cleanup(host.Close)
	var dataErr error
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		state, err := host.load(operation)
		dataErr = host.loadExistingCustomData(operation)
		return state, err
	}, func(error) { host.publishCustomData(dataErr) })
	return host
}

func (host *syncTargetHost) options() settingsview.SyncTargetOptions {
	var setClientID func(string) error
	if host.githubClient == nil || host.customGitHubClient {
		setClientID = host.setGitHubClientID
	}
	return settingsview.SyncTargetOptions{
		State: host.state.Get, Configure: host.configure, RemoveCredential: host.removeCredential,
		SwitchTarget: host.switchTarget, SwitchGitHub: host.switchGitHub,
		SetEnabled:      host.setSyncEnabled,
		ConfigureGitHub: host.configureGitHub,
		GitHub: settingsview.GitHubAccountOptions{
			State: host.githubAccountState, Login: host.loginGitHub, Cancel: host.cancelGitHub, Logout: host.logoutGitHub, SetClientID: setClientID,
			OpenURL:          func(value string) { host.owner.OpenURL(value, nil) },
			CreateRepository: host.createGitHubRepository,
		},
		Preview: host.preview, SetPreviewChoice: host.setPreviewChoice,
		CommitPreview: host.commitPreview, InspectRecovery: host.inspectRecovery,
		RotatePassphrase: host.rotatePassphrase,
		ApplyRecovery:    host.applyRecovery, DiscardRecovery: host.discardRecovery, CancelPreview: host.cancelPreview,
	}
}

func (host *syncTargetHost) customDataOptions() settingsview.CustomDataOptions {
	return settingsview.CustomDataOptions{
		State: host.customDataSnapshot,
		Load: func(ctx context.Context, done func(error)) {
			host.runCustomData(ctx, func(context.Context, *syncdata.Repository) error { return nil }, done)
		},
		CreateCommand: func(ctx context.Context, revision string, command syncdata.Command, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.CreateCommand(operation, revision, command)
				return err
			}, done)
		},
		UpdateCommand: func(ctx context.Context, revision string, command syncdata.Command, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.UpdateCommand(operation, revision, command)
				return err
			}, done)
		},
		DeleteCommand: func(ctx context.Context, revision, id string, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.DeleteCommand(operation, revision, id)
				return err
			}, done)
		},
		CreateAlias: func(ctx context.Context, revision string, alias syncdata.Alias, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.CreateAlias(operation, revision, alias)
				return err
			}, done)
		},
		UpdateAlias: func(ctx context.Context, revision string, alias syncdata.Alias, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.UpdateAlias(operation, revision, alias)
				return err
			}, done)
		},
		DeleteAlias: func(ctx context.Context, revision, id string, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.DeleteAlias(operation, revision, id)
				return err
			}, done)
		},
		CreateSecret: func(ctx context.Context, revision string, secret syncdata.Secret, done func(error)) {
			record := secret
			secret.Value = ""
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.CreateSecret(operation, revision, record)
				return err
			}, done, func() { record.Value = "" })
		},
		UpdateSecret: func(ctx context.Context, revision string, secret syncdata.Secret, done func(error)) {
			record := secret
			secret.Value = ""
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.UpdateSecret(operation, revision, record)
				return err
			}, done, func() { record.Value = "" })
		},
		DeleteSecret: func(ctx context.Context, revision, id string, done func(error)) {
			host.runCustomData(ctx, func(operation context.Context, repository *syncdata.Repository) error {
				_, err := repository.DeleteSecret(operation, revision, id)
				return err
			}, done)
		},
	}
}

func (host *syncTargetHost) customDataSnapshot() settingsview.CustomDataState {
	if host == nil || host.customDataState == nil {
		return settingsview.CustomDataState{}
	}
	state := host.customDataState.Get()
	if state == nil {
		return settingsview.CustomDataState{}
	}
	return state.Clone()
}

// 启动时只打开已有数据。首次保存或主动刷新之前，不为新用户生成本机密钥。
func (host *syncTargetHost) loadExistingCustomData(ctx context.Context) error {
	directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
	if err != nil {
		return err
	}
	_, err = os.Lstat(filepath.Join(directory, "data.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return syncdata.ErrStore
	}
	return host.ensureCustomDataStore(ctx)
}

// 串行写入结束后在图线程读取已确认的内存快照。即使检查点失败，也要反映已提交的本机变更。
func (host *syncTargetHost) publishCustomData(operationErr error) error {
	state := settingsview.CustomDataState{Ready: operationErr == nil}
	if host.customDataRepo != nil {
		view, err := host.customDataRepo.View()
		state.Ready, state.View = err == nil, view
		if err != nil {
			operationErr = err
		}
	}
	state.Problem = customDataProblem(operationErr)
	host.customDataState.Set(&state)
	return operationErr
}

func (host *syncTargetHost) runCustomData(
	ctx context.Context,
	work func(context.Context, *syncdata.Repository) error,
	done func(error),
	cleanup ...func(),
) {
	clearInputs := func() {
		for _, clearInput := range cleanup {
			if clearInput != nil {
				clearInput()
			}
		}
	}
	if done == nil {
		clearInputs()
		return
	}
	if host == nil || host.closed {
		clearInputs()
		done(syncdata.ErrStore)
		return
	}
	if ctx == nil {
		clearInputs()
		done(syncdata.ErrInvalidContext)
		return
	}
	if err := ctx.Err(); err != nil {
		clearInputs()
		done(err)
		return
	}
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		clearInputs()
		done(settingsview.ErrPreferenceBusy)
		return
	}
	host.busy = true
	targetState := host.state.GetUntracked()
	targetState.Busy = true
	host.state.Set(targetState)
	customState := host.customDataSnapshot()
	customState.Busy, customState.Problem = true, ""
	host.customDataState.Set(&customState)
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(host.ctx, cancel)
	host.workers.Go(func() {
		defer cancel()
		defer stop()
		defer clearInputs()
		err := host.ensureCustomDataStore(operation)
		if err == nil {
			err = work(operation, host.customDataRepo)
		}
		host.owner.Post(func() {
			if host.closed {
				return
			}
			host.busy = false
			targetState := host.state.GetUntracked()
			targetState.Busy = false
			host.state.Set(targetState)
			done(host.publishCustomData(err))
		})
	})
}

func customDataProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "操作已取消；本机数据未确认修改"
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时；请刷新并核对本机数据"
	case errors.Is(err, syncdata.ErrStoreConflict), errors.Is(err, syncdata.ErrRecordNotFound):
		return "数据已变化或记录不存在，请刷新后重试"
	case errors.Is(err, syncdata.ErrDuplicateID):
		return "记录 ID 已存在，请刷新后重试"
	case errors.Is(err, syncdata.ErrInvalidData), errors.Is(err, syncdata.ErrInvalidSecret):
		return "输入不符合数据格式或长度要求"
	default:
		return "本机数据不可用；未确认本次操作结果，请重新打开或刷新"
	}
}

func (host *syncTargetHost) githubAccountState() settingsview.GitHubAccountState {
	if host == nil || host.githubState == nil {
		return settingsview.GitHubAccountState{}
	}
	stored := host.githubState.Get()
	if stored == nil {
		return settingsview.GitHubAccountState{Available: host.githubClient != nil}
	}
	state := *stored
	state.Available = host.githubClient != nil
	state.Repositories = slices.Clone(state.Repositories)
	if state.Prompt != nil {
		prompt := *state.Prompt
		state.Prompt = &prompt
	}
	return state
}

// 仅在未预配置 OAuth 时允许临时启用设备登录，不持久化输入或替换正在使用的客户端。
func (host *syncTargetHost) setGitHubClientID(value string) error {
	if host.closed || host.githubCancel != nil || host.busy || (host.githubClient != nil && !host.customGitHubClient) {
		return settingsview.ErrPreferenceBusy
	}
	if value == "" {
		host.githubClient = nil
	} else {
		client, err := githubaccount.New(githubaccount.Config{ClientID: value})
		if err != nil {
			return err
		}
		host.githubClient = client
	}
	host.customGitHubClient = value != ""
	host.cancelGitHub()
	return nil
}

func (host *syncTargetHost) loginGitHub(ctx context.Context, done func(error)) {
	if done == nil || host == nil || host.closed || host.githubClient == nil {
		if done != nil {
			done(githubaccount.ErrInvalidRequest)
		}
		return
	}
	if host.busy || host.githubCancel != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if ctx == nil {
		done(settingsview.ErrPreferenceStore)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	host.clearGitHubToken()
	// 浏览器打开会让设置页失焦或隐藏；授权由应用宿主持有，只随宿主退出或用户取消而结束。
	operation, cancel := context.WithCancel(context.WithoutCancel(ctx))
	host.githubCancel = cancel
	host.githubGeneration++
	generation := host.githubGeneration
	stop := context.AfterFunc(host.ctx, cancel)
	state := settingsview.GitHubAccountState{Available: true, Busy: true}
	host.githubState.Set(&state)
	client := host.githubClient
	host.workers.Go(func() {
		defer stop()
		defer cancel()
		token, err := client.Authorize(operation, func(value githubaccount.DevicePrompt) {
			host.owner.Post(func() {
				if host.closed || host.githubGeneration != generation {
					return
				}
				prompt := &settingsview.GitHubDevicePrompt{UserCode: value.UserCode, VerificationURL: value.VerificationURL}
				current := *host.githubState.GetUntracked()
				current.Prompt = prompt
				host.githubState.Set(&current)
				host.owner.OpenURL(value.VerificationURL, func(opened bool) {
					if opened || host.closed || host.githubGeneration != generation {
						return
					}
					current := *host.githubState.GetUntracked()
					current.Problem = "无法自动打开 GitHub 验证页，请手动打开验证页并输入上方验证码"
					host.githubState.Set(&current)
				})
			})
		})
		defer token.Clear()
		var user githubaccount.User
		var repositories []githubaccount.Repository
		if err == nil {
			user, err = client.CurrentUser(operation, token.Value)
		}
		if err == nil {
			repositories, err = client.ListPrivateRepositories(operation, token.Value)
		}
		if err == nil {
			if host.owner.Disposed() || operation.Err() != nil {
				return
			}
			secret := bytes.Clone(token.Value)
			host.owner.Post(func() {
				defer clear(secret)
				if host.closed || host.githubGeneration != generation {
					return
				}
				host.githubCancel = nil
				host.clearGitHubToken()
				host.githubToken = bytes.Clone(secret)
				host.githubState.Set(&settingsview.GitHubAccountState{
					Available: true, Authenticated: true, Login: user.Login,
					Repositories: githubRepositories(repositories),
				})
				if done != nil {
					done(nil)
				}
			})
			return
		}
		host.owner.Post(func() {
			if host.closed || host.githubGeneration != generation {
				return
			}
			host.githubCancel = nil
			host.githubState.Set(&settingsview.GitHubAccountState{
				Available: true, Problem: githubAccountProblem(err),
			})
			if done != nil {
				done(err)
			}
		})
	})
}

func (host *syncTargetHost) cancelGitHub() {
	if host == nil || host.closed {
		return
	}
	if host.githubCancel != nil {
		host.githubCancel()
		host.githubCancel = nil
	}
	host.githubGeneration++
	host.clearGitHubToken()
	available := host.githubClient != nil
	host.githubState.Set(&settingsview.GitHubAccountState{Available: available})
}

// logoutGitHub 只退出当前设置页持有的临时 GitHub 登录态，不删除已保存同步目标的本机凭据。
func (host *syncTargetHost) logoutGitHub() {
	host.cancelGitHub()
}

func (host *syncTargetHost) createGitHubRepository(
	ctx context.Context,
	name string,
	description string,
	done func(settingsview.GitHubRepository, error),
) {
	if done == nil || host == nil || host.closed || host.githubClient == nil || len(host.githubToken) == 0 {
		if done != nil {
			done(settingsview.GitHubRepository{}, githubaccount.ErrUnauthorized)
		}
		return
	}
	if host.busy || host.githubCancel != nil {
		done(settingsview.GitHubRepository{}, settingsview.ErrPreferenceBusy)
		return
	}
	if ctx == nil {
		done(settingsview.GitHubRepository{}, githubaccount.ErrInvalidRequest)
		return
	}
	if err := ctx.Err(); err != nil {
		done(settingsview.GitHubRepository{}, err)
		return
	}
	secret := bytes.Clone(host.githubToken)
	// 忙碌状态会重建设置面板的动态作用域；创建请求不能依赖该临时 UI 上下文。
	operation, cancel := context.WithCancel(context.WithoutCancel(ctx))
	host.githubCancel = cancel
	host.githubGeneration++
	generation := host.githubGeneration
	stop := context.AfterFunc(host.ctx, cancel)
	state := *host.githubState.GetUntracked()
	state.Busy, state.Problem = true, ""
	host.githubState.Set(&state)
	client := host.githubClient
	host.workers.Go(func() {
		defer clear(secret)
		defer cancel()
		defer stop()
		repository, err := client.CreatePrivateRepository(operation, secret, githubaccount.RepositoryInput{
			Name: name, Description: description,
		})
		host.owner.Post(func() {
			if host.closed || host.githubGeneration != generation {
				return
			}
			host.githubCancel = nil
			current := *host.githubState.GetUntracked()
			current.Busy = false
			if err == nil {
				current.Repositories = slices.Insert(slices.Clone(current.Repositories), 0, settingsview.GitHubRepository{
					Owner: repository.Owner, Name: repository.Name, FullName: repository.FullName,
					DefaultBranch: repository.DefaultBranch,
				})
				current.Problem = ""
			} else {
				current.Problem = githubAccountProblem(err)
			}
			host.githubState.Set(&current)
			done(settingsview.GitHubRepository{
				Owner: repository.Owner, Name: repository.Name, FullName: repository.FullName,
				DefaultBranch: repository.DefaultBranch,
			}, err)
		})
	})
}

func githubRepositories(repositories []githubaccount.Repository) []settingsview.GitHubRepository {
	result := make([]settingsview.GitHubRepository, 0, len(repositories))
	for _, repository := range repositories {
		result = append(result, settingsview.GitHubRepository{
			Owner: repository.Owner, Name: repository.Name, FullName: repository.FullName,
			DefaultBranch: repository.DefaultBranch,
		})
	}
	return result
}

func githubAccountProblem(err error) string {
	withResponseDetails := func(message string) string {
		var responseError *githubaccount.ResponseError
		if !errors.As(err, &responseError) {
			return message
		}
		details := fmt.Sprintf("（HTTP %d", responseError.StatusCode)
		if responseError.RequestID != "" {
			details += "，请求 ID " + responseError.RequestID
		}
		return message + details + "）"
	}
	switch {
	case errors.Is(err, githubaccount.ErrCreationUncertain):
		message := "无法确认仓库创建结果，请先检查 GitHub 仓库列表，避免重复创建"
		switch {
		case errors.Is(err, githubaccount.ErrUnavailable):
			message = "GitHub 服务或网络中断，无法确认仓库创建结果；请先检查仓库列表再重试"
		case errors.Is(err, githubaccount.ErrInvalidResponse):
			message = "GitHub 返回异常响应，无法确认仓库创建结果；请先检查仓库列表再重试"
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			message = "创建请求中断，无法确认仓库创建结果；请先检查仓库列表再重试"
		}
		return withResponseDetails(message)
	case errors.Is(err, context.Canceled):
		return "GitHub 登录已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "GitHub 请求超时，请重试"
	case errors.Is(err, githubaccount.ErrDeviceExpired):
		return "验证码已过期，请重新登录"
	case errors.Is(err, githubaccount.ErrAccessDenied):
		return "已取消 GitHub 授权"
	case errors.Is(err, githubaccount.ErrDeviceFlowDisabled):
		return "请在 GitHub OAuth App 设置中启用 Device Flow 后重试"
	case errors.Is(err, githubaccount.ErrUnavailable):
		return "无法连接 GitHub，请检查网络和代理设置后重试"
	case errors.Is(err, githubaccount.ErrInvalidResponse):
		return "GitHub 返回了无法识别的响应，请检查网络和 OAuth 应用配置"
	case errors.Is(err, githubaccount.ErrTooManyRepositories):
		return "私有仓库数量超过读取上限"
	case errors.Is(err, githubaccount.ErrInvalidRequest):
		return "GitHub 请求参数无效，请检查登录配置和仓库信息"
	case errors.Is(err, githubaccount.ErrRequestRejected):
		return "GitHub 拒绝了请求，请检查授权范围、账号策略和请求信息"
	case errors.Is(err, githubaccount.ErrUnauthorized), errors.Is(err, githubaccount.ErrMissingScope):
		return "GitHub 授权无效或权限不足，请重新登录"
	case errors.Is(err, githubaccount.ErrRateLimited):
		return "GitHub 请求过于频繁，请稍后重试"
	case errors.Is(err, githubaccount.ErrInvalidRepository), errors.Is(err, githubaccount.ErrConflict):
		return "仓库名称无效或已存在，请检查后重试"
	case errors.Is(err, githubaccount.ErrForbidden):
		return withResponseDetails("GitHub 拒绝此操作，请检查授权范围或组织策略")
	default:
		return withResponseDetails("GitHub 请求失败，请稍后重试")
	}
}

func (host *syncTargetHost) clearGitHubToken() {
	clear(host.githubToken)
	host.githubToken = nil
}

// customDataCredentialID 将自定义数据绑定到应用级本机密钥，不随同步 profile
// 或目标地址变化；标识中不直接包含 profile ID、目标地址或密钥内容。
func customDataCredentialID() string {
	digest := sha256.Sum256([]byte("nspark.syncdata.local.key.v1"))
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:]))
}

func legacyCustomDataCredentialID(profileID string) string {
	digest := sha256.Sum256([]byte("nspark.syncdata.key.v1\x00" + profileID))
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:]))
}

// ensureCustomDataStore 延迟初始化自定义数据源，避免仅配置同步目标就创建空数据密钥。
// 已存在的数据文件使用新密钥打开失败时直接拒绝，不把不可解密的数据当作空快照。
func (host *syncTargetHost) ensureCustomDataStore(ctx context.Context) error {
	if host.customDataStore != nil {
		return nil
	}
	directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
	if err != nil {
		return err
	}
	keyID := customDataCredentialID()
	key, err := host.credentials.Get(keyID)
	if errors.Is(err, synccredential.ErrNotFound) {
		var legacyKey []byte
		legacyErr := synccredential.ErrNotFound
		if host.profile != nil {
			legacyKey, legacyErr = host.credentials.Get(legacyCustomDataCredentialID(host.profile.ID()))
		}
		if legacyErr == nil {
			key, err = bytes.Clone(legacyKey), nil
			clear(legacyKey)
		} else if !errors.Is(legacyErr, synccredential.ErrNotFound) {
			err = legacyErr
		} else {
			if _, fileErr := os.Stat(filepath.Join(host.dataDir, "sync", "data.json")); fileErr == nil {
				clear(key)
				return syncprofile.ErrCredential
			} else if !errors.Is(fileErr, os.ErrNotExist) {
				clear(key)
				return syncdata.ErrStore
			}
			key, err = syncdata.NewKey()
		}
		if err == nil {
			err = host.credentials.Set(keyID, key)
		}
		if err == nil {
			var stored []byte
			stored, err = host.credentials.Get(keyID)
			if err == nil && !bytes.Equal(stored, key) {
				err = synccredential.ErrInvalidCredential
			}
			clear(stored)
		}
	}
	if err != nil {
		clear(key)
		return syncprofile.ErrCredential
	}
	store, err := syncdata.OpenStore(ctx, directory, key)
	clear(key)
	if err != nil {
		return err
	}
	host.customDataStore = store
	host.customDataRepo = syncdata.NewRepository(store)
	return nil
}

func (host *syncTargetHost) configureGitHub(ctx context.Context, target syncprofile.Target, done func(error)) {
	host.saveGitHubTarget(ctx, target, host.configure, done)
}

func (host *syncTargetHost) switchGitHub(ctx context.Context, target syncprofile.Target, done func(error)) {
	host.saveGitHubTarget(ctx, target, host.switchTarget, done)
}

// 设备登录仅用于本次列出的自有仓库。保存完成后同时结束登录态，避免下一次新增目标复用旧列表。
func (host *syncTargetHost) saveGitHubTarget(
	ctx context.Context, target syncprofile.Target,
	save func(context.Context, syncprofile.Target, []byte, func(error)), done func(error),
) {
	if done == nil || host == nil || host.closed {
		return
	}
	if ctx == nil || target.Kind != syncprofile.GitHub || target.Endpoint != "https://api.github.com" {
		done(githubaccount.ErrInvalidRequest)
		return
	}
	account := host.githubAccountState()
	if account.Busy {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if !account.Authenticated || len(host.githubToken) == 0 || !slices.ContainsFunc(account.Repositories, func(repo settingsview.GitHubRepository) bool {
		return repo.Owner == target.Owner && repo.Name == target.Repository
	}) {
		done(githubaccount.ErrUnauthorized)
		return
	}
	generation := host.githubGeneration
	save(ctx, target, host.githubToken, func(err error) {
		if err == nil && host.githubGeneration == generation {
			host.cancelGitHub()
		}
		done(err)
	})
}

const syncPreviewTimeout = 30 * time.Second

// syncPreviewJob 记录一次预览的全部资源。网络阶段结束后才取得图线程编辑屏障
// 和安装清单租约；关闭应用时不依赖回调是否仍在队列中才能找回这些资源。
type syncPreviewJob struct {
	mu                   sync.Mutex
	ctx                  context.Context
	cancel               context.CancelFunc
	passphrase           []byte
	connection           *syncprofile.Connection
	applied              syncflow.AppliedState
	checkpoint           *syncinventory.Checkpoint
	preferences          syncmerge.Snapshot
	customRevision       string
	customData           syncdata.Records
	recoverySnapshot     syncmerge.Snapshot
	recoveryBeforeValues map[string]string
	recoveryValues       map[string]string
	recoveryPlugins      []syncinventory.Plugin
	recoveryObserved     settingsview.SyncRecoveryObservation
	recoveryDone         func(error)
	records              []catalog.Record
	guard                *settingsview.PreferenceGuard
	lease                *installflow.SnapshotLease
	plan                 *syncprofile.Plan
	previewChanges       settingsview.SyncPreviewConflicts
	done                 func(error)
	running              sync.WaitGroup
	operationCancel      context.CancelFunc
	operation            context.Context
	stopExpiry           func() bool
}

// preview 在图线程冻结偏好和插件快照，后台只读取远端并准备一次性计划。
// 成功只发布预览，不写远端、不应用候选；计划和屏障由应用根持有到取消或后续收尾。
func (host *syncTargetHost) preview(ctx context.Context, passphrase []byte, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	state := host.state.GetUntracked()
	if !state.Enabled {
		done(syncflow.ErrDisabled)
		return
	}
	if !state.Configured || !state.CredentialReady || state.Unavailable || state.RecoveryRequired || host.profile == nil {
		done(syncprofile.ErrCredential)
		return
	}
	if host.previewJob != nil {
		oldJob := host.previewJob
		oldJob.cancel()
		host.releasePreviewResources(oldJob)
		host.previewJob = nil
	}
	lifetime, cancel := context.WithCancel(ctx)
	operation, stopPreparation := context.WithTimeout(lifetime, syncPreviewTimeout)
	job := &syncPreviewJob{
		ctx: lifetime, cancel: cancel, passphrase: bytes.Clone(passphrase), done: done,
		operation: operation, operationCancel: stopPreparation,
	}
	host.previewJob = job
	host.busy = true
	state.Busy, state.PreviewBusy, state.PreviewReady = true, true, false
	state.PreviewConflicts, state.PreviewGeneration, state.Problem = nil, "", ""
	host.state.Set(state)
	stop := context.AfterFunc(host.ctx, cancel)
	job.running.Add(1)
	host.workers.Go(func() {
		defer job.running.Done()
		defer stop()
		host.previewReadRemote(job)
	})
}

func (host *syncTargetHost) previewReadRemote(job *syncPreviewJob) {
	job.mu.Lock()
	ctx, passphrase := job.operation, job.passphrase
	job.mu.Unlock()
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err == nil {
		err = host.ensureCustomDataStore(ctx)
	}
	if err == nil {
		var local syncdata.StoreState
		local, err = host.customDataStore.VerifiedSnapshot(ctx)
		if err == nil {
			job.customRevision, job.customData = local.Revision, local.Records
		}
	}
	if err == nil {
		var connection *syncprofile.Connection
		connection, err = host.profile.Connect(ctx, syncprofile.ConnectOptions{
			Enabled: true, Credentials: host.credentials, Codec: codec, HTTPClient: host.httpClient,
		})
		if err == nil {
			var applied syncflow.AppliedState
			applied, err = connection.ReadApplied(ctx, passphrase)
			if err == nil {
				var checkpoint *syncinventory.Checkpoint
				if len(applied.Checkpoint) > 0 {
					checkpoint, err = syncinventory.DecodeCheckpoint(applied.Checkpoint)
				}
				if err == nil {
					job.mu.Lock()
					job.connection, job.applied, job.checkpoint = connection, applied, checkpoint
					job.mu.Unlock()
				} else {
					clear(applied.Checkpoint)
				}
			}
		}
	}
	if err != nil {
		job.clearPassphrase()
		host.finishPreview(job, err)
		return
	}
	host.owner.Post(func() { host.capturePreview(job) })
}

func (host *syncTargetHost) capturePreview(job *syncPreviewJob) {
	if host.closed || host.previewJob != job {
		host.finishPreview(job, context.Canceled)
		return
	}
	if err := job.operation.Err(); err != nil {
		host.finishPreview(job, err)
		return
	}
	guard, err := settingsview.BeginPreferenceGuard(job.ctx, host.owner)
	if err == nil && host.installer == nil {
		err = installflow.ErrUnavailable
	}
	var lease *installflow.SnapshotLease
	if err == nil {
		lease, err = host.installer.AcquireSnapshot()
	}
	if err == nil {
		var preferences syncmerge.Snapshot
		preferences, err = settingsview.CaptureSyncPreferencesWithGuard(host.owner, guard)
		if err == nil && job.checkpoint.DataRevision() != "" && job.customRevision == "" {
			err = syncdata.ErrDataUnavailable
		}
		if err == nil {
			job.mu.Lock()
			job.preferences, job.records, job.guard, job.lease = preferences, lease.Records(), guard, lease
			job.mu.Unlock()
		}
	}
	if err != nil {
		if lease != nil {
			lease.Close()
		}
		if guard != nil {
			guard.Close()
		}
		job.clearPassphrase()
		host.finishPreview(job, err)
		return
	}
	if err := job.operation.Err(); err != nil {
		host.finishPreview(job, err)
		return
	}
	job.running.Add(1)
	host.workers.Go(func() {
		defer job.running.Done()
		host.preparePreview(job)
	})
}

func (host *syncTargetHost) preparePreview(job *syncPreviewJob) {
	job.mu.Lock()
	ctx, passphrase := job.operation, job.passphrase
	connection, applied, checkpoint := job.connection, job.applied, job.checkpoint
	preferences, customData, customRevision, records := job.preferences, job.customData, job.customRevision, job.records
	job.mu.Unlock()
	baseline := syncmerge.Snapshot(nil)
	if applied.Baseline != nil {
		baseline = applied.Baseline.Snapshot
	}
	// 从未写入的 Store 不能为已有基线生成删除墓碑。首次同步仍可接收远端新增记录。
	data := &customData
	if customRevision == "" {
		data = nil
	}
	local, err := settingsview.BuildSyncConfigurationSnapshotWithData(preferences, records, data, baseline, checkpoint)
	var plan *syncprofile.Plan
	if err == nil {
		plan, err = connection.Prepare(ctx, passphrase, syncflow.RecordedRequest{
			Enabled: true, Local: local, AppliedRevision: applied.JournalRevision,
		})
	}
	var preview syncflow.Preview
	if err == nil {
		preview, err = plan.Preview()
	}
	if err == nil && len(preview.Conflicts) == 0 {
		job.previewChanges, err = job.previewLocalChanges(preview.AutoMerged)
	}
	clearSyncSnapshot(preview.AutoMerged)
	if err == nil {
		job.mu.Lock()
		job.plan = plan
		job.mu.Unlock()
	}
	if err != nil && plan != nil {
		_ = plan.Discard()
	}
	job.clearPassphrase()
	if err == nil {
		host.finishPreview(job, nil, preview)
	} else {
		host.finishPreview(job, err)
	}
}

// 每次选择都重新计算闲置期限。图线程核对操作身份，避免迟到的取消清理新预览或提交。
func (host *syncTargetHost) awaitPreviewChoice(job *syncPreviewJob) {
	if job.stopExpiry != nil {
		job.stopExpiry()
	}
	job.operationCancel()
	idle, cancel := context.WithTimeout(job.ctx, syncPreviewTimeout)
	job.operation, job.operationCancel = idle, cancel
	job.stopExpiry = context.AfterFunc(idle, func() {
		host.owner.Post(func() {
			if !host.closed && host.previewJob == job && !host.busy && job.operation == idle {
				host.expirePreview()
			}
		})
	})
}

func (host *syncTargetHost) expirePreview() {
	host.cancelPreview()
	state := host.state.GetUntracked()
	state.Problem = "同步预览已失效，已恢复本机编辑。请重新生成预览。"
	host.state.Set(state)
}

func (host *syncTargetHost) cancelPreview() {
	if host == nil || host.closed {
		return
	}
	job := host.previewJob
	if job != nil {
		job.cancel()
		job.mu.Lock()
		if job.operationCancel != nil {
			job.operationCancel()
		}
		job.mu.Unlock()
		if !host.busy {
			host.releasePreviewResources(job)
			host.previewJob = nil
		}
	}
	state := host.state.GetUntracked()
	state.PreviewReady, state.PreviewConflicts, state.PreviewGeneration = false, nil, ""
	if !host.busy {
		state.PreviewBusy, state.Busy = false, false
	}
	host.state.Set(state)
}

func (host *syncTargetHost) setPreviewChoice(index int, choice settingsview.SyncPreviewChoice) {
	if host == nil || host.closed || host.previewJob == nil || host.busy {
		return
	}
	state := host.state.GetUntracked()
	if !state.PreviewReady || state.PreviewConflicts == nil || index < 0 || index >= len(state.PreviewConflicts.Items) {
		return
	}
	if host.previewJob.operation.Err() != nil {
		host.expirePreview()
		return
	}
	host.awaitPreviewChoice(host.previewJob)
	items := slices.Clone(state.PreviewConflicts.Items)
	items[index].Choice = choice
	pending := &settingsview.SyncPreviewConflicts{Items: items}
	state.PreviewConflicts = pending
	resolutions, err := syncPreviewResolutions(pending)
	job := host.previewJob
	if err != nil || job.plan == nil {
		host.state.Set(state)
		return
	}
	pending.Checking = true
	host.state.Set(state)
	// 确认全部选择后才解析候选。新的选择、取消和超时都使本次核对失效。
	operation := job.operation
	job.running.Add(1)
	host.workers.Go(func() {
		defer job.running.Done()
		if operation.Err() != nil {
			return
		}
		resolved, err := job.plan.Resolve(resolutions)
		defer clearSyncSnapshot(resolved)
		var result settingsview.SyncPreviewConflicts
		if err == nil && operation.Err() == nil {
			result, err = job.previewLocalChanges(resolved)
		}
		result.Items = items
		host.owner.Post(func() {
			current := host.state.GetUntracked()
			if host.closed || host.previewJob != job || operation.Err() != nil || current.PreviewConflicts != pending {
				return
			}
			if err != nil {
				result.Problem = settingsview.SyncTargetError(syncflow.ErrInvalidResolution)
			}
			current.PreviewConflicts = &result
			host.state.Set(current)
		})
	})
}

type syncCommitResult struct {
	result  syncflow.CommitResult
	values  map[string]string
	plugins []syncinventory.Plugin
	data    syncdata.Records
	hasData bool
}

func (host *syncTargetHost) commitPreview(ctx context.Context, passphrase []byte, choices []settingsview.SyncPreviewChoice, done func(error)) {
	if done == nil || host == nil || host.closed || host.busy || host.previewJob == nil {
		if done != nil {
			done(settingsview.ErrPreferenceBusy)
		}
		return
	}
	state := host.state.GetUntracked()
	if !state.PreviewReady || host.applyPreferences == nil {
		done(settingsview.ErrPreferenceStore)
		return
	}
	job := host.previewJob
	if err := job.operation.Err(); err != nil {
		host.expirePreview()
		done(err)
		return
	}
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err != nil {
		done(err)
		return
	}
	previewChoices, err := syncPreviewResolutions(state.PreviewConflicts)
	if err != nil {
		done(err)
		return
	}
	if len(choices) != len(state.PreviewConflicts.Items) {
		done(syncflow.ErrUnresolved)
		return
	}
	for index, item := range state.PreviewConflicts.Items {
		if choices[index] != item.Choice {
			done(syncflow.ErrUnresolved)
			return
		}
	}
	if state.PreviewConflicts.Problem != "" {
		done(syncflow.ErrInvalidResolution)
		return
	}
	if slices.ContainsFunc(state.PreviewConflicts.PluginChanges, settingsview.SyncPluginChange.Blocked) {
		done(settingsview.ErrSyncPluginApply)
		return
	}
	job.stopExpiry()
	job.stopExpiry = nil
	job.operationCancel()
	value := bytes.Clone(passphrase)
	operation, cancel := context.WithTimeout(ctx, syncPreviewTimeout)
	stop := context.AfterFunc(job.ctx, cancel)
	job.mu.Lock()
	job.operationCancel = func() {
		stop()
		cancel()
	}
	job.operation = operation
	job.mu.Unlock()
	host.busy = true
	state.Busy, state.PreviewBusy = true, true
	host.state.Set(state)
	job.running.Add(1)
	host.workers.Go(func() {
		defer job.running.Done()
		defer clear(value)
		job.mu.Lock()
		plan, connection := job.plan, job.connection
		job.mu.Unlock()
		if plan == nil || connection == nil {
			host.finishCommit(job, syncCommitResult{}, settingsview.ErrPreferenceConsumed, done)
			return
		}
		resolved, err := plan.Resolve(previewChoices)
		defer clearSyncSnapshot(resolved)
		committed := syncCommitResult{}
		if err == nil {
			committed, err = job.prepareCommit(codec, host.profile.ID(), resolved)
		}
		if err == nil {
			var local syncdata.StoreState
			local, err = host.customDataStore.VerifiedSnapshot(operation)
			if err == nil && local.Revision != job.customRevision {
				err = syncdata.ErrStoreConflict
			}
			clearSyncData(&local.Records)
		}
		if err == nil {
			committed.result, err = plan.Commit(operation, value, previewChoices)
		}
		if err != nil {
			host.finishCommit(job, committed, err, done)
			return
		}
		job.mu.Lock()
		job.plan = nil
		job.passphrase = bytes.Clone(value)
		job.mu.Unlock()
		host.owner.Post(func() { host.applyCommitted(job, committed, done) })
	})
}

// rotatePassphrase 在后台核对远端和本机配对，任务结束前清理借入口令的副本。
func (host *syncTargetHost) rotatePassphrase(ctx context.Context, current, next []byte, done func(error)) {
	if done == nil || host == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	state := host.state.GetUntracked()
	switch {
	case ctx == nil || !state.Configured || state.Unavailable || host.profile == nil:
		done(syncprofile.ErrInvalidProfile)
		return
	case ctx.Err() != nil:
		done(ctx.Err())
		return
	case !state.Enabled:
		done(syncflow.ErrDisabled)
		return
	case state.RecoveryRequired:
		done(syncflow.ErrRecoveryRequired)
		return
	case !state.CredentialReady:
		done(syncprofile.ErrCredential)
		return
	}
	oldBytes, newBytes := bytes.Clone(current), bytes.Clone(next)
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		defer clear(oldBytes)
		defer clear(newBytes)
		operation, cancel := context.WithTimeout(operation, syncPreviewTimeout)
		defer cancel()
		codec, err := settingsview.NewSyncConfigurationCodec()
		if err != nil {
			return state, err
		}
		connection, err := host.profile.Connect(operation, syncprofile.ConnectOptions{
			Enabled: true, Credentials: host.credentials, Codec: codec, HTTPClient: host.httpClient,
		})
		if err == nil {
			_, err = connection.RotatePassphrase(operation, oldBytes, newBytes)
		}
		actual, refreshErr := host.selectedTargetState(host.ctx)
		if err != nil {
			return actual, err
		}
		return actual, refreshErr
	}, done)
}

// prepareCommit 在写入恢复日志和远端前核对完整决议，并推演启用状态检查点。
func (job *syncPreviewJob) prepareCommit(
	codec *settingsview.SyncConfigurationCodec,
	profileID string,
	resolved syncmerge.Snapshot,
) (syncCommitResult, error) {
	var candidate syncCommitResult
	plugins, err := codec.Plugins(resolved)
	if err != nil {
		return candidate, err
	}
	projected := slices.Clone(job.records)
	desired, err := validateSyncPluginIntent(projected, plugins)
	if err != nil {
		return candidate, err
	}
	for index := range projected {
		projected[index].Enabled = desired[projected[index].Manifest.ID]
	}
	// 占位 revision 与 Store 实际新修订号等长，避免编码误差漏过容量检查。
	revision := job.customRevision
	if placeholder := rand.Text(); len(placeholder) > len(revision) {
		revision = placeholder
	}
	checkpoint, err := codec.InventoryCheckpointWithDataRevision(resolved, projected, revision)
	if err != nil {
		return candidate, err
	}
	encoded, err := syncinventory.EncodeCheckpoint(checkpoint)
	if err != nil {
		return candidate, err
	}
	defer clear(encoded)
	if err := syncflow.CheckCheckpointSize(profileID, encoded); err != nil {
		return candidate, err
	}
	candidate.plugins = plugins
	candidate.values, err = codec.Values(resolved)
	if err != nil {
		return candidate, err
	}
	candidate.hasData, err = codec.HasCustomDataRecords(resolved)
	if err != nil {
		return candidate, err
	}
	if !candidate.hasData {
		candidate.hasData = job.customRevision == ""
	}
	candidate.data, err = codec.CustomData(resolved)
	return candidate, err
}

func (host *syncTargetHost) inspectRecovery(
	ctx context.Context,
	passphrase, remotePassphrase []byte,
	done func(settingsview.SyncRecoveryObservation, error),
) {
	if done == nil || host == nil || host.closed || host.busy || host.profile == nil {
		if done != nil {
			done(settingsview.SyncRecoveryUninspected, settingsview.ErrPreferenceBusy)
		}
		return
	}
	state := host.state.GetUntracked()
	if !state.Enabled {
		done(settingsview.SyncRecoveryUninspected, syncflow.ErrDisabled)
		return
	}
	if !state.Configured || !state.CredentialReady || !state.RecoveryRequired || state.Unavailable {
		done(settingsview.SyncRecoveryUninspected, syncflow.ErrRecoveryRequired)
		return
	}
	if err := ctx.Err(); err != nil {
		done(settingsview.SyncRecoveryUninspected, err)
		return
	}
	value, remote := bytes.Clone(passphrase), bytes.Clone(remotePassphrase)
	operation, cancel := context.WithTimeout(ctx, syncPreviewTimeout)
	stop := context.AfterFunc(host.ctx, cancel)
	host.recoveryRevision = ""
	host.recoveryDiscard = syncflow.RecoveryDiscard{}
	state.RecoveryObserved = settingsview.SyncRecoveryUninspected
	state.CanDiscardRecovery = false
	host.busy = true
	state.Busy = true
	host.state.Set(state)
	host.workers.Go(func() {
		defer clear(value)
		defer clear(remote)
		defer cancel()
		defer stop()
		codec, err := settingsview.NewSyncConfigurationCodec()
		var observation settingsview.SyncRecoveryObservation
		var revision string
		var discard syncflow.RecoveryDiscard
		if err == nil {
			var connection *syncprofile.Connection
			connection, err = host.profile.Connect(operation, syncprofile.ConnectOptions{
				Enabled: true, Credentials: host.credentials, Codec: codec, HTTPClient: host.httpClient,
			})
			if err == nil {
				var report syncflow.RecoveryReport
				report, err = connection.InspectRecoveryWithRemotePassphrase(operation, value, remote)
				if err == nil {
					observation = syncRecoveryObservation(report.RemoteState)
					discard = report.Discard
					if observation == settingsview.SyncRecoveryRemoteCandidate {
						revision = report.JournalRevision
					}
				}
				clearSyncSnapshot(report.Before)
				clearSyncSnapshot(report.Candidate)
				clearSyncSnapshot(report.Remote)
			}
		}
		host.owner.Post(func() {
			if host.closed {
				return
			}
			host.busy = false
			current := host.state.GetUntracked()
			current.Busy = false
			if err == nil {
				host.recoveryRevision = revision
				host.recoveryDiscard = discard
				current.CanDiscardRecovery = discard.Available()
				current.RecoveryRequired = true
				current.RecoveryObserved = observation
				current.Problem = ""
			} else {
				// 只有重新读取日志确认没有候选，才解除上次不确定结果留下的阻塞。
				if errors.Is(err, syncflow.ErrNoRecovery) {
					current.RecoveryRequired = false
				}
				current.Problem = settingsview.SyncTargetError(err)
			}
			host.state.Set(current)
			done(observation, err)
		})
	})
}

// discardRecovery 仅清理已核对且用户明确放弃的候选，不触发配置应用或远端写入。
func (host *syncTargetHost) discardRecovery(ctx context.Context, passphrase, remotePassphrase []byte, done func(error)) {
	if done == nil || host == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	state := host.state.GetUntracked()
	expected := host.recoveryDiscard
	if ctx == nil || !state.Configured || !state.Enabled || !state.CredentialReady || !state.RecoveryRequired ||
		state.Unavailable || !state.CanDiscardRecovery || !expected.Available() || host.profile == nil {
		done(syncflow.ErrRecoveryStateChanged)
		return
	}
	value, remote := bytes.Clone(passphrase), bytes.Clone(remotePassphrase)
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		defer clear(value)
		defer clear(remote)
		operation, cancel := context.WithTimeout(operation, syncPreviewTimeout)
		defer cancel()
		codec, err := settingsview.NewSyncConfigurationCodec()
		if err != nil {
			return state, err
		}
		connection, err := host.profile.Connect(operation, syncprofile.ConnectOptions{
			Enabled: true, Credentials: host.credentials, Codec: codec, HTTPClient: host.httpClient,
		})
		if err == nil {
			err = connection.DiscardRecovery(operation, value, remote, expected)
		}
		actual, refreshErr := host.selectedTargetState(host.ctx)
		if err != nil && (!errors.Is(err, syncflow.ErrRecoveryRequired) || refreshErr != nil || actual.RecoveryRequired) {
			return actual, err
		}
		return actual, refreshErr
	}, done)
}

// applyRecovery 只在用户明确确认后重放已提交的完整候选；远端候选会在本地提交前重新认证。
func (host *syncTargetHost) applyRecovery(ctx context.Context, passphrase []byte, done func(error)) {
	if done == nil || host == nil || host.closed {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		if ctx == nil {
			done(githubaccount.ErrInvalidRequest)
		} else {
			done(ctx.Err())
		}
		return
	}
	state := host.state.GetUntracked()
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if !state.Enabled {
		done(syncflow.ErrDisabled)
		return
	}
	if !state.Configured || !state.CredentialReady || !state.RecoveryRequired || state.Unavailable || host.recoveryRevision == "" ||
		state.RecoveryObserved != settingsview.SyncRecoveryRemoteCandidate || host.profile == nil {
		done(syncflow.ErrRecoveryRequired)
		return
	}
	if host.applyPreferences == nil || host.installer == nil {
		done(settingsview.ErrPreferenceStore)
		return
	}
	operation, cancel := context.WithTimeout(ctx, syncPreviewTimeout)
	job := &syncPreviewJob{
		ctx: operation, cancel: cancel, passphrase: bytes.Clone(passphrase), recoveryDone: done,
	}
	guard, err := settingsview.BeginPreferenceGuard(operation, host.owner)
	if err != nil {
		cancel()
		job.clearPassphrase()
		done(err)
		return
	}
	lease, err := host.installer.AcquireSnapshot()
	if err != nil {
		guard.Close()
		cancel()
		job.clearPassphrase()
		done(err)
		return
	}
	job.guard, job.lease = guard, lease
	job.records = lease.Records()
	job.applied.JournalRevision = host.recoveryRevision
	host.recoveryRevision = ""
	host.recoveryJob = job
	host.busy = true
	state.Busy, state.PreviewBusy = true, true
	host.state.Set(state)
	stop := context.AfterFunc(host.ctx, cancel)
	job.running.Add(1)
	host.workers.Go(func() {
		defer job.running.Done()
		defer stop()
		host.prepareRecoveryCandidate(job)
	})
}

func (host *syncTargetHost) prepareRecoveryCandidate(job *syncPreviewJob) {
	job.mu.Lock()
	ctx, passphrase := job.ctx, job.passphrase
	job.mu.Unlock()
	codec, err := settingsview.NewSyncConfigurationCodec()
	var connection *syncprofile.Connection
	if err == nil {
		connection, err = host.profile.Connect(ctx, syncprofile.ConnectOptions{
			Enabled: true, Credentials: host.credentials, Codec: codec, HTTPClient: host.httpClient,
		})
	}
	var report syncflow.RecoveryReport
	if err == nil {
		report, err = connection.InspectRecovery(ctx, passphrase)
	}
	if err == nil {
		err = host.preflightRecovery(job, codec, report)
	}
	clearSyncSnapshot(report.Before)
	clearSyncSnapshot(report.Candidate)
	clearSyncSnapshot(report.Remote)
	if err != nil {
		host.owner.Post(func() { host.finishRecovery(job, err) })
		return
	}
	job.connection = connection
	host.owner.Post(func() { host.applyRecoveryPreferences(job) })
}

// 在应用偏好之前核对整份恢复现场。仅接受提交前原值或已经落盘的候选，保留后续本机编辑。
func (host *syncTargetHost) preflightRecovery(job *syncPreviewJob, codec *settingsview.SyncConfigurationCodec, report syncflow.RecoveryReport) error {
	if report.JournalRevision != job.applied.JournalRevision {
		return syncflow.ErrRecoveryStateChanged
	}
	if report.RemoteState != syncflow.RecoveryRemoteCandidate {
		job.recoveryObserved = syncRecoveryObservation(report.RemoteState)
		return syncflow.ErrRecoveryStateChanged
	}
	if err := host.ensureCustomDataStore(job.ctx); err != nil {
		return err
	}
	local, err := host.customDataStore.VerifiedSnapshot(job.ctx)
	if err != nil {
		return err
	}
	defer clearSyncData(&local.Records)
	if report.DataRevision != "" && local.Revision == "" {
		return syncflow.ErrRecoveryStateChanged
	}
	job.customRevision = local.Revision
	candidate, err := job.prepareCommit(codec, host.profile.ID(), report.Candidate)
	if err != nil {
		return err
	}
	job.recoveryValues, job.recoveryPlugins, job.customData = candidate.values, candidate.plugins, candidate.data
	if !syncdata.Equal(local.Records, candidate.data) {
		before, err := codec.CustomData(report.Before)
		if err != nil {
			return err
		}
		defer clearSyncData(&before)
		if !syncdata.Equal(local.Records, before) {
			return syncflow.ErrRecoveryStateChanged
		}
	}
	job.recoveryBeforeValues, err = codec.Values(report.Before)
	if err != nil {
		return err
	}
	job.recoverySnapshot = report.Candidate.Clone()
	return host.profile.Check(job.ctx)
}

func (host *syncTargetHost) applyRecoveryPreferences(job *syncPreviewJob) {
	if host.closed || host.recoveryJob != job {
		return
	}
	if err := job.ctx.Err(); err != nil {
		host.finishRecovery(job, err)
		return
	}
	state, err := job.guard.State()
	if err != nil {
		host.finishRecovery(job, err)
		return
	}
	if !maps.Equal(state.Values, job.recoveryBeforeValues) && !maps.Equal(state.Values, job.recoveryValues) {
		host.finishRecovery(job, syncflow.ErrRecoveryStateChanged)
		return
	}
	values := maps.Clone(job.recoveryValues)
	applyContext, cancel := context.WithTimeout(job.ctx, syncPreviewTimeout)
	host.applyPreferences(applyContext, settingsview.PreferenceChange{
		Revision: state.Revision, Values: values, Guard: job.guard,
	}, func(applyErr error) {
		cancel()
		if host.closed || host.recoveryJob != job {
			return
		}
		if applyErr != nil {
			host.finishRecovery(job, applyErr)
			return
		}
		job.running.Add(1)
		host.workers.Go(func() {
			defer job.running.Done()
			if err := host.commitRecoveryCandidate(job); err != nil {
				host.owner.Post(func() { host.finishRecovery(job, err) })
				return
			}
			host.owner.Post(func() { host.finishRecovery(job, nil) })
		})
	})
}

func (host *syncTargetHost) commitRecoveryCandidate(job *syncPreviewJob) error {
	job.mu.Lock()
	ctx, passphrase, plugins := job.ctx, job.passphrase, slices.Clone(job.recoveryPlugins)
	expectedRevision := job.applied.JournalRevision
	data, snapshot := cloneSyncData(job.customData), job.recoverySnapshot.Clone()
	job.mu.Unlock()
	defer clearSyncData(&data)
	defer clearSyncSnapshot(snapshot)
	local, err := host.customDataStore.VerifiedSnapshot(ctx)
	if err != nil {
		return err
	}
	defer clearSyncData(&local.Records)
	dataAlreadyApplied := syncdata.Equal(local.Records, data)
	if local.Revision != job.customRevision {
		return syncflow.ErrRecoveryStateChanged
	}
	if err := host.applyPluginIntent(ctx, job, plugins); err != nil {
		return err
	}
	if !dataAlreadyApplied {
		if _, err := host.customDataStore.Replace(ctx, local.Revision, data); err != nil {
			return err
		}
	}
	currentData, err := host.customDataStore.VerifiedSnapshot(ctx)
	if err != nil {
		return err
	}
	defer clearSyncData(&currentData.Records)
	if !syncdata.Equal(currentData.Records, data) {
		return syncflow.ErrRecoveryStateChanged
	}
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err != nil {
		return err
	}
	var records []catalog.Record
	if job.lease != nil {
		records = job.lease.CurrentRecords()
	}
	checkpoint, err := codec.InventoryCheckpointWithDataRevision(snapshot, records, currentData.Revision)
	if err != nil {
		return err
	}
	encoded, err := syncinventory.EncodeCheckpoint(checkpoint)
	if err != nil {
		return err
	}
	defer clear(encoded)
	confirmedRevision, err := job.connection.ConfirmRecovery(ctx, passphrase, expectedRevision)
	if err != nil {
		return err
	}
	_, err = job.connection.CompleteApplied(ctx, passphrase, confirmedRevision, encoded)
	return err
}

func (host *syncTargetHost) finishRecovery(job *syncPreviewJob, err error) {
	if host.closed || host.recoveryJob != job {
		host.releasePreviewResources(job)
		return
	}
	host.releasePreviewResources(job)
	host.recoveryJob = nil
	if host.customDataRepo != nil {
		host.publishCustomData(nil)
	}
	host.busy = false
	state := host.state.GetUntracked()
	state.Busy, state.PreviewBusy = false, false
	if err == nil {
		state.RecoveryRequired = false
		state.RecoveryObserved = settingsview.SyncRecoveryUninspected
		state.Problem = ""
	} else {
		state.RecoveryRequired = true
		job.mu.Lock()
		state.RecoveryObserved = job.recoveryObserved
		job.mu.Unlock()
		state.Problem = settingsview.SyncTargetError(err)
	}
	host.state.Set(state)
	if job.recoveryDone != nil {
		job.recoveryDone(err)
	}
}

func cloneSyncData(data syncdata.Records) syncdata.Records {
	return syncdata.Records{
		Commands: slices.Clone(data.Commands), Aliases: slices.Clone(data.Aliases), Secrets: slices.Clone(data.Secrets),
	}
}

func clearSyncData(data *syncdata.Records) {
	if data == nil {
		return
	}
	for index := range data.Commands {
		data.Commands[index] = syncdata.Command{}
	}
	for index := range data.Aliases {
		data.Aliases[index] = syncdata.Alias{}
	}
	for index := range data.Secrets {
		data.Secrets[index] = syncdata.Secret{}
	}
	*data = syncdata.Records{}
}

func syncRecoveryObservation(state syncflow.RecoveryRemoteState) settingsview.SyncRecoveryObservation {
	switch state {
	case syncflow.RecoveryRemoteMissing:
		return settingsview.SyncRecoveryRemoteMissing
	case syncflow.RecoveryRemoteDifferent:
		return settingsview.SyncRecoveryRemoteDifferent
	case syncflow.RecoveryRemoteCandidate:
		return settingsview.SyncRecoveryRemoteCandidate
	default:
		return settingsview.SyncRecoveryUninspected
	}
}

func clearSyncSnapshot(snapshot syncmerge.Snapshot) {
	for _, record := range snapshot {
		for _, value := range record.Fields {
			clear(value)
		}
		clear(record.Fields)
	}
	clear(snapshot)
}

func (host *syncTargetHost) applyCommitted(job *syncPreviewJob, committed syncCommitResult, done func(error)) {
	job.mu.Lock()
	operation := job.operation
	guard := job.guard
	job.mu.Unlock()
	if host.closed || host.previewJob != job || job.ctx.Err() != nil || operation == nil || operation.Err() != nil || guard == nil {
		host.finishCommit(job, committed, context.Canceled, done)
		return
	}
	guardState, err := guard.State()
	if err != nil {
		host.finishCommit(job, committed, err, done)
		return
	}
	applyContext, cancel := context.WithTimeout(operation, syncPreviewTimeout)
	host.applyPreferences(applyContext, settingsview.PreferenceChange{
		Revision: guardState.Revision, Values: committed.values, Guard: guard,
	}, func(applyErr error) {
		cancel()
		job.mu.Lock()
		operationErr := error(nil)
		if job.operation != nil {
			operationErr = job.operation.Err()
		}
		job.mu.Unlock()
		if host.closed || host.previewJob != job || job.ctx.Err() != nil || operationErr != nil {
			host.finishCommit(job, committed, context.Canceled, done)
			return
		}
		if applyErr != nil {
			host.finishCommit(job, committed, applyErr, done)
			return
		}
		job.running.Add(1)
		host.workers.Go(func() {
			defer job.running.Done()
			job.mu.Lock()
			checkpointPassphrase := bytes.Clone(job.passphrase)
			operation := job.operation
			job.mu.Unlock()
			defer clear(checkpointPassphrase)
			applyErr := host.applyPluginIntent(operation, job, committed.plugins)
			if applyErr == nil && committed.hasData {
				job.mu.Lock()
				expectedDataRevision := job.customRevision
				job.mu.Unlock()
				applyErr = host.applyCustomData(operation, expectedDataRevision, committed.data)
			}
			if applyErr == nil {
				checkpoint, checkpointErr := settingsview.NewSyncConfigurationCodec()
				if checkpointErr == nil {
					var records []catalog.Record
					if job.lease != nil {
						records = job.lease.CurrentRecords()
					}
					var dataRevision string
					if host.customDataStore == nil {
						checkpointErr = syncdata.ErrStore
					} else {
						var dataState syncdata.StoreState
						dataState, checkpointErr = host.customDataStore.VerifiedSnapshot(operation)
						dataRevision = dataState.Revision
						clearSyncData(&dataState.Records)
					}
					if checkpointErr == nil {
						var localCheckpoint *syncinventory.Checkpoint
						localCheckpoint, checkpointErr = checkpoint.InventoryCheckpointWithDataRevision(committed.result.Snapshot, records, dataRevision)
						if checkpointErr == nil {
							data, encodeErr := syncinventory.EncodeCheckpoint(localCheckpoint)
							if encodeErr != nil {
								checkpointErr = encodeErr
							} else {
								_, checkpointErr = job.connection.CompleteApplied(operation, checkpointPassphrase, committed.result.RecoveryRevision, data)
								clear(data)
							}
						}
					}
				}
				applyErr = checkpointErr
			}
			if applyErr != nil {
				host.finishCommit(job, committed, applyErr, done)
				return
			}
			host.finishCommit(job, committed, nil, done)
		})
	})
}

func (host *syncTargetHost) applyPluginIntent(ctx context.Context, job *syncPreviewJob, plugins []syncinventory.Plugin) error {
	if job == nil || job.lease == nil {
		return installflow.ErrUnavailable
	}
	current := job.lease.CurrentRecords()
	desired, err := validateSyncPluginIntent(current, plugins)
	if err != nil {
		return err
	}
	for _, record := range current {
		enabled := desired[record.Manifest.ID]
		if enabled == record.Enabled {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := job.lease.SetEnabledAndWait(ctx, record, enabled); err != nil {
			return err
		}
	}
	return nil
}

// applyCustomData 只提交已经通过远端合并和冲突选择的数据，并以预览时的
// 本机 revision 做 CAS；期间本机数据有变化就停止提交，交给恢复流程核对。
func (host *syncTargetHost) applyCustomData(ctx context.Context, expected string, records syncdata.Records) error {
	if host.customDataStore == nil {
		return syncdata.ErrStore
	}
	_, err := host.customDataStore.Replace(ctx, expected, records)
	return err
}

// 远端独有的插件只保留在同步清单中。本机插件必须精确匹配版本，避免隐式卸载或替换。
func validateSyncPluginIntent(current []catalog.Record, plugins []syncinventory.Plugin) (map[string]bool, error) {
	byID := make(map[string]syncinventory.Plugin, len(plugins))
	for _, plugin := range plugins {
		byID[plugin.ID] = plugin
	}
	desired := make(map[string]bool, len(current))
	for _, record := range current {
		plugin, ok := byID[record.Manifest.ID]
		if !ok || plugin.Version != record.Manifest.Version {
			return nil, settingsview.ErrSyncPluginApply
		}
		desired[plugin.ID] = plugin.Enabled
	}
	return desired, nil
}

func (host *syncTargetHost) finishCommit(job *syncPreviewJob, committed syncCommitResult, err error, done func(error)) {
	clearSyncData(&committed.data)
	clearSyncSnapshot(committed.result.Snapshot)
	if err != nil && committed.result.RemoteVersion != "" {
		err = errors.Join(syncflow.ErrRecoveryRequired, err)
	}
	host.owner.Post(func() {
		if host.closed || host.previewJob != job {
			host.releasePreviewResources(job)
			return
		}
		host.releasePreviewResources(job)
		host.previewJob = nil
		if host.customDataRepo != nil {
			host.publishCustomData(nil)
		}
		host.busy = false
		state := host.state.GetUntracked()
		state.Busy, state.PreviewBusy, state.PreviewReady = false, false, false
		state.PreviewConflicts, state.PreviewGeneration = nil, ""
		if err != nil {
			state.Problem = settingsview.SyncTargetError(err)
			state.RecoveryRequired = errors.Is(err, syncflow.ErrRecoveryRequired) || errors.Is(err, syncflow.ErrCommitUncertain)
		} else {
			state.Problem = ""
			state.RecoveryRequired = false
		}
		host.state.Set(state)
		if done != nil {
			done(err)
		}
	})
}

func (host *syncTargetHost) finishPreview(job *syncPreviewJob, err error, previews ...syncflow.Preview) {
	job.mu.Lock()
	if err != nil && job.plan != nil {
		_ = job.plan.Discard()
		job.plan = nil
	}
	job.mu.Unlock()
	host.owner.Post(func() {
		if host.closed || host.previewJob != job {
			host.releasePreviewResources(job)
			return
		}
		if err == nil && len(previews) > 0 && job.operation.Err() == nil {
			host.awaitPreviewChoice(job)
			current := host.state.GetUntracked()
			current.Busy, current.PreviewBusy, current.PreviewReady = false, false, true
			changes := job.previewChanges
			changes.Items = syncPreviewConflicts(previews[0])
			current.PreviewConflicts = &changes
			current.PreviewGeneration = previews[0].Generation
			host.busy = false
			host.state.Set(current)
			if job.done != nil {
				job.done(nil)
			}
			return
		}
		if err == nil {
			err = job.operation.Err()
		}
		host.releasePreviewResources(job)
		host.previewJob = nil
		host.busy = false
		if errors.Is(err, syncdata.ErrStoreUncertain) {
			host.publishCustomData(err)
		}
		current := host.state.GetUntracked()
		current.Busy, current.PreviewBusy, current.PreviewReady = false, false, false
		current.PreviewConflicts, current.PreviewGeneration = nil, ""
		if err != nil {
			current.Problem = settingsview.SyncTargetError(err)
			current.RecoveryRequired = errors.Is(err, syncflow.ErrRecoveryRequired) || errors.Is(err, syncflow.ErrCommitUncertain)
		}
		host.state.Set(current)
		if job.done != nil {
			job.done(err)
		}
	})
}

func (host *syncTargetHost) releasePreviewResources(job *syncPreviewJob) {
	if job == nil {
		return
	}
	if job.stopExpiry != nil {
		job.stopExpiry()
		job.stopExpiry = nil
	}
	job.cancel()
	job.mu.Lock()
	if job.operationCancel != nil {
		job.operationCancel()
	}
	job.mu.Unlock()
	job.running.Wait()
	job.mu.Lock()
	plan, guard, lease, checkpoint := job.plan, job.guard, job.lease, job.applied.Checkpoint
	job.plan, job.guard, job.lease = nil, nil, nil
	job.applied.Checkpoint = nil
	job.operation = nil
	job.operationCancel = nil
	customData, snapshot := job.customData, job.recoverySnapshot
	job.customData, job.recoverySnapshot = syncdata.Records{}, nil
	clear(job.recoveryBeforeValues)
	clear(job.recoveryValues)
	clear(job.recoveryPlugins)
	job.recoveryValues, job.recoveryPlugins = nil, nil
	job.mu.Unlock()
	if plan != nil {
		_ = plan.Discard()
	}
	if guard != nil {
		guard.Close()
	}
	if lease != nil {
		lease.Close()
	}
	clear(checkpoint)
	clearSyncData(&customData)
	clearSyncSnapshot(snapshot)
	job.clearPassphrase()
}

func (job *syncPreviewJob) clearPassphrase() {
	if job == nil {
		return
	}
	job.mu.Lock()
	clear(job.passphrase)
	job.passphrase = nil
	job.mu.Unlock()
}

func syncPreviewConflicts(preview syncflow.Preview) []settingsview.SyncPreviewConflict {
	conflicts := make([]settingsview.SyncPreviewConflict, len(preview.Conflicts))
	for index, conflict := range preview.Conflicts {
		conflicts[index] = settingsview.NewSyncPreviewConflict(conflict)
	}
	return conflicts
}

func syncPreviewResolutions(conflicts *settingsview.SyncPreviewConflicts) (map[syncmerge.ConflictKey]syncmerge.ResolutionChoice, error) {
	if conflicts == nil || conflicts.Checking {
		return nil, syncflow.ErrUnresolved
	}
	resolutions := make(map[syncmerge.ConflictKey]syncmerge.ResolutionChoice, len(conflicts.Items))
	for _, conflict := range conflicts.Items {
		var resolution syncmerge.ResolutionChoice
		switch conflict.Choice {
		case settingsview.SyncPreviewChoiceBase:
			resolution = syncmerge.ChoiceBase
		case settingsview.SyncPreviewChoiceLocal:
			resolution = syncmerge.ChoiceLocal
		case settingsview.SyncPreviewChoiceRemote:
			resolution = syncmerge.ChoiceRemote
		default:
			return nil, syncflow.ErrUnresolved
		}
		resolutions[syncmerge.ConflictKey{RecordID: conflict.RecordID, Field: conflict.Field, Record: conflict.Record}] = resolution
	}
	return resolutions, nil
}

// 自动合并与冲突改选使用同一份本机快照，提交时仍会核对租约内的安装清单。
func (job *syncPreviewJob) previewLocalChanges(candidate syncmerge.Snapshot) (settingsview.SyncPreviewConflicts, error) {
	codec, err := settingsview.NewSyncConfigurationCodec()
	if err != nil {
		return settingsview.SyncPreviewConflicts{}, err
	}
	localChanges, plugins, err := codec.Preview(job.preferences, job.customData, candidate)
	if err != nil {
		return settingsview.SyncPreviewConflicts{}, err
	}
	installed := make(map[string]catalog.Record, len(job.records))
	for _, record := range job.records {
		installed[record.Manifest.ID] = record
	}
	var changes []settingsview.SyncPluginChange
	for _, plugin := range plugins {
		local := installed[plugin.ID]
		delete(installed, plugin.ID)
		if local.Manifest.Version != plugin.Version || local.Enabled != plugin.Enabled {
			changes = append(changes, settingsview.SyncPluginChange{
				ID: plugin.ID, LocalVersion: local.Manifest.Version, CandidateVersion: plugin.Version, Enabled: plugin.Enabled,
			})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(installed)) {
		changes = append(changes, settingsview.SyncPluginChange{ID: id, LocalVersion: installed[id].Manifest.Version})
	}
	return settingsview.SyncPreviewConflicts{LocalChanges: localChanges, PluginChanges: changes}, nil
}

func (host *syncTargetHost) load(ctx context.Context) (settingsview.SyncTargetState, error) {
	directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
	if err != nil {
		return settingsview.SyncTargetState{Unavailable: true}, err
	}
	profile, err := syncprofile.OpenSelected(host.ctx, directory)
	if errors.Is(err, syncprofile.ErrNotConfigured) {
		return settingsview.SyncTargetState{}, nil
	}
	if err != nil {
		return settingsview.SyncTargetState{Unavailable: true}, err
	}
	host.profile = profile
	return host.selectedTargetState(ctx)
}

func (host *syncTargetHost) selectedTargetState(ctx context.Context) (settingsview.SyncTargetState, error) {
	profile := host.profile
	state := settingsview.SyncTargetState{Target: profile.Target(), Configured: true}
	targets, err := profile.Targets(ctx)
	if err != nil {
		state.Unavailable = true
		return state, err
	}
	state.Saved = &settingsview.SyncTargetList{Items: targets}
	state.Enabled, err = profile.Enabled(ctx)
	if err != nil {
		state.Unavailable = true
		return state, err
	}
	state.RecoveryRequired, err = profile.HasPendingRecovery(ctx)
	if err != nil {
		state.Unavailable = !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
		return state, err
	}
	secret, err := host.credentials.Get(profile.ID())
	defer clear(secret)
	state.CredentialReady = err == nil && validAccessSecret(secret)
	if errors.Is(err, synccredential.ErrNotFound) {
		if state.RecoveryRequired {
			state.Problem = settingsview.SyncTargetError(syncflow.ErrRecoveryRequired)
		}
		return state, nil
	}
	if !state.CredentialReady {
		return state, syncprofile.ErrCredential
	}
	if state.RecoveryRequired {
		state.Problem = settingsview.SyncTargetError(syncflow.ErrRecoveryRequired)
	}
	return state, nil
}

func (host *syncTargetHost) setSyncEnabled(ctx context.Context, enabled bool, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	state := host.state.GetUntracked()
	if !state.Configured || state.Unavailable || host.profile == nil || ctx == nil {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		writeErr := host.profile.SetEnabled(operation, enabled)
		// 文件替换后可能晚到取消，始终以应用生命周期读回实际状态。
		actual, err := host.profile.Enabled(host.ctx)
		state.Enabled, state.Problem = actual, ""
		if err != nil {
			state.Unavailable = true
			return state, err
		}
		if writeErr == nil && actual != enabled {
			writeErr = syncprofile.ErrChanged
		}
		return state, writeErr
	}, done)
}

// 切换已有目标只读回该身份的凭据。新增目标的凭据必须等独立身份持久化后才可写入。
func (host *syncTargetHost) switchTarget(ctx context.Context, target syncprofile.Target, secret []byte, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil || host.recoveryJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	previous := host.state.GetUntracked()
	if previous.Unavailable || !previous.Configured || previous.Saved == nil || host.profile == nil {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	if previous.RecoveryRequired {
		done(syncflow.ErrRecoveryRequired)
		return
	}
	if ctx == nil || target.Validate() != nil {
		done(syncprofile.ErrInvalidTarget)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	saved := slices.Contains(previous.Saved.Items, target)
	if target == previous.Target || saved && len(secret) != 0 {
		done(syncprofile.ErrExists)
		return
	}
	if !saved && !validAccessSecret(secret) {
		done(synccredential.ErrInvalidInput)
		return
	}
	value := bytes.Clone(secret)
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		defer clear(value)
		current := host.profile
		next, err := current.Switch(operation, target)
		if err != nil {
			if current.Check(host.ctx) != nil {
				previous.Unavailable = true
			}
			if errors.Is(err, syncflow.ErrRecoveryRequired) {
				previous.RecoveryRequired = true
			}
			return previous, err
		}
		host.profile = next
		closeErr := current.Close()
		// 选择已落盘，即使页面此刻离开也应发布实际目标，不能继续展示旧账号。
		state, err := host.selectedTargetState(host.ctx)
		if err != nil || closeErr != nil {
			return state, errors.Join(err, closeErr)
		}
		if saved {
			return state, nil
		}
		if state.CredentialReady || state.RecoveryRequired {
			return state, syncprofile.ErrExists
		}
		return host.save(operation, target, value, state)
	}, done)
}

// configure 同步复制输入，调用方可在返回后清理原始字节；完成回调只在应用图线程交付。
func (host *syncTargetHost) configure(ctx context.Context, target syncprofile.Target, secret []byte, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	if err := target.Validate(); err != nil {
		done(err)
		return
	}
	if !validAccessSecret(secret) {
		done(synccredential.ErrInvalidInput)
		return
	}
	previous := host.state.GetUntracked()
	if previous.Unavailable {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	copy := bytes.Clone(secret)
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		defer clear(copy)
		return host.save(operation, target, copy, previous)
	}, done)
}

func (host *syncTargetHost) save(
	ctx context.Context,
	target syncprofile.Target,
	secret []byte,
	previous settingsview.SyncTargetState,
) (settingsview.SyncTargetState, error) {
	if err := ctx.Err(); err != nil {
		return previous, err
	}
	if host.profile == nil {
		directory, err := syncprofile.EnsureDirectory(ctx, host.dataDir, "sync")
		if err != nil {
			previous.Unavailable = true
			return previous, err
		}
		if err := ctx.Err(); err != nil {
			return previous, err
		}
		// profile 的所有权来自应用根，不能绑定到单次保存任务或短命页面。
		profile, err := syncprofile.OpenSelected(host.ctx, directory)
		if errors.Is(err, syncprofile.ErrNotConfigured) {
			profile, err = syncprofile.CreateSelected(host.ctx, directory, target)
		}
		if err != nil {
			previous.Unavailable = true
			return previous, err
		}
		host.profile = profile
		previous.Saved = &settingsview.SyncTargetList{Items: []syncprofile.Target{profile.Target()}}
	}
	state := settingsview.SyncTargetState{
		Target: host.profile.Target(), Saved: previous.Saved, Configured: true, CredentialReady: previous.CredentialReady,
		Enabled: previous.Enabled, RecoveryRequired: previous.RecoveryRequired,
	}
	if err := host.profile.Check(ctx); err != nil {
		state.Unavailable = !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
		return state, err
	}
	if state.Target != target {
		return state, syncprofile.ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return state, err
	}
	if err := host.ctx.Err(); err != nil {
		return state, err
	}
	writeErr := host.credentials.Set(host.profile.ID(), secret)
	// 系统调用不可中断；写入后即使取消也核对实际结果，不把成功报告成未保存。
	saved, readErr := host.credentials.Get(host.profile.ID())
	defer clear(saved)
	state.CredentialReady = readErr == nil && validAccessSecret(saved)
	if writeErr != nil || !state.CredentialReady || !bytes.Equal(saved, secret) {
		return state, syncprofile.ErrCredential
	}
	return state, nil
}

// removeCredential 复查固定身份后只删除该 ID；即使系统调用报错也读回实际状态。
func (host *syncTargetHost) removeCredential(ctx context.Context, done func(error)) {
	if done == nil || host.closed {
		return
	}
	if host.busy || host.previewJob != nil {
		done(settingsview.ErrPreferenceBusy)
		return
	}
	if err := ctx.Err(); err != nil {
		done(err)
		return
	}
	previous := host.state.GetUntracked()
	if previous.Unavailable {
		done(syncprofile.ErrInvalidProfile)
		return
	}
	if !previous.Configured {
		done(syncprofile.ErrNotConfigured)
		return
	}
	host.run(ctx, func(operation context.Context) (settingsview.SyncTargetState, error) {
		state := previous
		state.Problem = ""
		if host.profile == nil {
			state.Unavailable = true
			return state, syncprofile.ErrInvalidProfile
		}
		if err := host.profile.Check(operation); err != nil {
			state.Unavailable = !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
			return state, err
		}
		if err := operation.Err(); err != nil {
			return state, err
		}
		if err := host.ctx.Err(); err != nil {
			return state, err
		}
		deleteErr := host.credentials.Delete(host.profile.ID())
		secret, readErr := host.credentials.Get(host.profile.ID())
		defer clear(secret)
		state.CredentialReady = readErr == nil && validAccessSecret(secret)
		if deleteErr != nil || !errors.Is(readErr, synccredential.ErrNotFound) {
			return state, syncprofile.ErrCredential
		}
		return state, nil
	}, done)
}

func (host *syncTargetHost) run(
	ctx context.Context,
	work func(context.Context) (settingsview.SyncTargetState, error),
	done func(error),
) {
	// 加载或更改凭据后，旧账号下的只读核对结果不能用于恢复。
	host.recoveryRevision = ""
	host.recoveryDiscard = syncflow.RecoveryDiscard{}
	host.busy = true
	state := host.state.GetUntracked()
	state.Busy = true
	state.RecoveryObserved = settingsview.SyncRecoveryUninspected
	state.CanDiscardRecovery = false
	host.state.Set(state)
	operation, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(host.ctx, cancel)
	host.workers.Go(func() {
		defer cancel()
		defer stop()
		state, err := work(operation)
		state.Busy = false
		state.RecoveryObserved = settingsview.SyncRecoveryUninspected
		state.CanDiscardRecovery = false
		if err != nil {
			state.Problem = settingsview.SyncTargetError(err)
		}
		host.owner.Post(func() {
			if host.closed {
				return
			}
			host.busy = false
			host.state.Set(state)
			if done != nil {
				done(err)
			}
		})
	})
}

// Close 只由图线程调用，不等待任何 UI 回调，也不删除已有凭据或恢复证据。
func (host *syncTargetHost) Close() {
	if host == nil || host.closed {
		return
	}
	host.closed = true
	if host.githubCancel != nil {
		host.githubCancel()
		host.githubCancel = nil
	}
	host.githubGeneration++
	host.clearGitHubToken()
	host.cancel()
	if host.previewJob != nil {
		host.previewJob.cancel()
		host.previewJob.mu.Lock()
		if host.previewJob.operationCancel != nil {
			host.previewJob.operationCancel()
		}
		host.previewJob.mu.Unlock()
	}
	if host.recoveryJob != nil {
		host.recoveryJob.cancel()
		host.recoveryJob.mu.Lock()
		if host.recoveryJob.operationCancel != nil {
			host.recoveryJob.operationCancel()
		}
		host.recoveryJob.mu.Unlock()
	}
	host.workers.Wait()
	if host.previewJob != nil {
		host.releasePreviewResources(host.previewJob)
		host.previewJob = nil
	}
	if host.recoveryJob != nil {
		host.releasePreviewResources(host.recoveryJob)
		host.recoveryJob = nil
	}
	if host.profile != nil {
		_ = host.profile.Close()
		host.profile = nil
	}
	if host.customDataStore != nil {
		_ = host.customDataStore.Close()
		host.customDataStore = nil
	}
}

func validAccessSecret(secret []byte) bool {
	return len(secret) > 0 && len(secret) <= synccredential.MaxSecretBytes && utf8.Valid(secret)
}
