package market

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func thirdPartyCacheFixture(t *testing.T) (*Cache, Snapshot) {
	t.Helper()
	catalog, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatal(err)
	}
	for index := range catalog.Plugins {
		catalog.Plugins[index].Source = SourceThirdParty
	}
	snapshot := Snapshot{
		Catalog: catalog, Source: SourceThirdParty, FetchedAt: "2026-12-09T00:00:00Z",
	}
	cache := &Cache{Path: t.TempDir() + "/third-party.json"}
	if err := cache.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	return cache, snapshot
}

func TestDiscoverThirdPartyRequiresMetadataAndRelease(t *testing.T) {
	manifest := `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.example","name":"社区插件","description":"第三方","releaseAsset":"community.nspp","platforms":["windows"],"permissions":["clipboard.read"]}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Header().Set("Content-Type", "application/json")
			writer.Write([]byte(`{"items":[{"full_name":"community/example","updated_at":"2026-12-10T00:00:00Z"},{"full_name":"community/missing","updated_at":"2026-12-10T00:00:00Z"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprintf(writer, "# Community plugin\n\n```nspark-plugin\n%s\n```\n", manifest)
		case "/community/missing/HEAD/README.md":
			http.NotFound(writer, request)
		case "/repos/community/example/releases":
			writer.Write([]byte(`[{"tag_name":"v1.4.0","published_at":"2026-12-09T00:00:00Z","assets":[{"name":"community.nspp"}]}]`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		ThirdPartySearchURL:  server.URL + "/search",
		ThirdPartyRawBaseURL: server.URL,
		GitHubAPIBaseURL:     server.URL,
		Now:                  func() time.Time { return time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC) },
	}
	snapshot, err := client.DiscoverThirdParty(t.Context())
	if err != nil {
		t.Fatalf("DiscoverThirdParty() error = %v", err)
	}
	if snapshot.Source != SourceThirdParty || snapshot.FetchedAt != "2026-12-10T01:00:00Z" || len(snapshot.Plugins) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	entry := snapshot.Plugins[0]
	if entry.ID != "dev.community.example" || entry.Repository != "community/example" || entry.Version != "1.4.0" || entry.Release.Asset != "community.nspp" {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestDiscoverThirdPartyReadmeSizeAndReadFailures(t *testing.T) {
	const readme = "```nspark-plugin\n" + `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.example","name":"社区插件"}` + "\n```\n"
	for _, truncated := range []bool{false, true} {
		t.Run(fmt.Sprintf("truncated=%t", truncated), func(t *testing.T) {
			cache, previous := thirdPartyCacheFixture(t)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/search":
					fmt.Fprint(writer, `{"items":[{"full_name":"community/unusable"},{"full_name":"community/example"}]}`)
				case "/community/unusable/HEAD/README.md":
					if truncated {
						writer.Header().Set("Content-Length", "1000")
						fmt.Fprint(writer, "incomplete")
						return
					}
					fmt.Fprint(writer, readme, strings.Repeat(" ", maxThirdPartyManifestSize+1-len(readme)))
				case "/community/example/HEAD/README.md":
					fmt.Fprint(writer, readme, strings.Repeat(" ", maxThirdPartyManifestSize-len(readme)))
				case "/repos/community/example/releases":
					fmt.Fprint(writer, `[{"tag_name":"v1.0.0","published_at":"2026-12-10T00:00:00Z","assets":[{"name":"example.nspp"}]}]`)
				default:
					t.Errorf("unexpected request: %s", request.URL.Path)
					http.NotFound(writer, request)
				}
			}))
			defer server.Close()
			client := &Client{ThirdPartySearchURL: server.URL + "/search", ThirdPartyRawBaseURL: server.URL,
				GitHubAPIBaseURL: server.URL, ThirdPartyCache: cache}
			snapshot, err := client.DiscoverThirdParty(t.Context())
			cached, cacheErr := cache.Load()
			if cacheErr != nil {
				t.Fatal(cacheErr)
			}
			if truncated {
				if !errors.Is(err, errThirdPartyRequest) || !reflect.DeepEqual(cached, previous) {
					t.Fatalf("连接中断未保留缓存: err=%v, cached=%+v", err, cached)
				}
			} else if err != nil || len(snapshot.Plugins) != 1 || snapshot.Plugins[0].ID != "dev.community.example" || !reflect.DeepEqual(cached, snapshot) {
				t.Fatalf("超限 README 妨碍其他仓库刷新: err=%v, cached=%+v", err, cached)
			}
		})
	}
}

func TestMergeSnapshotsOfficialEntryTakesPrecedence(t *testing.T) {
	official, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatal(err)
	}
	thirdParty := Snapshot{Catalog: Catalog{FormatVersion: CatalogFormatVersion, Plugins: []Entry{
		{ID: official.Plugins[0].ID, Name: "spoofed community entry", Repository: "community/spoof",
			Release: Release{Tag: "v9.0.0", Asset: "spoof.nspp"}, Version: "9.0.0", UpdatedAt: "2026-12-10T00:00:00Z"},
		{ID: "org.community.other", Name: "other", Repository: "community/other",
			Release: Release{Tag: "v1.0.0", Asset: "other.nspp"}, Version: "1.0.0", UpdatedAt: "2026-12-10T00:00:00Z", Source: SourceThirdParty},
	}}, Source: SourceThirdParty, FetchedAt: "2026-12-10T00:00:00Z"}
	merged := MergeSnapshots(Snapshot{Catalog: official, Source: SourceOfficial, FetchedAt: "2026-12-09T00:00:00Z"}, thirdParty)
	if len(merged.Plugins) != 2 || merged.Plugins[0].Name != official.Plugins[0].Name || merged.Plugins[1].Source != SourceThirdParty {
		t.Fatalf("merged snapshot = %+v", merged)
	}
	if !reflect.DeepEqual(merged.Plugins[0].Platforms, official.Plugins[0].Platforms) {
		t.Fatal("official entry was replaced by third-party metadata")
	}
}

func TestParseThirdPartyManifestRejectsUnknownAndInvalid(t *testing.T) {
	for _, readme := range []string{
		"# Example\n\nNo discovery metadata.\n",
		"```nspark-plugin\n{bad}\n```\n",
		"```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.example\",\"name\":\"x\",\"unknown\":true}\n```\n",
		"```nspark-plugin\n{\"format\":\"other\",\"formatVersion\":1,\"id\":\"dev.example\",\"name\":\"x\"}\n```\n",
		"```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"example\",\"name\":\"x\"}\n```\n",
		"```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"con.example\",\"name\":\"x\"}\n```\n",
		"```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev." + strings.Repeat("a", 125) + "\",\"name\":\"x\"}\n```\n",
		"```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.example\",\"name\":\"x\"}\n",
	} {
		if _, err := parseThirdPartyManifest([]byte(readme)); err == nil {
			t.Fatalf("parseThirdPartyManifest(%q) unexpectedly succeeded", readme)
		}
	}
}

func TestDiscoverThirdPartySkipsDraftPrereleaseAndInvalidAssets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprint(writer, "# A plugin\n\n```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.community.example\",\"name\":\"社区插件\",\"releaseAsset\":\"\"}\n```\n")
		case "/repos/community/example/releases":
			writer.Write([]byte(`[{"tag_name":"v2.0.0","draft":true,"published_at":"2026-12-10T00:00:00Z","assets":[{"name":"draft.nspp"}]},{"tag_name":"v1.0.0","prerelease":true,"published_at":"2026-12-10T00:00:00Z","assets":[{"name":"pre.nspp"}]}]`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := &Client{ThirdPartySearchURL: server.URL + "/search", ThirdPartyRawBaseURL: server.URL, GitHubAPIBaseURL: server.URL}
	snapshot, err := client.DiscoverThirdParty(t.Context())
	if err != nil {
		t.Fatalf("DiscoverThirdParty() error = %v", err)
	}
	if len(snapshot.Plugins) != 0 {
		t.Fatalf("invalid releases discovered: %+v", snapshot.Plugins)
	}
}

func TestDiscoverThirdPartySelectsLatestPublishedRelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprint(writer, "```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.community.example\",\"name\":\"社区插件\"}\n```\n")
		case "/repos/community/example/releases":
			writer.Write([]byte(`[
				{"tag_name":"v2.0.0","published_at":"2026-12-09T00:00:00Z","assets":[{"name":"older.nspp"}]},
				{"tag_name":"v1.5.0","published_at":"2026-12-10T00:00:00Z","assets":[{"name":"newer.nspp"}]},
				{"tag_name":"v3.0.0","published_at":"invalid","assets":[{"name":"invalid.nspp"}]}
			]`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		ThirdPartySearchURL:  server.URL + "/search",
		ThirdPartyRawBaseURL: server.URL,
		GitHubAPIBaseURL:     server.URL,
	}
	snapshot, err := client.DiscoverThirdParty(t.Context())
	if err != nil {
		t.Fatalf("DiscoverThirdParty() error = %v", err)
	}
	if len(snapshot.Plugins) != 1 {
		t.Fatalf("plugins = %+v, want one discovered plugin", snapshot.Plugins)
	}
	entry := snapshot.Plugins[0]
	if entry.Version != "1.5.0" || entry.Release.Asset != "newer.nspp" {
		t.Fatalf("selected release = %s/%s, want latest published release 1.5.0/newer.nspp", entry.Version, entry.Release.Asset)
	}
}

func TestDiscoverThirdPartyPreservesCacheOnRepositoryRequestFailure(t *testing.T) {
	cache, want := thirdPartyCacheFixture(t)
	readme := `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.example","name":"社区插件","releaseAsset":"community.nspp"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			fmt.Fprintf(writer, "```nspark-plugin\n%s\n```\n", readme)
		case "/repos/community/example/releases":
			http.Error(writer, "rate limited", http.StatusTooManyRequests)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := &Client{
		ThirdPartySearchURL:  server.URL + "/search",
		ThirdPartyRawBaseURL: server.URL,
		GitHubAPIBaseURL:     server.URL,
		ThirdPartyCache:      cache,
	}
	if _, err := client.DiscoverThirdParty(t.Context()); !errors.Is(err, ErrDiscovery) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("未识别第三方 Release 限流：%v", err)
	}
	got, err := cache.Load()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("repository request failure replaced cache: got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestDiscoverThirdPartyReplacesCacheOnlyWithCompleteResults(test *testing.T) {
	for _, scenario := range []struct {
		name     string
		search   string
		releases string
		complete bool
	}{
		{name: "missing items", search: `{}`},
		{name: "null items", search: `{"items":null}`},
		{name: "incomplete search", search: `{"incomplete_results":true,"items":[]}`},
		{name: "missing repository identity", search: `{"items":[{}]}`},
		{name: "null releases", search: `{"items":[{"full_name":"community/example"}]}`, releases: `null`},
		{name: "empty search", search: `{"incomplete_results":false,"items":[]}`, complete: true},
		{name: "empty releases", search: `{"items":[{"full_name":"community/example"}]}`, releases: `[]`, complete: true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			cache, previous := thirdPartyCacheFixture(test)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/search":
					fmt.Fprint(writer, scenario.search)
				case "/community/example/HEAD/README.md":
					fmt.Fprint(writer, "```nspark-plugin\n{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"id\":\"dev.community.example\",\"name\":\"社区插件\"}\n```\n")
				case "/repos/community/example/releases":
					fmt.Fprint(writer, scenario.releases)
				default:
					http.NotFound(writer, request)
				}
			}))
			defer server.Close()
			client := &Client{
				ThirdPartySearchURL: server.URL + "/search", ThirdPartyRawBaseURL: server.URL,
				GitHubAPIBaseURL: server.URL, ThirdPartyCache: cache,
			}
			snapshot, err := client.DiscoverThirdParty(test.Context())
			cached, cacheErr := cache.Load()
			if cacheErr != nil {
				test.Fatal(cacheErr)
			}
			if scenario.complete {
				if err != nil || len(snapshot.Plugins) != 0 || !reflect.DeepEqual(snapshot, cached) {
					test.Fatalf("合法空列表未更新缓存: %v", err)
				}
			} else if !errors.Is(err, ErrDiscovery) || !errors.Is(err, ErrInvalidCatalog) || snapshot.FetchedAt != "" || !reflect.DeepEqual(previous, cached) {
				test.Fatalf("不完整结果被接受或覆盖缓存: %v", err)
			}
		})
	}
}

func TestDiscoverThirdPartyRejectsDuplicatePluginIDs(t *testing.T) {
	cache, want := thirdPartyCacheFixture(t)
	metadata := `{"format":"nspark-plugin","formatVersion":1,"id":"dev.community.duplicate","name":"社区插件","releaseAsset":"community.nspp"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/first"},{"full_name":"community/second"}]}`))
		case "/community/first/HEAD/README.md", "/community/second/HEAD/README.md":
			fmt.Fprintf(writer, "```nspark-plugin\n%s\n```\n", metadata)
		case "/repos/community/first/releases", "/repos/community/second/releases":
			writer.Write([]byte(`[{"tag_name":"v1.0.0","published_at":"2026-12-10T00:00:00Z","assets":[{"name":"community.nspp"}]}]`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := &Client{
		ThirdPartySearchURL:  server.URL + "/search",
		ThirdPartyRawBaseURL: server.URL,
		GitHubAPIBaseURL:     server.URL,
		ThirdPartyCache:      cache,
	}

	snapshot, err := client.DiscoverThirdParty(t.Context())
	if !errors.Is(err, ErrDiscovery) || !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("DiscoverThirdParty() error = %v, want ErrDiscovery and ErrInvalidCatalog", err)
	}
	if len(snapshot.Plugins) != 0 {
		t.Fatalf("invalid duplicate-ID snapshot was returned: %+v", snapshot)
	}
	got, err := cache.Load()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate-ID discovery replaced cache: got=%+v err=%v want=%+v", got, err, want)
	}
}

func TestDiscoverThirdPartyCancellationPreservesCache(t *testing.T) {
	cache, want := thirdPartyCacheFixture(t)
	readmeStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/search":
			writer.Write([]byte(`{"items":[{"full_name":"community/example"}]}`))
		case "/community/example/HEAD/README.md":
			close(readmeStarted)
			<-request.Context().Done()
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	client := &Client{
		ThirdPartySearchURL:  server.URL + "/search",
		ThirdPartyRawBaseURL: server.URL,
		GitHubAPIBaseURL:     server.URL,
		ThirdPartyCache:      cache,
	}
	ctx, cancel := context.WithCancel(t.Context())
	type result struct {
		snapshot Snapshot
		err      error
	}
	completed := make(chan result, 1)
	go func() {
		snapshot, err := client.DiscoverThirdParty(ctx)
		completed <- result{snapshot: snapshot, err: err}
	}()
	select {
	case <-readmeStarted:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("discovery did not request repository metadata")
	}
	cancel()
	select {
	case result := <-completed:
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("DiscoverThirdParty() error = %v, want cancellation", result.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled discovery did not finish")
	}
	got, err := cache.Load()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("canceled discovery replaced cache: got=%+v err=%v want=%+v", got, err, want)
	}
}
