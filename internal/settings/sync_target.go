package settings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncprofile"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

var ErrSyncPluginApply = errors.New("settings: synchronized plugin intent cannot be applied locally")

func syncTargetPage(scope *core.Scope, options SyncTargetOptions, colors settingsTheme) core.Node {
	pageContext := scope.Context()
	if options.CancelPreview != nil {
		scope.Cleanup(options.CancelPreview)
	}
	kind := core.NewSignal(scope, syncprofile.WebDAV)
	endpoint := core.NewSignal(scope, "")
	apiEndpoint := core.NewSignal(scope, "https://api.github.com")
	githubClientID := core.NewSignal(scope, "")
	githubClientStatus := core.NewSignal(scope, "")
	username := core.NewSignal(scope, "")
	owner := core.NewSignal(scope, "")
	repository := core.NewSignal(scope, "")
	path := core.NewSignal(scope, "nspark-sync.json")
	repositoryName := core.NewSignal(scope, "nspark-sync")
	repositoryDescription := core.NewSignal(scope, "Encrypted NSpark sync data")
	selectedRepository := core.NewSignal(scope, "")
	secret := core.NewSignal(scope, "")
	passphrase := core.NewSignal(scope, "")
	recoveryRemote := core.NewSignal(scope, "")
	rotateOpen := core.NewSignal(scope, false)
	status := core.NewSignal(scope, "")
	failed := core.NewSignal(scope, false)
	deleteOpen := core.NewSignal(scope, false)
	discardOpen := core.NewSignal(scope, false)
	adding := core.NewSignal(scope, false)
	state := SyncTargetState{}
	scope.Cleanup(func() { passphrase.Set("") })
	githubStateFunc := func() GitHubAccountState {
		if options.GitHub.State == nil {
			return GitHubAccountState{}
		}
		return options.GitHub.State()
	}
	if options.GitHub.Cancel != nil {
		scope.Cleanup(options.GitHub.Cancel)
	}
	if options.State != nil {
		state = core.Untracked(scope, options.State)
		if state.Configured {
			kind.Set(state.Target.Kind)
			if state.Target.Kind == syncprofile.GitHub {
				apiEndpoint.Set(state.Target.Endpoint)
			} else {
				endpoint.Set(state.Target.Endpoint)
			}
			username.Set(state.Target.Username)
			owner.Set(state.Target.Owner)
			repository.Set(state.Target.Repository)
			path.Set(state.Target.Path)
		}
	}
	stateFunc := func() SyncTargetState {
		if options.State != nil {
			return options.State()
		}
		return SyncTargetState{}
	}
	// 仅目标结构改变才重建表单；忙碌和错误消息更新不能夺走原生输入焦点。
	targetState := core.NewMemoFunc(scope, func() SyncTargetState {
		current := stateFunc()
		return SyncTargetState{Target: current.Target, Saved: current.Saved, Configured: current.Configured, Unavailable: current.Unavailable}
	}, func(left, right SyncTargetState) bool {
		savedEqual := left.Saved == nil && right.Saved == nil
		if left.Saved != nil && right.Saved != nil {
			savedEqual = slices.Equal(left.Saved.Items, right.Saved.Items)
		}
		return left.Target == right.Target && left.Configured == right.Configured && left.Unavailable == right.Unavailable && savedEqual
	})
	configured := func() bool { return stateFunc().Configured && !adding.Get() }
	disabled := func() bool {
		current := stateFunc()
		configureUnavailable := options.Configure == nil && options.ConfigureGitHub == nil
		return options.State == nil || configureUnavailable || current.Busy || current.PreviewBusy || current.PreviewReady || current.Unavailable ||
			adding.Get() && current.RecoveryRequired
	}
	switchDisabled := func() bool { return disabled() || stateFunc().RecoveryRequired }
	deleteDisabled := func() bool {
		current := stateFunc()
		return options.RemoveCredential == nil || !current.Configured || current.Busy || current.PreviewBusy || current.PreviewReady || current.Unavailable
	}
	labelStyle := core.Style{Color: colors.text, FontSize: 13}
	inputStyle := core.Style{
		Height: core.Pt(34), Padding: core.Symmetric(0, 10), Background: colors.control,
		BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6, Color: colors.text,
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
	}
	input := func(id, label, placeholder string, value func() string, change func(string), masked bool) core.Node {
		return core.View{Style: core.Style{Direction: core.Column, Gap: 4}, Children: []core.Node{
			core.Text{Content: label, Style: labelStyle}, core.Input{
				TestID: id, Label: label, Placeholder: placeholder, Value: value, OnChange: change,
				Masked: masked, MaxLength: 4096, Disabled: func() bool { return disabled() || configured() },
				Style: inputStyle,
			}}}
	}
	targetItems := func() []base.SelectItem {
		return []base.SelectItem{{Value: syncprofile.WebDAV, Title: "WebDAV"}, {Value: syncprofile.GitHub, Title: "GitHub 仓库"}}
	}
	targetSelect := settingsSelect(colors)
	targetSelect.TestID = "app-settings-sync-target-kind"
	targetSelect.Label = "同步目标类型"
	targetSelect.Items = targetItems
	targetSelect.Value = func() *string { value := kind.Get(); return &value }
	targetSelect.Disabled = func() bool { return disabled() || configured() }
	targetSelect.OnChange = func(next *string) {
		if next == nil || *next != syncprofile.WebDAV && *next != syncprofile.GitHub {
			return
		}
		if kind.GetUntracked() == syncprofile.GitHub && *next != syncprofile.GitHub && options.GitHub.Cancel != nil {
			options.GitHub.Cancel()
			selectedRepository.Set("")
		}
		kind.Set(*next)
		secret.Set("")
	}
	targetSelect.Trigger = settingsSelectTrigger(colors, "app-settings-sync-target-kind-value", func() string {
		if kind.Get() == syncprofile.GitHub {
			return "GitHub 仓库"
		}
		return "WebDAV"
	})
	reauthenticateGitHub := func(target syncprofile.Target) {
		if target.Kind != syncprofile.GitHub || options.GitHub.Login == nil || options.ConfigureGitHub == nil {
			return
		}
		account := githubStateFunc()
		if account.Busy {
			return
		}
		failed.Set(false)
		status.Set("正在重新登录 GitHub…")
		options.GitHub.Login(pageContext, func(err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				failed.Set(true)
				status.Set("GitHub 登录未完成；可以重试或取消")
				return
			}
			status.Set("GitHub 登录成功，正在更新本机访问凭据…")
			options.ConfigureGitHub(pageContext, target, func(configureErr error) {
				if scope.Disposed() {
					return
				}
				failed.Set(configureErr != nil)
				if configureErr != nil {
					status.Set("GitHub 访问令牌更新失败，请检查当前仓库权限")
					return
				}
				status.Set("GitHub 访问令牌已更新，请重新生成同步预览")
			})
		})
	}
	configuredTarget := func(current SyncTargetState) core.Node {
		return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
			targetDetailRow("目标类型", map[string]string{syncprofile.WebDAV: "WebDAV", syncprofile.GitHub: "GitHub 仓库"}[current.Target.Kind], labelStyle),
			targetDetailRow("服务地址", current.Target.Endpoint, labelStyle),
			core.Show{When: func() bool { return current.Target.Kind == syncprofile.WebDAV && current.Target.Username != "" }, Then: func(*core.Scope) core.Node {
				return targetDetailRow("账号", current.Target.Username, labelStyle)
			}},
			core.Show{When: func() bool { return current.Target.Kind == syncprofile.GitHub }, Then: func(*core.Scope) core.Node {
				return targetDetailRow("仓库文件", current.Target.Owner+"/"+current.Target.Repository+"/"+current.Target.Path, labelStyle)
			}},
			core.Show{When: func() bool {
				return current.Target.Kind == syncprofile.GitHub && options.GitHub.Login != nil && options.ConfigureGitHub != nil
			}, Then: func(*core.Scope) core.Node {
				return core.View{Style: core.Style{Direction: core.Column, Gap: 6}, Children: []core.Node{
					core.Text{Content: "如果同步提示 HTTP 401，说明本机保存的 GitHub 访问令牌可能已失效。重新登录后会自动更新当前目标的凭据。",
						Style: core.Style{Color: colors.subtle, FontSize: 12}},
					base.Button{TestID: "app-settings-sync-github-reauth", Label: "重新登录并更新凭据",
						Disabled: func() bool {
							currentState := stateFunc()
							return currentState.Busy || currentState.PreviewBusy || currentState.Unavailable || githubStateFunc().Busy
						}, Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress:  func(core.PressEvent) { reauthenticateGitHub(current.Target) },
						Children: []core.Node{core.Text{Content: "重新登录并更新凭据"}}},
				}}
			}},
			core.Show{When: func() bool {
				return current.Target.Kind == syncprofile.GitHub && githubStateFunc().Busy
			}, Then: func(*core.Scope) core.Node {
				return core.Dynamic(func(*core.Scope) core.Node {
					return githubDevicePrompt(options.GitHub, githubStateFunc, status, colors)
				})
			}},
		}}
	}
	resetTargetForm := func() {
		secret.Set("")
		passphrase.Set("")
		recoveryRemote.Set("")
		status.Set("")
		failed.Set(false)
		kind.Set(syncprofile.WebDAV)
		endpoint.Set("")
		username.Set("")
		apiEndpoint.Set("https://api.github.com")
		owner.Set("")
		repository.Set("")
		path.Set("nspark-sync.json")
		selectedRepository.Set("")
	}
	switchSaved := func(target syncprofile.Target) {
		if switchDisabled() || options.SwitchTarget == nil {
			return
		}
		resetTargetForm()
		status.Set("正在切换同步目标…")
		options.SwitchTarget(pageContext, target, nil, func(err error) {
			if scope.Disposed() {
				return
			}
			failed.Set(err != nil)
			if err != nil {
				status.Set(SyncTargetError(err))
				return
			}
			status.Set("已切换同步目标。请重新输入同步口令并生成预览。")
		})
	}
	webDAVFields := func() core.Node {
		return core.Show{When: func() bool { return kind.Get() == syncprofile.WebDAV }, Then: func(*core.Scope) core.Node {
			return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
				input("app-settings-sync-endpoint", "WebDAV 对象地址", "https://server.example/sync.enc", endpoint.Get, endpoint.Set, false),
				input("app-settings-sync-username", "账号（可选）", "", username.Get, username.Set, false),
			}}
		}}
	}
	githubFields := func() core.Node {
		return core.Show{When: func() bool { return kind.Get() == syncprofile.GitHub }, Then: func(*core.Scope) core.Node {
			return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
				core.Dynamic(func(*core.Scope) core.Node {
					current := githubStateFunc()
					return githubDevicePanel(
						scope, options.GitHub, func() GitHubAccountState { return current }, selectedRepository, repositoryName,
						repositoryDescription, status, failed, colors, inputStyle, labelStyle,
					)
				}),
				core.Show{When: func() bool { return !githubStateFunc().Available && options.GitHub.SetClientID != nil }, Then: func(*core.Scope) core.Node {
					return core.View{TestID: "app-settings-sync-github-client", Style: core.Style{Direction: core.Column, Gap: 6}, Children: []core.Node{
						core.Text{Content: "GitHub OAuth Client ID（仅保存在本次运行内）", Style: labelStyle},
						core.Input{TestID: "app-settings-sync-github-client-id", Label: "GitHub OAuth Client ID", Placeholder: "输入 OAuth App 的 Client ID", Value: githubClientID.Get, OnChange: githubClientID.Set, Style: inputStyle},
						base.Button{TestID: "app-settings-sync-github-enable", Label: "启用 GitHub 登录", Disabled: func() bool { return strings.TrimSpace(githubClientID.Get()) == "" }, Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) {
							if err := options.GitHub.SetClientID(strings.TrimSpace(githubClientID.Get())); err != nil {
								githubClientStatus.Set("GitHub 配置无效，请检查 Client ID")
								return
							}
							githubClientStatus.Set("GitHub 登录已启用")
						}, Children: []core.Node{core.Text{Content: "启用 GitHub 登录"}}},
						core.Text{ContentFunc: githubClientStatus.Get, Style: core.Style{Color: colors.subtle, FontSize: 12}},
					}}
				}},
				core.Show{When: func() bool { return !githubStateFunc().Available }, Then: func(*core.Scope) core.Node {
					return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
						input("app-settings-sync-endpoint", "GitHub API 地址", "https://api.github.com", apiEndpoint.Get, apiEndpoint.Set, false),
						input("app-settings-sync-owner", "仓库所有者", "", owner.Get, owner.Set, false),
						input("app-settings-sync-repository", "仓库名称", "", repository.Get, repository.Set, false),
						input("app-settings-sync-path", "加密文件路径", "nspark-sync.json", path.Get, path.Set, false),
					}}
				}},
			}}
		}}
	}
	credentialLabel := func() string {
		current := stateFunc()
		if configured() && current.CredentialReady {
			return "替换访问密码或令牌"
		}
		return "访问密码或令牌"
	}
	submit := func(current SyncTargetState) {
		if disabled() {
			return
		}
		githubAccount := githubStateFunc()
		creating := adding.GetUntracked()
		useGitHubAccount := (!current.Configured || creating) && kind.GetUntracked() == syncprofile.GitHub && githubAccount.Available
		if useGitHubAccount && (!githubAccount.Authenticated || len(githubAccount.Repositories) == 0) {
			failed.Set(true)
			status.Set("请先使用 GitHub 登录，并选择或创建一个私有仓库")
			return
		}
		value := secret.GetUntracked()
		secret.Set("")
		if value == "" {
			if !useGitHubAccount {
				failed.Set(true)
				status.Set("请输入访问密码或令牌")
				return
			}
		}
		if len(value) > synccredential.MaxSecretBytes {
			failed.Set(true)
			status.Set("访问凭据超过本机存储上限（2560 字节）")
			return
		}
		target := current.Target
		if !current.Configured || creating {
			target = syncprofile.Target{Kind: kind.GetUntracked()}
			if target.Kind == syncprofile.GitHub {
				if useGitHubAccount {
					item := selectedGitHubRepository(githubAccount, selectedRepository.GetUntracked())
					target.Endpoint, target.Owner, target.Repository = "https://api.github.com", item.Owner, item.Name
					target.Path = path.GetUntracked()
				} else {
					target.Endpoint, target.Owner = apiEndpoint.GetUntracked(), owner.GetUntracked()
					target.Repository, target.Path = repository.GetUntracked(), path.GetUntracked()
				}
			} else {
				target.Endpoint, target.Username = endpoint.GetUntracked(), username.GetUntracked()
			}
		}
		if err := target.Validate(); err != nil {
			failed.Set(true)
			status.Set("目标信息无效，请检查 HTTPS 地址和仓库参数")
			return
		}
		failed.Set(false)
		status.Set("正在保存目标和本机凭据…")
		finish := func(err error) {
			if scope.Disposed() {
				return
			}
			if creating && (err == nil || stateFunc().Target != current.Target) {
				adding.Set(false)
			}
			failed.Set(err != nil)
			switch {
			case err != nil:
				status.Set(SyncTargetError(err))
			case creating:
				status.Set("已切换到新目标。原目标的凭据和同步记录已保留。")
			case useGitHubAccount:
				status.Set("GitHub 私有仓库已保存，同步令牌仅保存在此 Windows 用户的凭据存储中")
			case current.Configured:
				status.Set("本机访问凭据已更新，未验证远端连接或上传数据")
			default:
				status.Set("目标已保存。此阶段不会后台同步或上传数据")
			}
		}
		if useGitHubAccount {
			configure := options.ConfigureGitHub
			if creating {
				configure = options.SwitchGitHub
			}
			if configure == nil {
				failed.Set(true)
				status.Set("请先使用 GitHub 登录并选择私有仓库")
				return
			}
			configure(pageContext, target, finish)
			return
		}
		configure := options.Configure
		if creating {
			configure = options.SwitchTarget
		}
		if configure == nil {
			finish(syncprofile.ErrInvalidTarget)
			return
		}
		secretBytes := []byte(value)
		configure(pageContext, target, secretBytes, finish)
		clear(secretBytes)
	}
	removeCredential := func() {
		if deleteDisabled() || !deleteOpen.GetUntracked() {
			return
		}
		isGitHub := stateFunc().Target.Kind == syncprofile.GitHub
		deleteOpen.Set(false)
		secret.Set("")
		failed.Set(false)
		status.Set("正在删除本机访问凭据…")
		options.RemoveCredential(pageContext, func(err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				failed.Set(true)
				status.Set(SyncTargetError(err))
				return
			}
			failed.Set(false)
			if isGitHub {
				status.Set("已退出 GitHub 登录；本机访问令牌已删除，目标、恢复记录和远端数据保留。GitHub 账号授权仍需在 GitHub 设置中撤销")
				return
			}
			status.Set("本机访问凭据已删除；目标、恢复记录和远端数据保留")
		})
	}
	previewDisabled := func() bool {
		current := stateFunc()
		return options.Preview == nil || !current.Enabled || !current.Configured || !current.CredentialReady || current.Busy || current.PreviewBusy || current.RecoveryRequired || current.Unavailable
	}
	enabledDisabled := func() bool {
		current := stateFunc()
		return options.State == nil || current.Busy || current.PreviewBusy || current.PreviewReady || current.Unavailable || adding.Get()
	}
	changeEnabled := func(next bool) {
		if options.SetEnabled == nil || enabledDisabled() {
			return
		}
		passphrase.Set("")
		recoveryRemote.Set("")
		failed.Set(false)
		status.Set("正在保存同步开关…")
		options.SetEnabled(pageContext, next, func(err error) {
			if scope.Disposed() {
				return
			}
			failed.Set(err != nil)
			switch {
			case err != nil:
				status.Set(SyncTargetError(err))
			case next:
				status.Set("已启用手动同步。请先预览，再确认提交。")
			default:
				status.Set("已停用同步。凭据、恢复记录和远端数据均保留。")
			}
		})
	}
	startPreview := func() {
		if previewDisabled() {
			return
		}
		value := passphrase.GetUntracked()
		if value == "" {
			failed.Set(true)
			status.Set("请输入同步口令；口令只用于本机派生密钥")
			return
		}
		failed.Set(false)
		status.Set("正在读取远端并生成本地预览…")
		secretBytes := []byte(value)
		options.Preview(pageContext, secretBytes, func(err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				failed.Set(true)
				status.Set(SyncTargetError(err))
				return
			}
			failed.Set(false)
			status.Set("")
		})
		clear(secretBytes)
	}
	inspectRecovery := func() {
		current := stateFunc()
		if options.InspectRecovery == nil || !current.Enabled || !current.RecoveryRequired || current.Busy {
			return
		}
		value := passphrase.GetUntracked()
		passphrase.Set("")
		if strings.TrimSpace(value) == "" {
			failed.Set(true)
			status.Set("请输入同步口令以核对本机恢复记录")
			return
		}
		failed.Set(false)
		status.Set("正在认证本机恢复记录并只读核对远端…")
		secretBytes, remoteBytes := []byte(value), []byte(recoveryRemote.GetUntracked())
		defer clear(secretBytes)
		defer clear(remoteBytes)
		recoveryRemote.Set("")
		options.InspectRecovery(pageContext, secretBytes, remoteBytes, func(observation SyncRecoveryObservation, err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				failed.Set(true)
				status.Set(SyncTargetError(err))
				return
			}
			failed.Set(false)
			status.Set(syncRecoveryObservationText(observation))
		})
	}
	discardDisabled := func() bool {
		current := stateFunc()
		return options.DiscardRecovery == nil || !current.CanDiscardRecovery || !current.RecoveryRequired ||
			!current.Enabled || !current.CredentialReady || current.Busy || current.Unavailable || strings.TrimSpace(passphrase.Get()) == ""
	}
	discardRecovery := func() {
		if !discardOpen.GetUntracked() || discardDisabled() {
			return
		}
		discardOpen.Set(false)
		value, remoteBytes := []byte(passphrase.GetUntracked()), []byte(recoveryRemote.GetUntracked())
		usingRemotePassphrase := len(remoteBytes) != 0
		defer clear(value)
		defer clear(remoteBytes)
		passphrase.Set("")
		recoveryRemote.Set("")
		failed.Set(false)
		status.Set("正在重新核对待放弃的同步候选…")
		options.DiscardRecovery(pageContext, value, remoteBytes, func(err error) {
			if scope.Disposed() {
				return
			}
			failed.Set(err != nil)
			if err != nil {
				status.Set(SyncTargetError(err))
				return
			}
			if usingRemotePassphrase {
				status.Set("已放弃未确认的同步候选。已同步过的设备请先更换本机口令，再重新预览。")
			} else {
				status.Set("已放弃未确认的同步候选。请重新生成同步预览。")
			}
		})
	}
	applyRecovery := func() {
		current := stateFunc()
		if options.ApplyRecovery == nil || !current.Enabled || !current.RecoveryRequired ||
			current.RecoveryObserved != SyncRecoveryRemoteCandidate || current.Busy {
			return
		}
		value := passphrase.GetUntracked()
		passphrase.Set("")
		if strings.TrimSpace(value) == "" {
			failed.Set(true)
			status.Set("请输入同步口令以恢复已提交配置")
			return
		}
		failed.Set(false)
		status.Set("正在将已提交配置恢复到本机…")
		secretBytes := []byte(value)
		options.ApplyRecovery(pageContext, secretBytes, func(err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				failed.Set(true)
				status.Set(SyncTargetError(err))
				return
			}
			failed.Set(false)
			status.Set("已提交配置已恢复到本机；恢复基线已确认")
		})
		clear(secretBytes)
	}
	cancelPreview := func() {
		if options.CancelPreview != nil {
			options.CancelPreview()
		}
		passphrase.Set("")
		status.Set("同步预览已取消；本地配置和远端数据未改变")
	}
	rotateDisabled := func() bool {
		current := stateFunc()
		return options.RotatePassphrase == nil || !configured() || !current.Enabled || !current.CredentialReady || current.Busy ||
			current.Unavailable || current.RecoveryRequired || current.PreviewBusy || current.PreviewReady
	}
	rotate := func(current, next []byte) {
		passphrase.Set("")
		failed.Set(false)
		status.Set("正在更换同步口令…")
		options.RotatePassphrase(pageContext, current, next, func(err error) {
			if scope.Disposed() {
				return
			}
			failed.Set(err != nil)
			if err != nil {
				status.Set(SyncTargetError(err))
				return
			}
			status.Set("同步口令已更换。其他已同步设备也需用原口令和新口令执行一次更换。")
		})
	}
	return core.View{TestID: "app-settings-sync", Style: core.Style{Direction: core.Column, Gap: 20, Padding: core.All(32)}, Children: []core.Node{
		core.Text{Content: "同步", Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
		core.Text{Content: "为 WebDAV 或 GitHub 自有仓库配置加密同步目标。同步口令不会保存或上传。",
			Style: core.Style{Color: colors.subtle, FontSize: 13}},
		core.View{TestID: "app-settings-sync-target", Role: core.RoleGroup, Style: core.Style{
			Direction: core.Column, Gap: 12, Padding: core.All(16), Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
		}, StyleFunc: colors.cardStyle, Children: []core.Node{
			core.Text{Content: "同步目标", Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
			core.Dynamic(func(*core.Scope) core.Node {
				current := targetState.Get()
				if current.Configured && !adding.Get() {
					return configuredTarget(current)
				}
				if current.Unavailable {
					return nil
				}
				return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
					core.Text{Content: "目标类型", Style: labelStyle}, targetSelect, webDAVFields(), githubFields(),
				}}
			}),
			core.Dynamic(func(*core.Scope) core.Node {
				current := targetState.Get()
				if !current.Configured || current.Unavailable || current.Saved == nil || options.SwitchTarget == nil {
					return nil
				}
				if adding.Get() {
					return base.Button{TestID: "app-settings-sync-add-cancel", Label: "取消添加", Disabled: disabled,
						Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress: func(core.PressEvent) {
							resetTargetForm()
							adding.Set(false)
							if options.GitHub.Cancel != nil {
								options.GitHub.Cancel()
							}
						}, Children: []core.Node{core.Text{Content: "取消添加"}}}
				}
				var children []core.Node
				for index, target := range current.Saved.Items {
					if target == current.Target {
						continue
					}
					children = append(children, configuredTarget(SyncTargetState{Target: target}), base.Button{
						TestID: fmt.Sprintf("app-settings-sync-switch-%d", index), Label: "切换到此目标", Disabled: switchDisabled,
						Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress: func(core.PressEvent) { switchSaved(target) }, Children: []core.Node{core.Text{Content: "切换到此目标"}},
					})
				}
				if len(children) != 0 {
					children = append([]core.Node{core.Text{Content: "其他已保存目标", Style: labelStyle}}, children...)
				}
				children = append(children, base.Button{TestID: "app-settings-sync-add", Label: "添加同步目标", Disabled: switchDisabled,
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) {
						resetTargetForm()
						adding.Set(true)
					}, Children: []core.Node{core.Text{Content: "添加同步目标"}}})
				return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: children}
			}),
			core.Show{When: func() bool { return configured() && options.SetEnabled != nil }, Then: func(*core.Scope) core.Node {
				return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16}, Children: []core.Node{
					core.View{Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1}, Children: []core.Node{
						core.Text{Content: "启用当前目标的同步", Style: labelStyle},
						core.Text{Content: "只在手动预览、提交、恢复或更换口令时连接远端。", Style: core.Style{Color: colors.subtle, FontSize: 12}},
					}},
					settingsEnabledSwitch("app-settings-sync-enabled", "启用当前目标的同步", func() bool {
						return stateFunc().Enabled
					}, changeEnabled, colors, enabledDisabled),
				}}
			}},
			core.Dynamic(func(*core.Scope) core.Node {
				problem := stateFunc().Problem
				if problem == "" {
					return nil
				}
				return core.Text{TestID: "app-settings-sync-problem", Role: core.RoleAlert, Content: problem,
					Style: core.Style{Color: colors.danger, FontSize: 12}}
			}),
			core.Dynamic(func(*core.Scope) core.Node {
				current := stateFunc()
				if !current.RecoveryRequired {
					return nil
				}
				children := []core.Node{
					core.Text{TestID: "app-settings-sync-recovery-status", Role: core.RoleStatus,
						Content: syncRecoveryObservationText(current.RecoveryObserved),
						Style:   core.Style{Color: colors.danger, FontSize: 12}},
				}
				if current.RecoveryObserved != SyncRecoveryRemoteCandidate {
					children = append(children, core.Input{
						TestID: "app-settings-sync-recovery-remote", Label: "远端新口令（可选）",
						Placeholder: "仅当其他设备已更换口令时填写远端新口令", Masked: true, MaxLength: 1024,
						Value: recoveryRemote.Get, OnChange: recoveryRemote.Set, Style: inputStyle,
						Disabled: func() bool { return !stateFunc().Enabled || stateFunc().Busy || !stateFunc().CredentialReady },
					})
				}
				if options.InspectRecovery != nil {
					children = append(children, base.Button{
						TestID: "app-settings-sync-recovery-inspect", Label: "核对恢复现场",
						Disabled: func() bool {
							return !stateFunc().Enabled || stateFunc().Busy || !stateFunc().CredentialReady || strings.TrimSpace(passphrase.Get()) == ""
						},
						Style:   pluginSettingsSecondaryButtonStyle(colors),
						OnPress: func(core.PressEvent) { inspectRecovery() },
						Children: []core.Node{core.Text{ContentFunc: func() string {
							if stateFunc().Busy {
								return "正在核对…"
							}
							return "核对恢复现场"
						}}},
					})
				}
				if options.DiscardRecovery != nil && current.CanDiscardRecovery {
					children = append(children,
						core.Text{Content: "本机没有收到提交回执。可重新输入同步口令，放弃本次候选后重新预览。", Style: labelStyle},
						base.Button{TestID: "app-settings-sync-recovery-discard", Label: "放弃未确认的同步候选", Disabled: discardDisabled,
							Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
							OnPress: func(core.PressEvent) {
								if !discardDisabled() {
									discardOpen.Set(true)
								}
							}, Children: []core.Node{core.Text{Content: "放弃未确认的同步候选"}}})
				}
				if options.ApplyRecovery != nil && current.RecoveryObserved == SyncRecoveryRemoteCandidate {
					children = append(children, base.Button{
						TestID: "app-settings-sync-recovery-apply", Label: "恢复已提交配置",
						Disabled: func() bool {
							current := stateFunc()
							return !current.Enabled || current.Busy || !current.RecoveryRequired ||
								current.RecoveryObserved != SyncRecoveryRemoteCandidate || strings.TrimSpace(passphrase.Get()) == ""
						},
						Style:   pluginSettingsSecondaryButtonStyle(colors),
						OnPress: func(core.PressEvent) { applyRecovery() },
						Children: []core.Node{core.Text{ContentFunc: func() string {
							if stateFunc().Busy {
								return "正在恢复…"
							}
							return "恢复已提交配置"
						}}},
					})
				}
				return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: children}
			}),
			core.Show{When: func() bool {
				current := stateFunc()
				return current.Configured && !adding.Get() || kind.Get() == syncprofile.WebDAV || !githubStateFunc().Available
			}, Then: func(*core.Scope) core.Node {
				return core.View{Style: core.Style{Direction: core.Column, Gap: 6}, Children: []core.Node{
					core.Text{ContentFunc: credentialLabel, Style: labelStyle},
					core.Input{
						TestID: "app-settings-sync-credential", LabelFunc: credentialLabel,
						Placeholder: "只保存在此 Windows 用户的凭据存储中",
						Masked:      true, MaxLength: synccredential.MaxSecretBytes, Value: secret.Get, OnChange: secret.Set,
						Disabled: disabled, Style: inputStyle,
					},
					core.Text{Content: "不会保存同步口令，也不会验证连接或上传数据。",
						Style: core.Style{Color: colors.subtle, FontSize: 12}},
				}}
			}},
			core.Show{When: configured, Then: func(*core.Scope) core.Node {
				return core.View{Style: core.Style{Direction: core.Column, Gap: 6}, Children: []core.Node{
					core.Text{Content: "同步口令（仅本次使用）", Style: labelStyle},
					core.Input{TestID: "app-settings-sync-passphrase", Label: "同步口令", Placeholder: "至少 8 个字符，仅用于本机加密和解密",
						Masked: true, MaxLength: 1024, Value: passphrase.Get, OnChange: passphrase.Set,
						Disabled: func() bool {
							return !stateFunc().Enabled || stateFunc().Busy || stateFunc().Unavailable || !stateFunc().Configured
						}, Style: inputStyle},
					core.Text{Content: "输入一次后先生成预览，再确认同步；提交、取消预览或离开本页时会清空。预览闲置 30 秒后失效。",
						Style: core.Style{Color: colors.subtle, FontSize: 12}},
				}}
			}},
			core.Show{When: func() bool { return configured() && options.Preview != nil }, Then: func(*core.Scope) core.Node {
				return core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
					base.Button{TestID: "app-settings-sync-preview", Label: "生成同步预览", Disabled: previewDisabled,
						Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress: func(core.PressEvent) { startPreview() }, Children: []core.Node{core.Text{ContentFunc: func() string {
							if stateFunc().Busy {
								return "正在预览…"
							}
							if stateFunc().PreviewReady {
								return "重新生成预览"
							}
							return "生成同步预览"
						}}}},
					base.Button{TestID: "app-settings-sync-preview-cancel", Label: "取消同步预览",
						Disabled: func() bool { return options.CancelPreview == nil || (!stateFunc().Busy && !stateFunc().PreviewReady) },
						Style:    pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						OnPress: func(core.PressEvent) { cancelPreview() }, Children: []core.Node{core.Text{Content: "取消预览"}}},
				}}
			}},
			core.Dynamic(func(*core.Scope) core.Node {
				current := stateFunc()
				if !current.PreviewReady {
					return nil
				}
				return syncPreviewDiff(colors, current.PreviewConflicts, options.SetPreviewChoice)
			}),
			core.Show{When: func() bool {
				current := stateFunc()
				return current.PreviewReady && options.CommitPreview != nil
			}, Then: func(*core.Scope) core.Node {
				return base.Button{TestID: "app-settings-sync-apply", Label: "确认并同步",
					Disabled: func() bool {
						current := stateFunc()
						return current.PreviewBusy || !current.PreviewReady || !syncPreviewCanApply(current.PreviewConflicts) || strings.TrimSpace(passphrase.Get()) == ""
					},
					Style: pluginSettingsPrimaryButtonStyle(colors),
					OnPress: func(core.PressEvent) {
						if options.CommitPreview == nil {
							return
						}
						current := stateFunc()
						if !syncPreviewCanApply(current.PreviewConflicts) {
							return
						}
						value := passphrase.GetUntracked()
						choices := syncPreviewChoices(current.PreviewConflicts)
						failed.Set(false)
						status.Set("正在提交并应用同步结果…")
						secretBytes := []byte(value)
						options.CommitPreview(pageContext, secretBytes, choices, func(err error) {
							if scope.Disposed() {
								return
							}
							if err != nil {
								failed.Set(true)
								status.Set(SyncTargetError(err))
								return
							}
							passphrase.Set("")
							failed.Set(false)
							status.Set("同步结果已应用；远端和本机恢复基线已确认")
						})
						clear(secretBytes)
					},
					Children: []core.Node{core.Text{ContentFunc: func() string {
						if stateFunc().Busy {
							return "正在同步…"
						}
						return "确认并同步"
					}}},
				}
			}},
			core.Dynamic(func(*core.Scope) core.Node {
				current := stateFunc()
				if adding.Get() {
					return core.Text{Content: "保存后切换到新目标。原目标的凭据和同步记录会保留。", Style: labelStyle}
				}
				if current.CredentialReady {
					return core.Text{TestID: "app-settings-sync-credential-status", Content: "本机访问凭据已保存",
						Style: core.Style{Color: colors.subtle, FontSize: 12}}
				}
				if current.Configured {
					return core.Text{TestID: "app-settings-sync-credential-status", Role: core.RoleAlert,
						Content: "目标已保存，但本机访问凭据不可用；请重新输入", Style: core.Style{Color: colors.danger, FontSize: 12}}
				}
				return nil
			}),
			base.Button{
				TestID: "app-settings-sync-save", Label: "保存同步目标",
				Disabled: disabled,
				Style:    pluginSettingsPrimaryButtonStyle(colors),
				OnPress:  func(core.PressEvent) { submit(stateFunc()) },
				Children: []core.Node{core.Text{ContentFunc: func() string {
					if stateFunc().Busy {
						return "正在处理…"
					}
					if adding.Get() {
						return "添加并切换"
					}
					if !stateFunc().Configured && kind.Get() == syncprofile.GitHub && githubStateFunc().Available {
						return "保存 GitHub 同步仓库"
					}
					if stateFunc().Configured {
						return "更新本机凭据"
					}
					return "保存同步目标"
				}}},
			},
			core.Show{When: func() bool { return configured() && options.RotatePassphrase != nil }, Then: func(*core.Scope) core.Node {
				return base.Button{TestID: "app-settings-sync-rotate", Label: "更换同步口令", Disabled: rotateDisabled,
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) {
						if rotateDisabled() {
							return
						}
						rotateOpen.Set(true)
					}, Children: []core.Node{core.Text{Content: "更换同步口令"}}}
			}},
			core.Show{When: func() bool { return configured() && options.RemoveCredential != nil }, Then: func(*core.Scope) core.Node {
				label := "删除本机访问凭据"
				if stateFunc().Target.Kind == syncprofile.GitHub {
					label = "退出 GitHub 登录"
				}
				return base.Button{
					TestID: "app-settings-sync-delete", Label: label, Disabled: deleteDisabled,
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) {
						if !deleteDisabled() {
							secret.Set("")
							deleteOpen.Set(true)
						}
					},
					Children: []core.Node{core.Text{Content: label}},
				}
			}},
			core.Dynamic(func(*core.Scope) core.Node {
				message := status.Get()
				if message == "" || message == stateFunc().Problem {
					return nil
				}
				text := core.Text{TestID: "app-settings-sync-status", Content: message, Style: core.Style{Color: colors.subtle, FontSize: 12}}
				if failed.Get() {
					text.Role = core.RoleAlert
					text.Style.Color = colors.danger
				}
				return text
			}),
		}},
		syncConfirmDialog(colors, deleteOpen, deleteDisabled, removeCredential, "app-settings-sync-delete", "删除本机访问凭据", "删除本机凭据",
			"只删除此同步目标的本机访问密码或令牌，下次使用需重新输入。目标配置、恢复记录和远端数据保留，不会撤销远端密码或令牌。"),
		syncConfirmDialog(colors, discardOpen, discardDisabled, discardRecovery, "app-settings-sync-recovery-discard", "放弃未确认的同步候选", "确认放弃",
			"将重新核对远端并清除本次候选和冲突选择。保留当前本机配置、上次已应用的基线和远端数据。此操作无法撤销。"),
		syncPassphraseRotateDialog(scope, colors, rotateOpen, rotateDisabled, rotate),
	}}
}

func syncPreviewDiff(colors settingsTheme, conflicts *SyncPreviewConflicts, setChoice func(int, SyncPreviewChoice)) core.Node {
	if conflicts == nil {
		return nil
	}
	message := "预览完成，没有冲突。"
	if len(conflicts.Items) > 0 {
		message = fmt.Sprintf("预览完成，共 %d 项冲突。请选择每项要保留的值。", len(conflicts.Items))
	}
	rows := make([]core.Node, 0, len(conflicts.Items)+len(conflicts.PluginChanges)+2)
	rows = append(rows, core.Text{TestID: "app-settings-sync-preview-result",
		Content: message,
		Style:   core.Style{Color: colors.subtle, FontSize: 12}})
	for index, conflict := range conflicts.Items {
		field := syncFieldLabel(conflict.Field)
		if conflict.Record {
			field = "记录"
		}
		children := []core.Node{
			core.Text{Content: conflict.RecordID + " / " + field,
				Style: core.Style{Color: colors.text, FontSize: 12, FontWeight: core.FontWeightSemibold}},
			syncPreviewRow(conflict.RecordID, conflict.Field, conflict.Base, conflict.Local, conflict.Remote, colors),
		}
		for _, change := range conflict.Changes {
			children = append(children,
				core.Text{Content: syncFieldLabel(change.Field), Style: core.Style{Color: colors.text, FontSize: 12, FontWeight: core.FontWeightSemibold}},
				syncPreviewRow(conflict.RecordID, change.Field, change.Base, change.Local, change.Remote, colors))
		}
		children = append(children, syncPreviewChoiceSelect(conflict, index, setChoice, colors))
		rows = append(rows, core.View{TestID: fmt.Sprintf("app-settings-sync-conflict-%d", index),
			Style: core.Style{Direction: core.Column, Gap: 4, Padding: core.All(10), Background: colors.control,
				BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6}, Children: children})
	}
	if conflicts.Checking {
		rows = append(rows, core.Text{Content: "正在核对同步配置…", Style: core.Style{Color: colors.subtle, FontSize: 12}})
	}
	if conflicts.Problem != "" {
		rows = append(rows, core.Text{Role: core.RoleAlert, Content: conflicts.Problem, Style: core.Style{Color: colors.danger, FontSize: 12}})
	}
	if !conflicts.Checking && conflicts.Problem == "" && syncPreviewChoicesComplete(conflicts) {
		changes := conflicts.LocalChanges
		if len(changes.Preferences) > 0 {
			labels := make([]string, len(changes.Preferences))
			for index, key := range changes.Preferences {
				labels[index] = syncFieldLabel(key)
			}
			rows = append(rows, core.Text{TestID: "app-settings-sync-local-preferences",
				Content: "本机偏好将更新 · " + strings.Join(labels, "、"), Style: core.Style{Color: colors.text, FontSize: 12}})
		}
		for _, group := range []struct {
			id, label string
			counts    SyncChangeCounts
		}{
			{"commands", "自定义指令", changes.Commands},
			{"aliases", "搜索别名", changes.Aliases},
			{"secrets", "密钥与令牌", changes.Secrets},
		} {
			counts := group.counts
			if counts == (SyncChangeCounts{}) {
				continue
			}
			rows = append(rows, core.Text{TestID: "app-settings-sync-local-" + group.id,
				Content: fmt.Sprintf("本机%s · 新增 %d 项，修改 %d 项，删除 %d 项", group.label, counts.Added, counts.Updated, counts.Removed),
				Style:   core.Style{Color: colors.text, FontSize: 12}})
		}
	}
	for _, change := range conflicts.PluginChanges {
		text := change.ID + " · "
		color := colors.subtle
		switch {
		case change.LocalVersion == "":
			text += "本机未安装，仅同步清单中的 v" + change.CandidateVersion + "，不会自动安装。"
		case change.CandidateVersion == "":
			text += "本机已安装 v" + change.LocalVersion + "，同步清单中已移除，不会自动卸载。"
		case change.Blocked():
			text += "本机 v" + change.LocalVersion + "，同步清单 v" + change.CandidateVersion + "，版本不一致。"
		case change.Enabled:
			text += "将启用本机 v" + change.LocalVersion
		default:
			text += "将禁用本机 v" + change.LocalVersion
		}
		if change.Blocked() {
			color = colors.danger
		}
		rows = append(rows, core.Text{TestID: "app-settings-sync-plugin-" + change.ID, Content: text,
			Style: core.Style{Color: color, FontSize: 12}})
	}
	if slices.ContainsFunc(conflicts.PluginChanges, SyncPluginChange.Blocked) {
		rows = append(rows, core.Text{TestID: "app-settings-sync-plugin-blocked", Role: core.RoleAlert,
			Content: "暂时无法应用。请调整冲突选择，或取消预览并核对本机安装后重新预览。",
			Style:   core.Style{Color: colors.danger, FontSize: 12}})
	}
	return core.View{TestID: "app-settings-sync-preview-diff", Style: core.Style{Direction: core.Column, Gap: 8}, Children: rows}
}

func githubDevicePanel(
	scope *core.Scope,
	options GitHubAccountOptions,
	state func() GitHubAccountState,
	selected *core.Signal[string],
	repositoryName *core.Signal[string],
	repositoryDescription *core.Signal[string],
	status *core.Signal[string],
	failed *core.Signal[bool],
	colors settingsTheme,
	inputStyle core.Style,
	labelStyle core.Style,
) core.Node {
	account := func() GitHubAccountState {
		if state == nil {
			return GitHubAccountState{}
		}
		return state()
	}
	selectedItem := func() GitHubRepository {
		return selectedGitHubRepository(account(), selected.Get())
	}
	repositoryItems := func() []base.SelectItem {
		current := account()
		items := make([]base.SelectItem, 0, len(current.Repositories))
		for _, repository := range current.Repositories {
			items = append(items, base.SelectItem{Value: repository.FullName, Title: repository.FullName})
		}
		return items
	}
	return core.View{TestID: "app-settings-sync-github-account", Style: core.Style{Direction: core.Column, Gap: 8}, Children: []core.Node{
		core.Show{When: func() bool { return account().Available }, Then: func(*core.Scope) core.Node {
			current := account()
			if !current.Authenticated || current.Busy {
				children := []core.Node{
					core.Text{Content: "点击登录后会自动打开 GitHub 验证页；如未打开，可手动打开并输入验证码。访问令牌只保存在此 Windows 用户的凭据存储中。", Style: core.Style{Color: colors.subtle, FontSize: 12}},
					base.Button{
						TestID: "app-settings-sync-github-login", Label: "登录 GitHub", Disabled: func() bool { return account().Busy || options.Login == nil },
						Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) {
							if options.Login == nil {
								return
							}
							status.Set("正在连接 GitHub…")
							options.Login(scope.Context(), func(err error) {
								if scope.Disposed() {
									return
								}
								if err != nil {
									failed.Set(true)
									status.Set("GitHub 登录未完成；可以重试或取消")
									return
								}
								failed.Set(false)
								status.Set("GitHub 登录成功，请选择或创建私有仓库")
							})
						},
						Children: []core.Node{core.Text{ContentFunc: func() string {
							if account().Busy {
								return "正在等待 GitHub 授权…"
							}
							return "登录 GitHub"
						}}},
					},
				}
				if current.Busy || current.Prompt != nil || current.Problem != "" {
					children = append(children, githubDevicePrompt(options, account, status, colors))
				}
				return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: children}
			}
			selectView := settingsSelect(colors)
			selectView.TestID = "app-settings-sync-github-repository"
			selectView.Label = "GitHub 私有仓库"
			selectView.Items = repositoryItems
			selectView.Value = func() *string {
				item := selectedItem()
				if item.FullName == "" {
					return nil
				}
				value := item.FullName
				return &value
			}
			selectView.Disabled = func() bool { return account().Busy || len(account().Repositories) == 0 }
			selectView.OnChange = func(next *string) {
				if next != nil {
					selected.Set(*next)
				}
			}
			selectView.Trigger = settingsSelectTrigger(colors, "app-settings-sync-github-repository-value", func() string {
				if item := selectedItem(); item.FullName != "" {
					return item.FullName
				}
				return "请选择私有仓库"
			})
			children := []core.Node{
				core.Text{TestID: "app-settings-sync-github-user", Content: "已登录 GitHub：" + current.Login,
					Style: core.Style{Color: colors.text, FontSize: 13}},
				core.Text{Content: "仅显示当前账号拥有且可写的私有仓库。同步载荷会在本机加密后保存。", Style: core.Style{Color: colors.subtle, FontSize: 12}},
				selectView,
			}
			if options.Logout != nil {
				children = append(children, base.Button{
					TestID: "app-settings-sync-github-logout", Label: "退出 GitHub 登录",
					Disabled: func() bool { return account().Busy },
					Style:    pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) {
						options.Logout()
						status.Set("已退出 GitHub 登录")
					},
					Children: []core.Node{core.Text{Content: "退出 GitHub 登录"}},
				})
			}
			if len(current.Repositories) == 0 {
				children = append(children, core.Text{Content: "尚无可用私有仓库；可以创建一个新的同步仓库。", Style: core.Style{Color: colors.subtle, FontSize: 12}})
			}
			children = append(children,
				core.Text{Content: "创建新的私有仓库", Style: labelStyle},
				core.Input{TestID: "app-settings-sync-github-create-name", Label: "新仓库名称", Value: repositoryName.Get,
					OnChange: repositoryName.Set, MaxLength: 100, Disabled: func() bool { return account().Busy }, Style: inputStyle},
				core.Input{TestID: "app-settings-sync-github-create-description", Label: "仓库描述", Value: repositoryDescription.Get,
					OnChange: repositoryDescription.Set, MaxLength: 350, Disabled: func() bool { return account().Busy }, Style: inputStyle},
			)
			if options.CreateRepository != nil {
				children = append(children, base.Button{
					TestID: "app-settings-sync-github-create", Label: "创建私有仓库",
					Disabled: func() bool { return account().Busy || strings.TrimSpace(repositoryName.Get()) == "" },
					Style:    pluginSettingsSecondaryButtonStyle(colors),
					OnPress: func(core.PressEvent) {
						status.Set("正在创建 GitHub 私有仓库…")
						options.CreateRepository(scope.Context(), repositoryName.GetUntracked(), repositoryDescription.GetUntracked(),
							func(repository GitHubRepository, err error) {
								if scope.Disposed() {
									return
								}
								if err != nil {
									failed.Set(true)
									status.Set("GitHub 私有仓库创建失败，请查看上方错误提示")
									return
								}
								selected.Set(repository.FullName)
								failed.Set(false)
								status.Set("私有仓库已创建并选中")
							})
					},
					Children: []core.Node{core.Text{ContentFunc: func() string {
						if account().Busy {
							return "正在创建…"
						}
						return "创建私有仓库"
					}}},
				})
			}
			if current.Problem != "" {
				children = append(children, core.Text{TestID: "app-settings-sync-github-problem", Role: core.RoleAlert,
					Content: current.Problem, Style: core.Style{Color: colors.danger, FontSize: 12}})
			}
			return core.View{Style: core.Style{Direction: core.Column, Gap: 8}, Children: children}
		}},
	}}
}

func githubDevicePrompt(
	options GitHubAccountOptions,
	state func() GitHubAccountState,
	status *core.Signal[string],
	colors settingsTheme,
) core.Node {
	current := state()
	if current.Prompt == nil && current.Problem == "" && !current.Busy {
		return nil
	}
	children := make([]core.Node, 0, 4)
	if current.Prompt != nil {
		children = append(children,
			core.Text{TestID: "app-settings-sync-github-code", Content: "请在浏览器中输入验证码：" + current.Prompt.UserCode,
				Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
			base.Button{
				TestID: "app-settings-sync-github-open", Label: "打开 GitHub 验证页",
				Disabled: func() bool { return options.OpenURL == nil },
				Style:    pluginSettingsSecondaryButtonStyle(colors),
				OnPress: func(core.PressEvent) {
					prompt := state().Prompt
					if prompt != nil && options.OpenURL != nil {
						options.OpenURL(prompt.VerificationURL)
					}
				},
				Children: []core.Node{core.Text{Content: "打开验证页"}},
			},
		)
	}
	if options.Cancel != nil {
		children = append(children, base.Button{
			TestID: "app-settings-sync-github-cancel", Label: "取消 GitHub 登录",
			Disabled: func() bool { return !state().Busy },
			Style:    pluginSettingsSecondaryButtonStyle(colors),
			OnPress: func(core.PressEvent) {
				options.Cancel()
				status.Set("GitHub 登录已取消")
			},
			Children: []core.Node{core.Text{Content: "取消登录"}},
		})
	}
	if current.Problem != "" {
		children = append(children, core.Text{TestID: "app-settings-sync-github-problem", Role: core.RoleAlert,
			Content: current.Problem, Style: core.Style{Color: colors.danger, FontSize: 12}})
	}
	return core.View{TestID: "app-settings-sync-github-device-prompt", Style: core.Style{Direction: core.Column, Gap: 8}, Children: children}
}

func selectedGitHubRepository(state GitHubAccountState, selected string) GitHubRepository {
	for _, repository := range state.Repositories {
		if repository.FullName == selected {
			return repository
		}
	}
	if len(state.Repositories) > 0 {
		return state.Repositories[0]
	}
	return GitHubRepository{}
}

func syncPreviewChoiceSelect(conflict SyncPreviewConflict, index int, setChoice func(int, SyncPreviewChoice), colors settingsTheme) core.Node {
	choice := string(conflict.Choice)
	selectView := settingsSelect(colors)
	selectView.TestID = fmt.Sprintf("app-settings-sync-conflict-choice-%d", index)
	selectView.Label = conflict.RecordID + " 冲突选择"
	if !conflict.Record {
		selectView.Label = conflict.RecordID + " " + syncFieldLabel(conflict.Field) + " 冲突选择"
	}
	selectView.Items = func() []base.SelectItem {
		return []base.SelectItem{
			{Value: string(SyncPreviewChoiceBase), Title: "保留共同基线"},
			{Value: string(SyncPreviewChoiceLocal), Title: "保留本机"},
			{Value: string(SyncPreviewChoiceRemote), Title: "保留远端"},
		}
	}
	selectView.Value = func() *string { return &choice }
	selectView.OnChange = func(next *string) {
		if next == nil || setChoice == nil {
			return
		}
		setChoice(index, SyncPreviewChoice(*next))
	}
	selectView.Trigger = settingsSelectTrigger(colors, fmt.Sprintf("app-settings-sync-conflict-choice-%d-value", index), func() string {
		switch conflict.Choice {
		case SyncPreviewChoiceBase:
			return "保留共同基线"
		case SyncPreviewChoiceLocal:
			return "保留本机"
		case SyncPreviewChoiceRemote:
			return "保留远端"
		default:
			return "请选择"
		}
	})
	return selectView
}

func syncPreviewCanApply(conflicts *SyncPreviewConflicts) bool {
	return syncPreviewChoicesComplete(conflicts) && !conflicts.Checking && conflicts.Problem == "" &&
		!slices.ContainsFunc(conflicts.PluginChanges, SyncPluginChange.Blocked)
}

func syncPreviewChoicesComplete(conflicts *SyncPreviewConflicts) bool {
	if conflicts == nil {
		return false
	}
	for _, conflict := range conflicts.Items {
		switch conflict.Choice {
		case SyncPreviewChoiceBase, SyncPreviewChoiceLocal, SyncPreviewChoiceRemote:
		default:
			return false
		}
	}
	return true
}

func syncPreviewChoices(conflicts *SyncPreviewConflicts) []SyncPreviewChoice {
	if conflicts == nil {
		return nil
	}
	choices := make([]SyncPreviewChoice, len(conflicts.Items))
	for index, conflict := range conflicts.Items {
		choices[index] = conflict.Choice
	}
	return choices
}

func syncRecoveryObservationText(observation SyncRecoveryObservation) string {
	switch observation {
	case SyncRecoveryRemoteMissing:
		return "待恢复现场已认证；远端对象缺失，恢复记录保留，未修改本机或远端。"
	case SyncRecoveryRemoteDifferent:
		return "待恢复现场已认证；远端内容与候选不同，恢复记录保留，未修改本机或远端。"
	case SyncRecoveryRemoteCandidate:
		return "待恢复现场已认证；远端仍等于待应用候选，检查点尚未完成，恢复记录保留。"
	default:
		return "存在未完成的同步恢复；输入同步口令后可只读核对现场。"
	}
}

// NewSyncPreviewConflict 在交给页面前统一脱敏，整条秘密记录不展开字段。
func NewSyncPreviewConflict(conflict syncmerge.Conflict) SyncPreviewConflict {
	key := conflict.Key
	result := SyncPreviewConflict{
		RecordID: key.RecordID, Field: key.Field, Record: key.Record,
		Base: NewSyncPreviewValue(key, conflict.Base), Local: NewSyncPreviewValue(key, conflict.Local),
		Remote: NewSyncPreviewValue(key, conflict.Remote),
	}
	if !key.Record || strings.HasPrefix(key.RecordID, syncdata.SecretPrefix) {
		return result
	}
	for _, change := range conflict.Changes {
		field := syncmerge.ConflictKey{RecordID: key.RecordID, Field: change.Field}
		result.Changes = append(result.Changes, SyncPreviewChange{
			Field: change.Field, Base: NewSyncPreviewValue(field, change.Base),
			Local: NewSyncPreviewValue(field, change.Local), Remote: NewSyncPreviewValue(field, change.Remote),
		})
	}
	return result
}

// NewSyncPreviewValue 在发布设置状态前丢弃敏感值。决议只引用来源，原值由同步计划保管。
func NewSyncPreviewValue(key syncmerge.ConflictKey, value syncmerge.ValueState) SyncPreviewValue {
	result := SyncPreviewValue{Present: value.Present, Tombstone: value.Tombstone}
	if value.Present && !value.Tombstone && !key.Record && !syncPreviewSensitiveField(key.RecordID, key.Field) {
		result.Value = string(value.Value)
	}
	return result
}

func syncFieldLabel(field string) string {
	switch field {
	case "enabled":
		return "启用状态"
	case "version":
		return "版本"
	case "name":
		return "名称"
	case "trigger":
		return "触发词"
	case "action":
		return "动作"
	case "alias":
		return "别名"
	case "target":
		return "目标 ID"
	case "kind":
		return "类型"
	case "value":
		return "值"
	case appearanceStorageKey:
		return "外观"
	case windowMaterialStorageKey:
		return "窗口材质"
	case hotkeyStorageKey:
		return "呼出快捷键"
	case autoPasteStorageKey:
		return "自动粘贴"
	case pluginRecoveryStorageKey:
		return "插件恢复期"
	case pluginUpdateCheckStorageKey:
		return "插件更新检查"
	default:
		return field
	}
}

func syncPreviewRow(recordID, field string, baseValue, local, remote SyncPreviewValue, colors settingsTheme) core.Node {
	return core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
		syncPreviewColumn("共同基线", recordID, field, baseValue, colors),
		syncPreviewColumn("本机", recordID, field, local, colors),
		syncPreviewColumn("远端", recordID, field, remote, colors),
	}}
}

func syncPreviewColumn(title, recordID, field string, value SyncPreviewValue, colors settingsTheme) core.Node {
	return core.View{Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1}, Children: []core.Node{
		core.Text{Content: title, Style: core.Style{Color: colors.subtle, FontSize: 11}},
		core.Text{Content: syncPreviewValueText(recordID, field, value), Selectable: core.SelectableOn,
			Style: core.Style{Color: colors.text, FontSize: 12}},
	}}
}

func syncPreviewValueText(recordID, field string, value SyncPreviewValue) string {
	if !value.Present {
		return "无"
	}
	if value.Tombstone {
		return "已删除"
	}
	if field == "" {
		return "存在"
	}
	if syncPreviewSensitiveField(recordID, field) {
		return "已隐藏"
	}
	text := strings.TrimSpace(value.Value)
	if field == "enabled" {
		switch text {
		case "true":
			return "已启用"
		case "false":
			return "已禁用"
		}
	}
	if text == "" {
		return "空值"
	}
	if len(text) > 512 {
		end := 512
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		return text[:end] + "…"
	}
	return text
}

func syncPreviewSensitiveField(recordID, field string) bool {
	if strings.HasPrefix(recordID, syncdata.SecretPrefix) {
		return true
	}
	if recordID == syncPreferencesRecordID && field == hotkeyStorageKey {
		return false
	}
	value := strings.ToLower(field)
	for _, marker := range []string{"secret", "token", "password", "passphrase", "credential", "private", "key"} {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

func syncConfirmDialog(
	colors settingsTheme,
	open *core.Signal[bool],
	disabled func() bool,
	confirm func(),
	id, title, action, warning string,
) core.Node {
	return base.Dialog{
		TestID: id + "-dialog", BackdropTestID: id + "-backdrop",
		Open: open.Get, OnOpenChange: func(next bool, _ base.Reason) { open.Set(next) },
		Role: core.RoleAlertDialog, Label: title, AccessibilityDescription: warning,
		BackdropStyle: core.Style{Background: core.RGBA(0x000000, 0.32)},
		LayerStyle:    core.Style{Direction: core.Row},
		Before:        []core.Node{core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}}},
		PopupStyle: core.Style{
			Direction: core.Column, Width: core.Pct(100), MaxWidth: core.Pt(pluginSettingsDialogWidth),
			Padding: core.All(20), Gap: 12, Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{Content: title + "？", Style: core.Style{
				Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold,
			}},
			core.Text{Content: warning,
				Style: core.Style{Color: colors.subtle, FontSize: 13}},
			core.View{Style: core.Style{Direction: core.Row, JustifyContent: core.JustifyEnd, Gap: 12}, Children: []core.Node{
				base.Button{
					TestID: id + "-cancel", Label: "取消" + title,
					AutoFocus: true,
					Style:     pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) { open.Set(false) }, Children: []core.Node{core.Text{Content: "取消"}},
				},
				base.Button{
					TestID: id + "-confirm", Label: "确认" + title, Disabled: disabled,
					Style: pluginSettingsDangerButtonStyle(colors), OnPress: func(core.PressEvent) { confirm() },
					Children: []core.Node{core.Text{Content: action}},
				},
			}},
		},
	}
}

func syncPassphraseRotateDialog(
	scope *core.Scope,
	colors settingsTheme,
	open *core.Signal[bool],
	disabled func() bool,
	rotate func([]byte, []byte),
) core.Node {
	current := core.NewSignal(scope, "")
	next := core.NewSignal(scope, "")
	confirm := core.NewSignal(scope, "")
	problem := core.NewSignal(scope, "")
	dismiss := func() {
		current.Set("")
		next.Set("")
		confirm.Set("")
		problem.Set("")
		open.Set(false)
	}
	submit := func(core.PressEvent) {
		if !open.GetUntracked() || disabled() {
			return
		}
		oldBytes, newBytes := []byte(current.GetUntracked()), []byte(next.GetUntracked())
		defer clear(oldBytes)
		defer clear(newBytes)
		switch {
		case syncproto.ValidatePassphrase(oldBytes) != nil || syncproto.ValidatePassphrase(newBytes) != nil:
			problem.Set(SyncTargetError(syncproto.ErrInvalidPassphrase))
		case next.GetUntracked() != confirm.GetUntracked():
			problem.Set("两次输入的新口令不一致")
		case current.GetUntracked() == next.GetUntracked():
			problem.Set(SyncTargetError(syncflow.ErrSamePassphrase))
		default:
			dismiss()
			rotate(oldBytes, newBytes)
		}
	}
	inputStyle := core.Style{Height: core.Pt(34), Padding: core.Symmetric(0, 10), Background: colors.control,
		BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6, Color: colors.text,
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1}}
	input := func(id, label string, value *core.Signal[string]) core.Input {
		return core.Input{TestID: "app-settings-sync-rotate-" + id, Label: label, Placeholder: label,
			Masked: true, MaxLength: 1024, Value: value.Get, OnChange: func(text string) {
				value.Set(text)
				problem.Set("")
			}, Disabled: disabled, Style: inputStyle}
	}
	warning := "口令不会保存或上传。如果其他设备已更换口令，请输入相同的原口令和新口令来更新本机。"
	return base.Dialog{
		TestID: "app-settings-sync-rotate-dialog", BackdropTestID: "app-settings-sync-rotate-backdrop",
		Open: open.Get, OnOpenChange: func(nextOpen bool, _ base.Reason) {
			if !nextOpen {
				dismiss()
			}
		},
		Role: core.RoleAlertDialog, Label: "更换同步口令", AccessibilityDescription: warning,
		BackdropStyle: core.Style{Background: core.RGBA(0x000000, 0.32)}, LayerStyle: core.Style{Direction: core.Row},
		Before: []core.Node{core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}}},
		PopupStyle: core.Style{Direction: core.Column, Width: core.Pct(100), MaxWidth: core.Pt(pluginSettingsDialogWidth), Padding: core.All(20), Gap: 12,
			Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6}, PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{Content: "更换同步口令", Style: core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: warning, Style: core.Style{Color: colors.subtle, FontSize: 13}},
			input("current", "本机当前口令", current), input("next", "新口令", next), input("confirm", "确认新口令", confirm),
			core.Show{When: func() bool { return problem.Get() != "" }, Then: func(*core.Scope) core.Node {
				return core.Text{TestID: "app-settings-sync-rotate-error", Role: core.RoleAlert, ContentFunc: problem.Get,
					Style: core.Style{Color: colors.danger, FontSize: 12}}
			}},
			core.View{Style: core.Style{Direction: core.Row, JustifyContent: core.JustifyEnd, Gap: 12}, Children: []core.Node{
				base.Button{TestID: "app-settings-sync-rotate-cancel", Label: "取消更换", AutoFocus: true, Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress: func(core.PressEvent) { dismiss() }, Children: []core.Node{core.Text{Content: "取消"}}},
				base.Button{TestID: "app-settings-sync-rotate-confirm-button", Label: "确认更换同步口令", Disabled: disabled, Style: pluginSettingsPrimaryButtonStyle(colors),
					OnPress: submit, Children: []core.Node{core.Text{Content: "确认更换"}}},
			}},
		},
	}
}

func targetDetailRow(label, value string, labelStyle core.Style) core.Node {
	return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12}, Children: []core.Node{
		core.Text{Content: label, Style: labelStyle},
		core.Text{Content: value, Selectable: core.SelectableOn, Style: core.Style{Color: labelStyle.Color, FontSize: 12, FlexGrow: 1}},
	}}
}

// SyncTargetError 统一页面回调和宿主状态的提示，不将底层错误或连接参数交给界面。
func SyncTargetError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, syncflow.ErrDisabled):
		return "请先启用当前目标的同步。"
	case errors.Is(err, syncflow.ErrRecoveryStateChanged):
		return "恢复现场已变化，请重新核对本机配置与远端候选。"
	case errors.Is(err, syncflow.ErrRotationUncertain):
		return "口令更换结果待核对。请先用新口令生成同步预览，若口令验证失败，再用相同的原口令和新口令重试更换。"
	case errors.Is(err, syncflow.ErrRecoveryRequired), errors.Is(err, syncflow.ErrCommitUncertain):
		return "同步结果需要恢复核对。请先核对恢复现场，再继续同步。"
	case errors.Is(err, syncflow.ErrStageNotSaved):
		return "本机未保存同步候选，未上传到远端。请检查本机存储后重新预览。"
	case errors.Is(err, syncflow.ErrNoRecovery):
		return "本机日志中没有待恢复的候选，请重新预览以核对同步状态。"
	case errors.Is(err, ErrSyncPluginApply):
		return "本机已安装的插件在同步清单中缺失或版本不同，请核对后重试。"
	case errors.Is(err, syncflow.ErrInvalidCheckpoint), errors.Is(err, syncinventory.ErrInvalidCheckpoint):
		return "同步检查点无效或超出容量，请核对本机数据后重试。"
	case errors.Is(err, syncdata.ErrStoreConflict):
		return "本机自定义数据在预览后发生变化，请重新预览。"
	case errors.Is(err, syncdata.ErrStoreUncertain), errors.Is(err, syncdata.ErrStore), errors.Is(err, syncdata.ErrStoreFormat):
		return "本机自定义数据不可用，请检查数据文件并重启应用。"
	case errors.Is(err, syncdata.ErrDataUnavailable):
		return "缺少先前同步的本机自定义数据，请检查数据文件后重试。"
	case errors.Is(err, syncproto.ErrInvalidPassphrase):
		return "同步口令去除首尾空白后至少需要 8 个字符，原始口令最多 1024 字节。"
	case errors.Is(err, syncproto.ErrAuthentication):
		return "同步口令不正确或加密数据已损坏，请核对口令和数据。"
	case errors.Is(err, syncflow.ErrSamePassphrase):
		return "新口令必须与当前口令不同。"
	case errors.Is(err, syncproto.ErrUnsupportedVersion), errors.Is(err, syncproto.ErrUnsupportedSchema), errors.Is(err, syncproto.ErrUnsupportedSuite):
		return "当前版本无法读取此同步格式，请核对各设备的应用版本。"
	case errors.Is(err, syncflow.ErrRemoteMissing):
		return "先前同步的远端文件已丢失，请核对目标地址和远端文件。"
	case errors.Is(err, syncflow.ErrGenerationChanged):
		return "远端文件与本机基线的同步代次不同，请核对目标和文件版本。"
	case errors.Is(err, syncflow.ErrInvalidResolution):
		return "当前选择无法生成有效的同步配置，请调整冲突选择。"
	case errors.Is(err, syncflow.ErrUnresolved):
		return "请为每个同步冲突选择要保留的值。"
	case errors.Is(err, syncremote.ErrRateLimited):
		return "远端服务触发请求限流" + syncRemoteHTTPStatusDetails(err) + "，请稍后重试。"
	case errors.Is(err, syncremote.ErrUnauthorized):
		message := "远端拒绝访问，请检查本机访问凭据和账户权限。"
		if details := syncRemoteHTTPStatusDetails(err); details != "" {
			message = "远端拒绝访问" + details + "，请检查本机访问凭据和账户权限。"
		}
		return message
	case errors.Is(err, syncremote.ErrConflict):
		return "远端文件已变化，请重新核对后重试。"
	case errors.Is(err, syncremote.ErrUnavailable):
		return "无法连接同步服务，请检查网络或稍后重试。"
	case errors.Is(err, context.DeadlineExceeded):
		return "同步操作超时，请检查网络和本机状态后重试。"
	case errors.Is(err, context.Canceled):
		return "操作已取消。"
	case errors.Is(err, synccredential.ErrInvalidInput):
		return "访问凭据格式无效或超过 2560 字节"
	case errors.Is(err, ErrPreferenceBusy):
		return "目标操作尚未结束，请稍后重试"
	case errors.Is(err, syncprofile.ErrInvalidTarget):
		return "目标信息无效，请检查 HTTPS 地址和仓库参数"
	case errors.Is(err, syncprofile.ErrUnsupportedPlatform):
		return "当前平台暂不支持同步目标"
	case errors.Is(err, syncprofile.ErrChanged):
		return "目标配置已变化，重启应用后重新核对"
	case errors.Is(err, syncprofile.ErrCredential):
		return "无法确认本机凭据状态；目标和恢复记录保留，请重试"
	case errors.Is(err, syncprofile.ErrExists):
		return "已有目标配置无法覆盖；请核对当前设置"
	default:
		return "操作未完成，已停止修改；请重启后核对目标和凭据"
	}
}

func syncRemoteHTTPStatusDetails(err error) string {
	var responseError *syncremote.HTTPStatusError
	if !errors.As(err, &responseError) {
		return ""
	}
	details := fmt.Sprintf("（HTTP %d", responseError.StatusCode)
	if responseError.RequestID != "" {
		details += "，GitHub 请求 ID " + responseError.RequestID
	}
	return details + "）"
}
