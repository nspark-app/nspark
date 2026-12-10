package market

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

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
