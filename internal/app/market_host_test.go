package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// marketTestCatalog 是一份通过市场校验的最小官方目录。
const marketTestCatalog = `{
	"formatVersion": 1,
	"plugins": [{
		"id": "dev.example.nspark-playground",
		"name": "NSpark 插件测试台",
		"repository": "nspark-app/plugins",
		"release": {"tag": "v0.1.3", "asset": "nspark-plugin-example.nspp"},
		"version": "0.1.3",
		"platforms": ["windows"],
		"updatedAt": "2026-12-09T12:01:31Z"
	}]
}`

// marketTestAssetPath 是目录条目对应的 Release 资产路径。
const marketTestAssetPath = "/nspark-app/plugins/releases/download/v0.1.3/nspark-plugin-example.nspp"

// startMarketSessionTest 在应用图中创建市场会话，目录与资产都由本地服务器提供。
func startMarketSessionTest(t *testing.T, catalog, asset []byte,
	prepare func(path, expectedID, expectedVersion string) error,
) (*nsgotest.App, *marketSession, *core.Signal[string]) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/catalog.json":
			writer.Write(catalog)
		case strings.HasPrefix(request.URL.Path, "/search/repositories"):
			writer.Write([]byte(`{"items":[]}`))
		case request.URL.Path == marketTestAssetPath:
			writer.Write(asset)
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)

	var session *marketSession
	var notice *core.Signal[string]
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		notice = core.NewSignal(cx, "")
		session = newMarketSession(context.Background(), cx, server.URL+"/catalog.json", server.URL, prepare, notice)
		session.client.ThirdPartySearchURL = server.URL + "/search/repositories"
	}, testDesktopEnvironment())

	return app, session, notice
}

// marketSessionState 在图线程读取当前市场状态快照。
func marketSessionState(t *testing.T, app *nsgotest.App, session *marketSession) marketSnapshot {
	t.Helper()
	var state marketSnapshot
	app.Post(func() {
		current := session.state.Get()
		state.entries = len(current.Entries)
		state.installing = current.Installing
		state.err = current.Error
		state.downloadErr = current.DownloadError
		state.fetchedAt = current.FetchedAt
	})
	app.Settle()

	return state
}

// marketSnapshot 是测试侧的最小只读拷贝，避免持有信号内部指针。
type marketSnapshot struct {
	entries     int
	installing  string
	err         string
	downloadErr string
	fetchedAt   string
}

func waitMarketRefresh(test *testing.T, app *nsgotest.App, session *marketSession) settingsview.MarketState {
	test.Helper()
	var state settingsview.MarketState
	app.WaitUntil(3*time.Second, func() bool {
		app.Post(func() { state = session.options().State() })
		app.Settle()
		return !state.Refreshing()
	})
	return state
}

func TestMarketRefreshPublishesEachSourceIndependently(test *testing.T) {
	for _, slowPath := range []string{"/catalog.json", "/search"} {
		test.Run(strings.TrimPrefix(slowPath, "/"), func(test *testing.T) {
			release := make(chan struct{})
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path == slowPath {
					requests.Add(1)
					select {
					case <-release:
					case <-request.Context().Done():
						return
					}
				}
				switch request.URL.Path {
				case "/catalog.json":
					writer.Write([]byte(marketTestCatalog))
				case "/search":
					writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
				case "/community/example/HEAD/README.md":
					fmt.Fprint(writer, "```nspark-plugin\n"+`{"format":"nspark-plugin","formatVersion":1,"id":"dev.example.nspark-playground","name":"社区插件","releaseAsset":"community.nspp"}`+"\n```\n")
				case "/repos/community/example/releases":
					writer.Write([]byte(`[{"tag_name":"v1.0.0","published_at":"2026-12-10T00:00:00Z","assets":[{"name":"community.nspp"}]}]`))
				default:
					http.NotFound(writer, request)
				}
			}))
			test.Cleanup(server.Close)
			var session *marketSession
			app := nsgotest.StartApp(test, func(scope *core.Scope) {
				session = newMarketSession(test.Context(), scope, server.URL+"/catalog.json", server.URL,
					func(_, _, _ string) error { return nil }, nil)
				session.client.ThirdPartySearchURL = server.URL + "/search"
				session.client.ThirdPartyRawBaseURL = server.URL
				session.client.GitHubAPIBaseURL = server.URL
			}, testDesktopEnvironment())
			app.Post(session.refresh)
			var partial settingsview.MarketState
			app.WaitUntil(3*time.Second, func() bool {
				app.Post(func() { partial = session.options().State() })
				app.Settle()
				return partial.Loading != partial.ThirdPartyLoading && requests.Load() == 1
			})
			waitingOfficial := slowPath == "/catalog.json"
			wantSource := market.SourceOfficial
			if waitingOfficial {
				wantSource = market.SourceThirdParty
			}
			if len(partial.Entries) != 1 || partial.Entries[0].Source != wantSource || partial.Loading != waitingOfficial ||
				(partial.FetchedAt == "") != waitingOfficial || (partial.ThirdPartyFetchedAt != "") != waitingOfficial {
				test.Fatalf("首个目录返回后状态错误：%+v", partial)
			}
			app.Post(func() {
				session.refresh()
				session.install(partial.Entries[0])
			})
			app.Settle()
			if !session.refreshing.Load() || session.installing.Load() {
				test.Fatal("目录合并完成前不应开放下载")
			}
			close(release)
			final := waitMarketRefresh(test, app, session)
			if len(final.Entries) != 1 || final.Entries[0].Source != market.SourceOfficial || final.Entries[0].Version != "0.1.3" ||
				final.FetchedAt == "" || final.ThirdPartyFetchedAt == "" || requests.Load() != 1 || session.refreshing.Load() {
				test.Fatalf("合并同 ID 条目后未优先保留官方来源：%+v", final)
			}
		})
	}
}

func TestMarketRefreshRetainsMemorySnapshotsWithoutDiskCache(test *testing.T) {
	app, session, _ := startMarketSessionTest(test, []byte(marketTestCatalog), nil, nil)
	app.Post(func() {
		session.client.Cache = nil
		session.client.ThirdPartyCache = nil
		session.refresh()
	})
	first := waitMarketRefresh(test, app, session)
	if len(first.Entries) != 1 || first.FetchedAt == "" || first.ThirdPartyFetchedAt == "" || first.Cached || first.ThirdPartyCached {
		test.Fatalf("首次刷新状态错误：%+v", first)
	}
	app.Post(func() {
		session.client.CatalogURL += "/missing"
		session.client.ThirdPartySearchURL = session.client.CatalogURL
		session.refresh()
	})
	offline := waitMarketRefresh(test, app, session)
	if len(offline.Entries) != 1 || offline.Entries[0].ID != first.Entries[0].ID || !offline.Cached || !offline.ThirdPartyCached ||
		offline.FetchedAt != first.FetchedAt || offline.ThirdPartyFetchedAt != first.ThirdPartyFetchedAt ||
		offline.Error != marketMessageOfflineCached || offline.ThirdPartyError != marketMessageDiscoveryFailed {
		test.Fatalf("断网后丢失了最近目录、时间或错误提示：%+v", offline)
	}
}

func TestMarketSessionRefreshesAndDownloads(t *testing.T) {
	payload := []byte("fake-nspark-package")
	var preparedMu sync.Mutex
	var preparedPayload string
	var prepared bool
	app, session, notice := startMarketSessionTest(t, []byte(marketTestCatalog), payload,
		func(path, expectedID, expectedVersion string) error {
			if expectedID != "dev.example.nspark-playground" || expectedVersion != "0.1.3" {
				return errors.New("unexpected identity")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			preparedMu.Lock()
			preparedPayload, prepared = string(data), true
			preparedMu.Unlock()

			return nil
		})
	app.Post(session.refresh)
	waitMarketRefresh(t, app, session)
	state := marketSessionState(t, app, session)
	if state.fetchedAt == "" || state.err != "" {
		t.Fatalf("刷新后状态 = %+v", state)
	}

	app.Post(func() { session.install(session.state.Get().Entries[0]) })
	// headless 引擎需要测试继续驱动应用，后台下载协程才会推进。
	app.WaitUntil(3*time.Second, func() bool {
		preparedMu.Lock()
		defer preparedMu.Unlock()

		return prepared
	})
	preparedMu.Lock()
	got := preparedPayload
	preparedMu.Unlock()
	if got != string(payload) {
		t.Fatalf("安装器收到 %q，期望 %q", got, payload)
	}
	app.WaitUntil(3*time.Second, func() bool {
		return marketSessionState(t, app, session).installing == ""
	})
	var noticeText string
	app.Post(func() { noticeText = notice.Get() })
	app.Settle()
	if noticeText != "" {
		t.Fatalf("成功的下载流程写入了插件提示：%q", noticeText)
	}
}

func TestMarketSessionPassesOfficialRepositoryToInstaller(test *testing.T) {
	prepared := make(chan catalog.Source, 1)
	app, session, _ := startMarketSessionTest(test, []byte(marketTestCatalog), []byte("package"), nil)
	app.Post(func() {
		session.prepareSource = func(_, _, _ string, source catalog.Source) error {
			prepared <- source
			return nil
		}
		session.refresh()
	})
	waitMarketRefresh(test, app, session)
	app.Post(func() { session.install(session.options().State().Entries[0]) })
	app.WaitUntil(3*time.Second, func() bool { return len(prepared) != 0 })
	want := catalog.Source{Kind: catalog.SourceOfficial, Name: "nspark-app/plugins"}
	if got := <-prepared; got != want {
		test.Fatalf("安装预览来源 = %+v，期望 %+v", got, want)
	}
}

func TestMarketSessionReportsDownloadFailure(t *testing.T) {
	app, session, _ := startMarketSessionTest(t, []byte(marketTestCatalog), []byte("payload"),
		func(string, string, string) error { return nil })
	// 服务器不提供资产路径，下载应失败并保留固定中文提示。
	app.Post(session.refresh)
	waitMarketRefresh(t, app, session)
	app.Post(func() {
		entry := session.state.Get().Entries[0]
		entry.Release.Tag = "v9.9.9"
		session.install(entry)
	})
	app.WaitUntil(3*time.Second, func() bool {
		state := marketSessionState(t, app, session)
		return state.installing == "" && state.downloadErr != ""
	})
	if state := marketSessionState(t, app, session); state.downloadErr != marketMessageDownloadFailed || state.err != "" {
		t.Fatalf("下载失败提示 = %q，目录错误 = %q", state.downloadErr, state.err)
	}
}

func TestMarketSessionDownloadDirectoryLifetime(test *testing.T) {
	for _, scenario := range []string{"accepted", "rejected"} {
		test.Run(scenario, func(test *testing.T) {
			paths := make(chan string, 1)
			app, session, _ := startMarketSessionTest(test, []byte(marketTestCatalog), []byte("fixture"),
				func(path, _, _ string) error {
					paths <- path
					if scenario == "rejected" {
						return errors.New("preview rejected")
					}
					return nil
				})
			app.Post(session.refresh)
			waitMarketRefresh(test, app, session)
			app.Post(func() { session.install(session.options().State().Entries[0]) })
			app.WaitUntil(3*time.Second, func() bool {
				return len(paths) != 0 && marketSessionState(test, app, session).installing == ""
			})
			path := <-paths
			app.Post(session.stop)
			app.Settle()
			if scenario == "accepted" {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "fixture" {
					test.Fatalf("安装器释放前已清理源包: %v", err)
				}
			} else if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
				test.Fatalf("安装器拒绝后仍保留下载目录: %v", err)
			}
			app.Post(session.close)
			app.Settle()
			if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
				test.Fatalf("会话关闭后仍保留下载目录: %v", err)
			}
		})
	}
}

func TestMarketDownloadLimitKeepsCatalogErrors(test *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Retry-After", "60")
		http.Error(writer, "internal details", http.StatusTooManyRequests)
	}))
	defer server.Close()
	app, session, notice := startMarketSessionTest(test, []byte(marketTestCatalog), nil, func(string, string, string) error {
		test.Error("限流时不应进入安装预览")
		return nil
	})
	catalog, err := market.ParseCatalog([]byte(marketTestCatalog))
	if err != nil {
		test.Fatal(err)
	}
	entry := catalog.Plugins[0]
	app.Post(func() {
		session.client.ReleaseBaseURL = server.URL
		session.state.Set(&settingsview.MarketState{Entries: catalog.Plugins, Error: marketMessageOfflineCached, Cached: true})
		session.install(entry)
	})
	app.WaitUntil(3*time.Second, func() bool { return marketSessionState(test, app, session).downloadErr != "" })
	var state settingsview.MarketState
	var message string
	app.Post(func() {
		state = session.options().State()
		message = notice.Get()
	})
	app.Settle()
	if state.DownloadErrorID != entry.ID || state.DownloadError != marketMessageDownloadLimited || message != state.DownloadError ||
		!state.Cached || state.Error != marketMessageOfflineCached || requests.Load() != 1 {
		test.Fatalf("下载限流提示覆盖目录状态或未通知已安装页：%+v %q", state, message)
	}
}

type pendingMarketRequests struct {
	started chan struct{}
	ended   atomic.Int32
}

func (requests *pendingMarketRequests) Do(request *http.Request) (*http.Response, error) {
	requests.started <- struct{}{}
	<-request.Context().Done()
	requests.ended.Add(1)
	return nil, request.Context().Err()
}

func TestMarketSessionCloseDrainsRequests(test *testing.T) {
	for _, scenario := range []string{"refresh", "download"} {
		test.Run(scenario, func(test *testing.T) {
			var prepared atomic.Bool
			app, session, _ := startMarketSessionTest(test, nil, nil, func(_, _, _ string) error {
				prepared.Store(true)
				return nil
			})
			catalog, err := market.ParseCatalog([]byte(marketTestCatalog))
			if err != nil {
				test.Fatal(err)
			}
			requests := &pendingMarketRequests{started: make(chan struct{}, 4)}
			want := 2
			if scenario == "download" {
				want = 1
			}
			app.Post(func() {
				session.client.HTTPClient = requests
				if scenario == "download" {
					session.install(catalog.Plugins[0])
				} else {
					session.refresh()
				}
			})
			app.WaitUntil(3*time.Second, func() bool { return len(requests.started) == want })
			var drained int32
			app.Post(func() {
				session.close()
				drained = requests.ended.Load()
				session.refresh()
				session.install(catalog.Plugins[0])
				session.close()
			})
			app.Settle()
			if int(drained) != want || len(requests.started) != want || prepared.Load() ||
				session.refreshing.Load() || session.installing.Load() || len(session.temps) != 0 {
				test.Fatalf("退出后任务未清理或再次启动，完成 %d，启动 %d", drained, len(requests.started))
			}
		})
	}
}

func TestMarketEntrySourcePreservesOrigin(t *testing.T) {
	for _, test := range []struct {
		name   string
		origin string
		want   catalog.Source
	}{
		{name: "official", origin: market.SourceOfficial, want: catalog.Source{Kind: catalog.SourceOfficial, Name: "nspark-app/plugins"}},
		{name: "third-party", origin: market.SourceThirdParty, want: catalog.Source{Kind: catalog.SourceThirdParty, Name: "community/example"}},
		{name: "unknown is unverified", origin: "", want: catalog.Source{Kind: catalog.SourceThirdParty, Name: "community/example"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := test.want.Name
			got := marketEntrySource(market.Entry{
				Repository: repository,
				Source:     test.origin,
			})
			if got != test.want {
				t.Fatalf("marketEntrySource() = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestMarketStartupRefreshHonorsSetting 验证关闭自动检查时不发起目录请求。
func TestMarketStartupRefreshHonorsSetting(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/catalog.json" {
			requests.Add(1)
			writer.Write([]byte(marketTestCatalog))

			return
		}
		http.NotFound(writer, request)
	}))
	defer server.Close()

	var session *marketSession
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		session = newMarketSession(context.Background(), cx, server.URL+"/catalog.json", "",
			func(string, string, string) error { return nil }, core.NewSignal(cx, ""))
		session.client.ThirdPartySearchURL = server.URL + "/search/repositories"
	}, testDesktopEnvironment())

	app.Post(func() { session.startupRefresh(func() bool { return false }) })
	app.Settle()
	if requests.Load() != 0 || marketSessionState(t, app, session).entries != 0 {
		t.Fatalf("关闭自动检查仍发起了请求：requests=%d", requests.Load())
	}

	app.Post(func() { session.startupRefresh(func() bool { return true }) })
	app.WaitUntil(3*time.Second, func() bool {
		return marketSessionState(t, app, session).entries == 1
	})
	if requests.Load() == 0 {
		t.Fatal("开启自动检查后未请求目录")
	}
}

// TestMarketRefreshPreservesThirdPartyCacheOnDiscoveryFailure 验证限流时继续展示旧目录并提示缓存状态。
func TestMarketRefreshPreservesThirdPartyCacheOnDiscoveryFailure(t *testing.T) {
	metadata := `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.example","name":"社区插件","releaseAsset":"community.nspp"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/catalog.json":
			writer.Write([]byte(marketTestCatalog))
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprintf(writer, "```nspark-plugin\n%s\n```\n", metadata)
		case "/repos/community/example/releases":
			http.Error(writer, "rate limited", http.StatusTooManyRequests)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	oldSnapshot := market.Snapshot{
		Catalog: market.Catalog{
			FormatVersion: market.CatalogFormatVersion,
			Plugins: []market.Entry{{
				ID: "dev.community.cached", Name: "缓存插件", Repository: "community/cached",
				Release: market.Release{Tag: "v1.0.0", Asset: "cached.nspp"},
				Version: "1.0.0", UpdatedAt: "2026-12-09T00:00:00Z", Source: market.SourceThirdParty,
			}},
		},
		Source: market.SourceThirdParty, FetchedAt: "2026-12-09T00:00:00Z",
	}

	var session *marketSession
	var cache *market.Cache
	var setupErr error
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		cache = &market.Cache{Path: filepath.Join(cx.CacheDir(), "market", "third-party.json")}
		if setupErr = cache.Save(oldSnapshot); setupErr != nil {
			return
		}
		session = newMarketSession(context.Background(), cx, server.URL+"/catalog.json", "",
			func(string, string, string) error { return nil }, core.NewSignal(cx, ""))
		session.client.ThirdPartySearchURL = server.URL + "/search"
		session.client.ThirdPartyRawBaseURL = server.URL
		session.client.GitHubAPIBaseURL = server.URL
	}, testDesktopEnvironment())
	if setupErr != nil {
		t.Fatal(setupErr)
	}

	app.Post(session.refresh)
	state := waitMarketRefresh(t, app, session)
	if state.ThirdPartyError != marketMessageDiscoveryLimited || !state.ThirdPartyCached || state.ThirdPartyFetchedAt != oldSnapshot.FetchedAt {
		t.Fatalf("第三方发现失败状态未保留缓存提示：%+v", state)
	}
	if len(state.Entries) != 2 || state.Entries[1].ID != "dev.community.cached" {
		t.Fatalf("第三方缓存条目未合并：%+v", state.Entries)
	}
	got, err := cache.Load()
	if err != nil || got.FetchedAt != oldSnapshot.FetchedAt || len(got.Plugins) != 1 || got.Plugins[0].ID != "dev.community.cached" {
		t.Fatalf("第三方发现失败替换了磁盘缓存：snapshot=%+v err=%v", got, err)
	}
}

func TestMarketRefreshDiscoversThirdPartyWhenOfficialCatalogFails(t *testing.T) {
	metadata := `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.example","name":"社区插件","releaseAsset":"community.nspp"}`
	var catalogRequests atomic.Int32
	var discoveryRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/catalog.json":
			catalogRequests.Add(1)
			http.Error(writer, "catalog unavailable", http.StatusServiceUnavailable)
		case "/search":
			discoveryRequests.Add(1)
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprintf(writer, "```nspark-plugin\n%s\n```\n", metadata)
		case "/repos/community/example/releases":
			writer.Write([]byte(`[{"tag_name":"v1.0.0","published_at":"2026-12-10T00:00:00Z","assets":[{"name":"community.nspp"}]}]`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	var session *marketSession
	var setupErr error
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		catalog, err := market.ParseCatalog([]byte(marketTestCatalog))
		if err != nil {
			setupErr = err
			return
		}
		cache := &market.Cache{Path: filepath.Join(cx.CacheDir(), "market", "catalog.json")}
		setupErr = cache.Save(market.Snapshot{
			Catalog: catalog, Source: market.SourceOfficial, FetchedAt: "2026-12-09T00:00:00Z",
		})
		if setupErr != nil {
			return
		}
		session = newMarketSession(context.Background(), cx, server.URL+"/catalog.json", "",
			func(string, string, string) error { return nil }, core.NewSignal(cx, ""))
		session.client.ThirdPartySearchURL = server.URL + "/search"
		session.client.ThirdPartyRawBaseURL = server.URL
		session.client.GitHubAPIBaseURL = server.URL
	}, testDesktopEnvironment())
	if setupErr != nil {
		t.Fatal(setupErr)
	}

	var startup settingsview.MarketState
	app.Post(func() { startup = session.options().State() })
	app.Settle()
	if !startup.Cached || startup.FetchedAt != "2026-12-09T00:00:00Z" || startup.Error != "" {
		t.Fatalf("启动时未标注官方目录缓存：%+v", startup)
	}
	app.Post(session.refresh)
	state := waitMarketRefresh(t, app, session)
	if catalogRequests.Load() == 0 || discoveryRequests.Load() == 0 {
		t.Fatalf("两路目录请求没有独立执行：official=%d third-party=%d", catalogRequests.Load(), discoveryRequests.Load())
	}
	if len(state.Entries) != 2 || state.Error != marketMessageOfflineCached || state.ThirdPartyError != "" ||
		state.Entries[0].Source != market.SourceOfficial || state.Entries[1].Source != market.SourceThirdParty ||
		state.Entries[0].ID != "dev.example.nspark-playground" || state.Entries[1].ID != "dev.community.example" {
		t.Fatalf("官方目录失败后社区结果状态错误：%+v", state)
	}
}

// TestMarketSnapshotState 覆盖缓存与错误文案映射。
func TestMarketSnapshotState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		snapshot   market.Snapshot
		err        error
		wantCached bool
		wantError  string
	}{
		{name: "刷新成功", snapshot: market.Snapshot{FetchedAt: "2026-12-09T12:00:00Z"}},
		{
			name:       "网络失败回退缓存",
			snapshot:   market.Snapshot{FetchedAt: "2026-12-09T12:00:00Z"},
			err:        market.ErrFetch,
			wantCached: true,
			wantError:  marketMessageOfflineCached,
		},
		{
			name:       "目录损坏回退缓存",
			snapshot:   market.Snapshot{FetchedAt: "2026-12-09T12:00:00Z"},
			err:        market.ErrInvalidCatalog,
			wantCached: true,
			wantError:  marketMessageInvalidCached,
		},
		{name: "无缓存网络失败", err: market.ErrFetch, wantError: marketMessageOffline},
		{name: "无缓存目录损坏", err: market.ErrInvalidCatalog, wantError: marketMessageInvalidCatalog},
		{name: "无缓存限流", err: market.ErrRateLimited, wantError: marketMessageCatalogLimited},
		{name: "限流回退缓存", snapshot: market.Snapshot{FetchedAt: "2026-12-09T12:00:00Z"},
			err: errors.Join(market.ErrFetch, market.ErrRateLimited), wantCached: true, wantError: marketMessageLimitedCached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := marketSnapshotState(tc.snapshot, tc.err)
			if state.Cached != tc.wantCached || state.Error != tc.wantError || len(state.Entries) != 0 {
				t.Fatalf("state = %+v, want cached=%v error=%q", state, tc.wantCached, tc.wantError)
			}
		})
	}
}
