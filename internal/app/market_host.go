package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// 市场固定提示不包含下载地址、缓存路径或底层错误文本。
const (
	marketMessageDownloadFailed = "无法下载插件包，请检查网络后重试"
	marketMessageInvalidCatalog = "插件目录内容无效，请稍后重试"
	marketMessageOffline        = "无法连接插件目录，请检查网络后重试"
	marketMessageInvalidCached  = "插件目录内容无效，已显示上次缓存"
	marketMessageOfflineCached  = "无法连接插件目录，已显示上次缓存"
)

// marketSession 管理官方目录刷新与安装包下载；网络与磁盘工作不占用图线程。
//
// 它只保存缓存路径和临时下载目录，不持有安装会话或插件运行资源；所有
// goroutine 都受应用根 context 与会话取消约束，退出时清理本次下载目录。
type marketSession struct {
	ctx     context.Context
	cancel  context.CancelFunc
	cx      *core.Scope
	client  *market.Client
	prepare func(filename, expectedID, expectedVersion string) error
	notice  *core.Signal[string]
	state   *core.Signal[*settingsview.MarketState]

	refreshing atomic.Bool
	installing atomic.Bool

	tempMu sync.Mutex
	temps  []string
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
		ctx:     sessionCtx,
		cancel:  cancel,
		cx:      cx,
		prepare: prepare,
		notice:  notice,
	}
	var cache *market.Cache
	if dir := cx.CacheDir(); dir != "" {
		cache = &market.Cache{Path: filepath.Join(dir, "market", "catalog.json")}
	}
	session.client = &market.Client{CatalogURL: catalogURL, ReleaseBaseURL: releaseBaseURL, Cache: cache}
	session.state = core.NewSignal(cx, &settingsview.MarketState{})
	if cache != nil {
		if snapshot, ok, err := session.client.LastCache(); err == nil && ok {
			state := marketSnapshotState(snapshot, nil)
			session.state.Set(&state)
		}
	}
	cx.Cleanup(session.close)

	return session
}

// options 返回设置页使用的只读快照与动作。
func (session *marketSession) options() settingsview.MarketViewOptions {
	return settingsview.MarketViewOptions{
		State:   func() settingsview.MarketState { return session.state.Get().Clone() },
		Refresh: session.refresh,
		Install: session.install,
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
	if session == nil || !session.refreshing.CompareAndSwap(false, true) {
		return
	}
	if session.installing.Load() {
		session.refreshing.Store(false)

		return
	}
	session.updateState(func(state *settingsview.MarketState) {
		state.Loading = true
		state.Error = ""
	})
	go func() {
		snapshot, err := session.client.Refresh(session.ctx)
		session.cx.Post(func() {
			session.refreshing.Store(false)
			if session.cx.Disposed() {
				return
			}
			next := marketSnapshotState(snapshot, err)
			next.Installing = session.state.Get().Installing
			session.state.Set(&next)
		})
	}()
}

// install 下载用户选择的条目并交给现有安装器预览；失败使用固定中文提示。
func (session *marketSession) install(entry market.Entry) {
	if session == nil || session.prepare == nil || !session.installing.CompareAndSwap(false, true) {
		return
	}
	session.updateState(func(state *settingsview.MarketState) {
		state.Installing = entry.ID
		state.Error = ""
	})
	go func() {
		dir, err := os.MkdirTemp("", "nspark-market-")
		var downloadErr, prepareErr error
		if err != nil {
			downloadErr = err
		} else {
			session.trackTemp(dir)
			path, err := session.client.Download(session.ctx, entry, dir)
			if err != nil {
				downloadErr = err
			} else {
				// 目录条目的 ID/版本必须与包内清单一致，安装器在预览发布前核对。
				prepareErr = session.prepare(path, entry.ID, entry.Version)
			}
		}
		session.cx.Post(func() {
			session.installing.Store(false)
			if session.cx.Disposed() {
				return
			}
			session.updateState(func(state *settingsview.MarketState) {
				state.Installing = ""
				if downloadErr != nil {
					state.Error = marketMessageDownloadFailed
				}
			})
			if prepareErr != nil && session.notice != nil {
				// 安装器错误沿用既有固定文案，不把下载地址或路径交给界面。
				session.notice.Set(installflow.ErrorMessage(prepareErr))
			}
		})
	}()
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
		if errors.Is(err, market.ErrInvalidCatalog) {
			state.Error = marketMessageInvalidCached
		} else {
			state.Error = marketMessageOfflineCached
		}
	default:
		if errors.Is(err, market.ErrInvalidCatalog) {
			state.Error = marketMessageInvalidCatalog
		} else {
			state.Error = marketMessageOffline
		}
	}

	return state
}

// trackTemp 登记本次下载目录，退出时统一清理。
func (session *marketSession) trackTemp(dir string) {
	session.tempMu.Lock()
	session.temps = append(session.temps, dir)
	session.tempMu.Unlock()
}

// close 取消网络请求并清理本次下载目录；缓存文件保留给下次启动。
func (session *marketSession) close() {
	if session == nil {
		return
	}
	session.cancel()
	session.tempMu.Lock()
	temps := session.temps
	session.temps = nil
	session.tempMu.Unlock()
	for _, dir := range temps {
		_ = os.RemoveAll(dir)
	}
}
