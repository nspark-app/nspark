//go:build windows && integration

package market_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// 仅在显式指定公开目录中的 ID 时联网。使用正式宿主策略预览，绝不确认安装或运行包内代码。
func TestOfficialReleasePreview(test *testing.T) {
	id := os.Getenv("NSPARK_TEST_OFFICIAL_PLUGIN_ID")
	if id == "" {
		test.Skip("未指定要核对的公开插件 ID")
	}
	ctx, cancel := context.WithTimeout(test.Context(), 90*time.Second)
	defer cancel()
	client := &market.Client{CatalogURL: market.DefaultCatalogURL}
	snapshot, err := client.Refresh(ctx)
	if err != nil {
		test.Fatal(err)
	}
	entry, found := snapshot.EntryByID(id)
	if !found || entry.Source != market.SourceOfficial || !entry.SupportsPlatform("windows") {
		test.Fatal("官方目录中没有指定的 Windows 插件")
	}
	checkReleasePreview(test, ctx, client, entry, catalog.SourceOfficial)
}

// 搜索结果允许为空。只有显式指定要核对的插件时才下载第三方资产。
func TestPublicThirdPartyDiscovery(test *testing.T) {
	if os.Getenv("NSPARK_TEST_PUBLIC_DISCOVERY") != "1" {
		test.Skip("未启用公开 GitHub Topic 搜索")
	}
	ctx, cancel := context.WithTimeout(test.Context(), 90*time.Second)
	defer cancel()
	client := &market.Client{}
	snapshot := discoverAndCheckCache(test, ctx, client)
	test.Logf("公开 Topic 搜索发现 %d 个可用插件", len(snapshot.Plugins))
	if id := os.Getenv("NSPARK_TEST_THIRD_PARTY_PLUGIN_ID"); id != "" {
		entry, found := snapshot.EntryByID(id)
		if !found || !entry.SupportsPlatform("windows") {
			test.Fatal("第三方发现结果中没有指定的 Windows 插件")
		}
		checkReleasePreview(test, ctx, client, entry, catalog.SourceThirdParty)
	}
}

// 用生成的项目和真实打包产物验证发现协议，避免依赖公开仓库是否已经发布。
func TestGeneratedThirdPartyReleasePreview(test *testing.T) {
	ctx := test.Context()
	directory := filepath.Join(test.TempDir(), "project")
	plugin, err := project.Create(ctx, directory, project.CreateOptions{
		ID: "dev.example.community", Name: "社区时钟", Version: "0.1.0+Windows.7", Category: "效率工具",
		NSGoVersion: project.SupportedNSGoVersion, HostAPIVersion: project.SupportedHostAPIVersion,
	})
	if err != nil {
		test.Fatal(err)
	}
	archive := filepath.Join(test.TempDir(), "plugin.nspp")
	if _, err := project.Pack(ctx, directory, archive, project.PackOptions{Policy: installflow.DefaultPolicy()}); err != nil {
		test.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search/repositories":
			if request.URL.Query().Get("q") != "topic:"+market.ThirdPartyTopic {
				test.Error("未按第三方插件 Topic 搜索")
			}
			io.WriteString(writer, `{"incomplete_results":false,"items":[{"full_name":"community/clock"}]}`)
		case "/community/clock/HEAD/README.md":
			http.ServeFile(writer, request, filepath.Join(directory, "README.md"))
		case "/repos/community/clock/releases":
			io.WriteString(writer, `[{"tag_name":"v0.1.0+Windows.7","published_at":"2026-12-14T00:00:00Z","assets":[{"name":"plugin.nspp"}]}]`)
		case "/community/clock/releases/download/v0.1.0+Windows.7/plugin.nspp":
			http.ServeFile(writer, request, archive)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := &market.Client{
		HTTPClient: server.Client(), ThirdPartyRawBaseURL: server.URL, GitHubAPIBaseURL: server.URL, ReleaseBaseURL: server.URL,
		ThirdPartySearchURL: server.URL + strings.TrimPrefix(market.DefaultThirdPartySearchURL, market.DefaultGitHubAPIBaseURL),
	}
	snapshot := discoverAndCheckCache(test, ctx, client)
	entry, ok := snapshot.EntryByID(plugin.ID)
	if !ok || entry.Name != plugin.Name || entry.Category != plugin.Category || entry.Version != plugin.Version || !entry.SupportsPlatform("windows") {
		test.Fatal("第三方插件条目与模板项目不一致")
	}
	checkReleasePreview(test, ctx, client, entry, catalog.SourceThirdParty)
}

func discoverAndCheckCache(test *testing.T, ctx context.Context, client *market.Client) market.Snapshot {
	test.Helper()
	client.ThirdPartyCache = &market.Cache{Path: filepath.Join(test.TempDir(), "third-party.json"), ExpectedSource: market.SourceThirdParty}
	snapshot, err := client.DiscoverThirdParty(ctx)
	if err != nil {
		test.Fatal(err)
	}
	cached, err := client.ThirdPartyCache.Load()
	if err != nil || cached.Source != market.SourceThirdParty || !reflect.DeepEqual(cached, snapshot) {
		test.Fatalf("第三方缓存回读与发现结果不一致，读取错误 %v", err)
	}
	for _, entry := range cached.Plugins {
		if entry.Source != market.SourceThirdParty {
			test.Fatal("第三方条目的来源不正确")
		}
	}
	return cached
}

func checkReleasePreview(test *testing.T, ctx context.Context, client *market.Client, entry market.Entry, source string) {
	test.Helper()
	filename, err := client.Download(ctx, entry, test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	store, err := installflow.OpenLocalStore(ctx, test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	}()
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	policy.Source = catalog.Source{Kind: source, Name: entry.Repository}
	session, err := install.PrepareSession(ctx, store, filename, policy)
	if session != nil {
		defer func() {
			if err := session.Close(); err != nil {
				test.Error(err)
			}
		}()
	}
	if err != nil {
		test.Fatal(err)
	}
	preview := session.Preview()
	if preview.Manifest.ID != entry.ID || preview.Manifest.Version != entry.Version || preview.Source != policy.Source {
		test.Fatal("预览中的插件身份、版本或来源与目录不一致")
	}
	if preview.Current != nil || len(store.Snapshot()) != 0 {
		test.Fatal("只读预览意外创建了安装记录")
	}
	test.Logf("已核对 %s %s，发布标签 %s，资产 %s", entry.ID, entry.Version, entry.Release.Tag, entry.Release.Asset)
}
