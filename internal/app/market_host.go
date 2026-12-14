package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// 市场固定提示不包含下载地址、缓存路径或底层错误文本。
const (
	marketMessageDownloadFailed   = "无法下载插件包，请检查网络后重试"
	marketMessageInvalidCatalog   = "插件目录内容无效，请稍后重试"
	marketMessageOffline          = "无法连接插件目录，请检查网络后重试"
	marketMessageInvalidCached    = "插件目录内容无效，已显示上次缓存"
	marketMessageOfflineCached    = "无法连接插件目录，已显示上次缓存"
	marketMessageDiscoveryFailed  = "无法获取第三方插件发现结果"
	marketMessageDiscoveryInvalid = "第三方插件目录不完整或内容无效，请稍后重试"
	marketMessageDiscoveryLimited = "GitHub 已限制第三方插件查询，请稍后重试"
	marketMessageCatalogLimited   = "插件目录请求已达频率上限，请稍后重试"
	marketMessageLimitedCached    = "插件目录请求已达频率上限，已显示上次缓存"
	marketMessageDownloadLimited  = "插件包下载请求已达频率上限，请稍后重试"

	marketIconCacheBytes = 8 << 20
)

// marketSession 管理官方目录刷新与安装包下载；网络与磁盘工作不占用图线程。
//
// 图线程保留两个来源的最近快照，后台任务共享应用根 context，退出时清理本次下载目录。
type marketSession struct {
	ctx           context.Context
	cancel        context.CancelFunc
	cx            *core.Scope
	client        *market.Client
	official      market.Snapshot
	thirdParty    market.Snapshot
	prepare       func(filename, expectedID, expectedVersion string) error
	prepareSource func(filename, expectedID, expectedVersion string, source catalog.Source) error
	notice        *core.Signal[string]
	state         *core.Signal[*settingsview.MarketState]

	refreshing atomic.Bool
	installing atomic.Bool
	workers    sync.WaitGroup

	tempMu sync.Mutex
	temps  []string
	// 图标只缓存规范化的小尺寸 PNG；界面重绘不重复读取同一远程图标。
	iconMu           sync.Mutex
	icons            map[string]string
	iconBytes        int
	iconSlots        chan struct{}
	iconSingleflight map[string]*marketIconRequest
}

type marketIconRequest struct {
	done chan struct{}
	data string
	err  error
}

// newMarketSession 创建市场会话并读取最近缓存。
//
// catalogURL 为空时使用官方目录，releaseBaseURL 为空时从 GitHub 下载资产；
// 两者都只用于组合根与测试注入，生产入口不暴露给用户。
func newMarketSession(ctx context.Context, cx *core.Scope, catalogURL, releaseBaseURL string,
	prepare func(filename, expectedID, expectedVersion string) error, notice *core.Signal[string],
) *marketSession {
	if ctx == nil {
		ctx = context.Background()
	}
	if catalogURL == "" {
		catalogURL = market.DefaultCatalogURL
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	session := &marketSession{
		ctx:       sessionCtx,
		cancel:    cancel,
		cx:        cx,
		prepare:   prepare,
		notice:    notice,
		iconSlots: make(chan struct{}, 2),
	}
	var cache *market.Cache
	var thirdPartyCache *market.Cache
	if dir := cx.CacheDir(); dir != "" {
		marketDir := filepath.Join(dir, "market")
		cache = &market.Cache{Path: filepath.Join(marketDir, "catalog.json"), ExpectedSource: market.SourceOfficial}
		thirdPartyCache = &market.Cache{Path: filepath.Join(marketDir, "third-party.json"), ExpectedSource: market.SourceThirdParty}
	}
	session.client = &market.Client{CatalogURL: catalogURL, ReleaseBaseURL: releaseBaseURL, Cache: cache, ThirdPartyCache: thirdPartyCache}
	if snapshot, ok, err := session.client.LastCache(); err == nil && ok {
		session.official = snapshot
	}
	if thirdPartyCache != nil {
		if snapshot, err := thirdPartyCache.Load(); err == nil {
			session.thirdParty = snapshot
		}
	}
	session.state = core.NewSignal(cx, &settingsview.MarketState{
		Entries:             market.MergeSnapshots(session.official, session.thirdParty).Plugins,
		FetchedAt:           session.official.FetchedAt,
		Cached:              session.official.FetchedAt != "",
		ThirdPartyFetchedAt: session.thirdParty.FetchedAt,
		ThirdPartyCached:    session.thirdParty.FetchedAt != "",
	})
	cx.Cleanup(session.close)

	return session
}

// options 返回设置页使用的只读快照与动作。
func (session *marketSession) options() settingsview.MarketViewOptions {
	return settingsview.MarketViewOptions{
		State:    func() settingsview.MarketState { return session.state.Get().Clone() },
		Refresh:  session.refresh,
		Install:  session.install,
		LoadIcon: session.loadIcon,
		OpenURL:  func(url string) { session.cx.OpenURL(url, nil) },
	}
}

// updateState 在调用方已克隆的状态上写入信号，避免共享条目切片。
func (session *marketSession) updateState(change func(*settingsview.MarketState)) {
	current := session.state.Get().Clone()
	change(&current)
	session.state.Set(&current)
}

// startupRefresh 仅在设置允许时后台刷新目录；enabled 为 nil 时视为允许。
// 关闭自动检查时不发起网络请求，手动打开市场仍可刷新。
func (session *marketSession) startupRefresh(enabled func() bool) {
	if session == nil {
		return
	}
	if enabled != nil && !enabled() {
		return
	}
	session.refresh()
}

// refresh 在后台拉取目录；已有刷新或下载进行时忽略重复请求。
func (session *marketSession) refresh() {
	if session == nil || session.ctx.Err() != nil || !session.refreshing.CompareAndSwap(false, true) {
		return
	}
	if session.installing.Load() {
		session.refreshing.Store(false)

		return
	}
	session.updateState(func(state *settingsview.MarketState) {
		state.Loading = true
		state.ThirdPartyLoading = true
		state.Error = ""
		state.ThirdPartyError = ""
		state.DownloadError = ""
		state.DownloadErrorID = ""
	})
	session.workers.Go(func() {
		snapshot, err := session.client.Refresh(session.ctx)
		session.publishRefresh(market.SourceOfficial, snapshot, err)
	})
	session.workers.Go(func() {
		snapshot, err := session.client.DiscoverThirdParty(session.ctx)
		session.publishRefresh(market.SourceThirdParty, snapshot, err)
	})
}

// 两份原始目录只在图线程替换，保留被官方同 ID 条目暂时遮住的社区结果。
// 刷新失败时沿用最近一次有效快照，包括磁盘缓存写入失败时仍可用的内存副本。
func (session *marketSession) publishRefresh(source string, snapshot market.Snapshot, err error) {
	if session.ctx.Err() != nil {
		return
	}
	session.cx.Post(func() {
		if session.ctx.Err() != nil || session.cx.Disposed() {
			return
		}
		next := *session.state.Get()
		if source == market.SourceOfficial {
			if err == nil || session.official.FetchedAt == "" {
				session.official = snapshot
			}
			official := marketSnapshotState(session.official, err)
			next.Loading = false
			next.FetchedAt, next.Cached, next.Error = official.FetchedAt, official.Cached, official.Error
		} else {
			switch {
			case err == nil:
				session.thirdParty = snapshot
			case errors.Is(err, market.ErrRateLimited):
				next.ThirdPartyError = marketMessageDiscoveryLimited
			case errors.Is(err, market.ErrInvalidCatalog):
				next.ThirdPartyError = marketMessageDiscoveryInvalid
			default:
				next.ThirdPartyError = marketMessageDiscoveryFailed
			}
			next.ThirdPartyLoading = false
			next.ThirdPartyFetchedAt = session.thirdParty.FetchedAt
			next.ThirdPartyCached = err != nil && next.ThirdPartyFetchedAt != ""
		}
		next.Entries = market.MergeSnapshots(session.official, session.thirdParty).Plugins
		session.refreshing.Store(next.Refreshing())
		session.state.Set(&next)
	})
}

// install 下载用户选择的条目并交给现有安装器预览；失败使用固定中文提示。
func (session *marketSession) install(entry market.Entry) {
	if session == nil || session.ctx.Err() != nil || session.refreshing.Load() || !entry.SupportsPlatform("windows") ||
		(session.prepare == nil && session.prepareSource == nil) || !session.installing.CompareAndSwap(false, true) {
		return
	}
	session.updateState(func(state *settingsview.MarketState) {
		state.Installing = entry.ID
		state.DownloadError = ""
		state.DownloadErrorID = ""
	})
	session.workers.Go(func() {
		dir, err := os.MkdirTemp("", "nspark-market-")
		var downloadErr, prepareErr error
		if err != nil {
			downloadErr = err
		} else {
			path, err := session.client.Download(session.ctx, entry, dir)
			if err != nil {
				downloadErr = err
			} else if session.ctx.Err() != nil {
				downloadErr = session.ctx.Err()
			} else {
				// 目录条目的 ID/版本必须与包内清单一致，安装器在预览发布前核对。
				if session.prepareSource != nil {
					prepareErr = session.prepareSource(path, entry.ID, entry.Version, marketEntrySource(entry))
				} else {
					prepareErr = session.prepare(path, entry.ID, entry.Version)
				}
			}
			// 安装器受理后还要异步读取包，未受理的目录可立即清理。
			if downloadErr == nil && prepareErr == nil {
				session.trackTemp(dir)
			} else if err := os.RemoveAll(dir); err != nil {
				session.trackTemp(dir)
			}
		}
		if session.ctx.Err() != nil {
			session.installing.Store(false)
			return
		}
		session.cx.Post(func() {
			session.installing.Store(false)
			if session.ctx.Err() != nil || session.cx.Disposed() {
				return
			}
			message := ""
			switch {
			case errors.Is(downloadErr, market.ErrRateLimited):
				message = marketMessageDownloadLimited
			case errors.Is(downloadErr, market.ErrInvalidCatalog):
				message = marketMessageInvalidCatalog
			case downloadErr != nil:
				message = marketMessageDownloadFailed
			case prepareErr != nil:
				message = installflow.ErrorMessage(prepareErr)
			}
			session.updateState(func(state *settingsview.MarketState) {
				state.Installing = ""
				if message != "" {
					state.DownloadErrorID, state.DownloadError = entry.ID, message
				}
			})
			if session.notice != nil && message != "" {
				session.notice.Set(message)
			}
		})
	})
}

// marketEntrySource 把客户端已确认的市场来源转换为安装记录来源。
// 仓库地址来自受检目录/发现结果，包内清单不能覆盖这个值。
func marketEntrySource(entry market.Entry) catalog.Source {
	kind := catalog.SourceThirdParty
	if entry.Source == market.SourceOfficial {
		kind = catalog.SourceOfficial
	}
	return catalog.Source{Kind: kind, Name: entry.Repository}
}

// marketSnapshotState 把目录快照与刷新错误转换成界面状态。
func marketSnapshotState(snapshot market.Snapshot, err error) settingsview.MarketState {
	state := settingsview.MarketState{
		Entries:   snapshot.Plugins,
		FetchedAt: snapshot.FetchedAt,
	}
	switch {
	case err == nil:
	case snapshot.FetchedAt != "":
		state.Cached = true
		switch {
		case errors.Is(err, market.ErrRateLimited):
			state.Error = marketMessageLimitedCached
		case errors.Is(err, market.ErrInvalidCatalog):
			state.Error = marketMessageInvalidCached
		default:
			state.Error = marketMessageOfflineCached
		}
	default:
		switch {
		case errors.Is(err, market.ErrRateLimited):
			state.Error = marketMessageCatalogLimited
		case errors.Is(err, market.ErrInvalidCatalog):
			state.Error = marketMessageInvalidCatalog
		default:
			state.Error = marketMessageOffline
		}
	}

	return state
}

// loadIcon 从界面 Resource 的后台任务调用，缓存与同 URL 合并均不占网络槽位。
func (session *marketSession) loadIcon(ctx context.Context, endpoint string, _ core.ResourceInfo) (string, error) {
	if ctx == nil {
		ctx = session.ctx
	}
	if err := session.iconContextErr(ctx); err != nil {
		return "", err
	}

	session.iconMu.Lock()
	if err := session.iconContextErr(ctx); err != nil {
		session.iconMu.Unlock()
		return "", err
	}
	if cached, ok := session.icons[endpoint]; ok {
		session.iconMu.Unlock()
		return cached, nil
	}
	if pending := session.iconSingleflight[endpoint]; pending != nil {
		session.iconMu.Unlock()
		return session.waitForIcon(ctx, pending)
	}
	request := &marketIconRequest{done: make(chan struct{})}
	if session.iconSingleflight == nil {
		session.iconSingleflight = make(map[string]*marketIconRequest)
	}
	session.iconSingleflight[endpoint] = request
	session.iconMu.Unlock()

	// 发起者的 Resource 取消会结束共享任务；等待者取消只结束自己的等待。
	icon, err := session.loadIconRemote(ctx, endpoint)
	session.iconMu.Lock()
	defer session.iconMu.Unlock()
	if session.iconSingleflight[endpoint] != request {
		// close 已发布取消结果，不能再次关闭通知或重新写入缓存。
		return request.data, request.err
	}
	if contextErr := session.iconContextErr(ctx); contextErr != nil {
		icon, err = "", contextErr
	}
	entryBytes := len(endpoint) + len(icon)
	if err == nil && entryBytes <= marketIconCacheBytes {
		// 键和值都计入 8 MiB 预算；溢出时释放旧缓存，不保留无限目录历史。
		if session.iconBytes+entryBytes > marketIconCacheBytes {
			session.icons = nil
			session.iconBytes = 0
		}
		if session.icons == nil {
			session.icons = make(map[string]string)
		}
		session.icons[endpoint] = icon
		session.iconBytes += entryBytes
	}
	request.data, request.err = icon, err
	delete(session.iconSingleflight, endpoint)
	close(request.done)
	return icon, err
}

// waitForIcon 独立响应页面与会话取消，不取消发起者的网络请求。
func (session *marketSession) waitForIcon(ctx context.Context, request *marketIconRequest) (string, error) {
	select {
	case <-request.done:
		if err := session.iconContextErr(ctx); err != nil {
			return "", err
		}
		return request.data, request.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-session.ctx.Done():
		return "", session.ctx.Err()
	}
}

// loadIconRemote 只在实际加载处获取一次槽位，同时保留 Resource 的 deadline 和 values。
func (session *marketSession) loadIconRemote(ctx context.Context, endpoint string) (string, error) {
	if err := session.iconContextErr(ctx); err != nil {
		return "", err
	}
	select {
	case session.iconSlots <- struct{}{}:
		defer func() { <-session.iconSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	case <-session.ctx.Done():
		return "", session.ctx.Err()
	}
	if err := session.iconContextErr(ctx); err != nil {
		return "", err
	}

	requestCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(session.ctx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	if err := session.iconContextErr(ctx); err != nil {
		return "", err
	}
	return session.client.LoadIcon(requestCtx, endpoint)
}

func (session *marketSession) iconContextErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return session.ctx.Err()
}

// trackTemp 登记本次下载目录，退出时统一清理。
func (session *marketSession) trackTemp(dir string) {
	session.tempMu.Lock()
	session.temps = append(session.temps, dir)
	session.tempMu.Unlock()
}

// stop 与刷新、安装入口均由图线程调用。后台任务只投递结果，不等待图线程回调。
func (session *marketSession) stop() {
	session.cancel()
	session.workers.Wait()
	session.refreshing.Store(false)
}

// close 在安装器释放源文件后清理本次下载目录，缓存文件保留给下次启动。
func (session *marketSession) close() {
	if session == nil {
		return
	}
	session.stop()
	session.iconMu.Lock()
	clear(session.icons)
	session.icons = nil
	session.iconBytes = 0
	for _, request := range session.iconSingleflight {
		request.err = session.ctx.Err()
		close(request.done)
	}
	session.iconSingleflight = nil
	session.iconMu.Unlock()
	session.tempMu.Lock()
	temps := session.temps
	session.temps = nil
	session.tempMu.Unlock()
	for _, dir := range temps {
		_ = os.RemoveAll(dir)
	}
}
