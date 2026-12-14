package market

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// ThirdPartyTopic 是第三方插件仓库必须声明的 GitHub topic。
	ThirdPartyTopic = "nspark-plugin"
	// ThirdPartyManifestPath 是仓库根目录的人类可读说明文件。
	ThirdPartyManifestPath = "README.md"
	// DefaultThirdPartySearchURL 是 GitHub repository topic 搜索接口。
	DefaultThirdPartySearchURL = "https://api.github.com/search/repositories?q=topic%3Anspark-plugin&sort=updated&order=desc&per_page=50"
	// DefaultThirdPartyRawBaseURL 是仓库根目录说明文件的 Raw 地址前缀。
	DefaultThirdPartyRawBaseURL = "https://raw.githubusercontent.com"
	// DefaultGitHubAPIBaseURL 是 GitHub Release API 地址前缀。
	DefaultGitHubAPIBaseURL = "https://api.github.com"

	maxThirdPartyRepositories = 10
	maxThirdPartyManifestSize = 64 << 10
	maxThirdPartyDescription  = 2048
	maxThirdPartyName         = 128
)

var (
	// ErrDiscovery 表示第三方发现请求或发现数据无法使用。
	ErrDiscovery         = errors.New("market: third-party discovery failed")
	errThirdPartyRequest = errors.New("market: third-party repository request failed")
)

// ThirdPartyManifest 是仓库根目录 README 中 `nspark-plugin` fence 的 JSON 数据。
//
// 它只描述发现所需的公开元数据，不替代 Release 内的正式 manifest.json；安装
// 预览仍会从 .nspp 包读取正式清单并核对 ID、版本和兼容性。该 fence 在 README
// 其余说明内容之外独立解析，未填写元数据的手工侧载插件不必使用此发现格式。
type ThirdPartyManifest struct {
	Format        string   `json:"format"`
	FormatVersion uint32   `json:"formatVersion"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description,omitzero"`
	Category      string   `json:"category,omitzero"`
	IconURL       string   `json:"iconUrl,omitzero"`
	ReleaseAsset  string   `json:"releaseAsset,omitzero"`
	Platforms     []string `json:"platforms,omitzero"`
	Permissions   []string `json:"permissions,omitzero"`
}

type repositorySearchResponse struct {
	Items []repositorySearchItem `json:"items"`
}

type repositorySearchItem struct {
	FullName    string `json:"full_name"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updated_at"`
}

type githubRelease struct {
	TagName     string         `json:"tag_name"`
	Draft       bool           `json:"draft"`
	Prerelease  bool           `json:"prerelease"`
	PublishedAt string         `json:"published_at"`
	Assets      []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	Name string `json:"name"`
}

// DiscoverThirdParty searches GitHub repositories, reads their root metadata and
// selects the newest published release containing an .nspp asset.
//
// Repositories with a missing/invalid description file or without a usable
// release are skipped. Search/API failures are returned; a valid partial result
// is retained when individual repositories are unusable.
func (client *Client) DiscoverThirdParty(ctx context.Context) (Snapshot, error) {
	if client == nil {
		return Snapshot{}, fmt.Errorf("%w: nil client", ErrDiscovery)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	searchURL := client.thirdPartySearchURL()
	response, err := client.doGet(ctx, searchURL, "application/vnd.github+json")
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: search: %w", ErrDiscovery, err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return Snapshot{}, fmt.Errorf("%w: search status %s", ErrDiscovery, response.Status)
	}
	data, err := readLimited(response.Body, client.maxCatalogBytes())
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: search response: %w", ErrDiscovery, err)
	}
	if err := searchResponse(data); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w: search response: %w", ErrDiscovery, ErrInvalidCatalog, err)
	}
	var search repositorySearchResponse
	if err := json.Unmarshal(data, &search); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w: search response: %w", ErrDiscovery, ErrInvalidCatalog, err)
	}

	limit := client.maxThirdPartyRepositories()
	entries := make([]Entry, 0, min(len(search.Items), limit))
	for _, repository := range search.Items[:min(len(search.Items), limit)] {
		entry, ok, err := client.discoverRepository(ctx, repository)
		if err != nil {
			if ctx.Err() != nil {
				return Snapshot{}, ctx.Err()
			}
			if errors.Is(err, errThirdPartyRequest) {
				return Snapshot{}, fmt.Errorf("%w: %w", ErrDiscovery, err)
			}
		}
		if ok {
			entries = append(entries, entry)
		}
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{
		Catalog:   Catalog{FormatVersion: CatalogFormatVersion, Plugins: entries},
		Source:    SourceThirdParty,
		FetchedAt: client.now().UTC().Format(time.RFC3339),
	}
	if err := validateCatalog(snapshot.Catalog); err != nil {
		return Snapshot{}, fmt.Errorf("%w: invalid discovered catalog: %w", ErrDiscovery, err)
	}
	if client.ThirdPartyCache != nil {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		_ = client.ThirdPartyCache.Save(snapshot)
	}
	return snapshot, nil
}

func (client *Client) discoverRepository(ctx context.Context, repository repositorySearchItem) (Entry, bool, error) {
	if !repositoryRegexp.MatchString(repository.FullName) {
		return Entry{}, false, fmt.Errorf("invalid repository name %q", repository.FullName)
	}
	readme, err := client.fetchThirdPartyManifest(ctx, repository.FullName)
	if err != nil {
		return Entry{}, false, fmt.Errorf("%s: read README: %w", repository.FullName, err)
	}
	metadata, err := parseThirdPartyManifest(readme)
	if err != nil {
		return Entry{}, false, fmt.Errorf("%s: parse metadata: %w", repository.FullName, err)
	}
	release, asset, ok, err := client.fetchThirdPartyRelease(ctx, repository.FullName, metadata.ReleaseAsset)
	if err != nil {
		return Entry{}, false, fmt.Errorf("%s: read releases: %w", repository.FullName, err)
	}
	if !ok {
		return Entry{}, false, nil
	}
	version := strings.TrimPrefix(release.TagName, "v")
	entry := Entry{
		ID: metadata.ID, Name: metadata.Name, Description: metadata.Description,
		Category: metadata.Category, IconURL: metadata.IconURL,
		Repository: repository.FullName,
		Release:    Release{Tag: release.TagName, Asset: asset.Name},
		Version:    version, Platforms: metadata.Platforms, Permissions: metadata.Permissions,
		UpdatedAt: release.PublishedAt, Source: SourceThirdParty,
	}
	if err := validateEntry(entry); err != nil {
		return Entry{}, false, fmt.Errorf("%s: release metadata: %w", repository.FullName, err)
	}
	return entry, true, nil
}

func (client *Client) fetchThirdPartyManifest(ctx context.Context, repository string) ([]byte, error) {
	base := client.ThirdPartyRawBaseURL
	if base == "" {
		base = DefaultThirdPartyRawBaseURL
	}
	endpoint := strings.TrimSuffix(base, "/") + "/" + repository + "/HEAD/" + ThirdPartyManifestPath
	response, err := client.doGet(ctx, endpoint, "application/json")
	if err != nil {
		return nil, fmt.Errorf("%w: read README: %w", errThirdPartyRequest, err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		if thirdPartyRequestFailure(response.StatusCode) {
			return nil, fmt.Errorf("%w: README status %s", errThirdPartyRequest, response.Status)
		}
		return nil, fmt.Errorf("manifest status %s", response.Status)
	}
	data, err := readLimited(response.Body, maxThirdPartyManifestSize)
	if errors.Is(err, errResponseTooLarge) {
		// 此仓库没有可读取的发现元数据，继续处理其余仓库。
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read README: %w", errThirdPartyRequest, err)
	}
	return data, nil
}

func (client *Client) fetchThirdPartyRelease(ctx context.Context, repository, wantedAsset string) (githubRelease, releaseAsset, bool, error) {
	base := client.GitHubAPIBaseURL
	if base == "" {
		base = DefaultGitHubAPIBaseURL
	}
	endpoint := strings.TrimSuffix(base, "/") + "/repos/" + repository + "/releases?per_page=20"
	response, err := client.doGet(ctx, endpoint, "application/vnd.github+json")
	if err != nil {
		return githubRelease{}, releaseAsset{}, false, fmt.Errorf("%w: fetch releases: %w", errThirdPartyRequest, err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		if thirdPartyRequestFailure(response.StatusCode) {
			return githubRelease{}, releaseAsset{}, false, fmt.Errorf("%w: release status %s", errThirdPartyRequest, response.Status)
		}
		return githubRelease{}, releaseAsset{}, false, nil
	}
	data, err := readLimited(response.Body, client.maxCatalogBytes())
	if err != nil {
		return githubRelease{}, releaseAsset{}, false, fmt.Errorf("%w: read releases: %w", errThirdPartyRequest, err)
	}
	if err := releasesResponse(data); err != nil {
		return githubRelease{}, releaseAsset{}, false, fmt.Errorf("%w: %w: parse releases: %w", errThirdPartyRequest, ErrInvalidCatalog, err)
	}
	var releases []githubRelease
	if err := json.Unmarshal(data, &releases); err != nil {
		return githubRelease{}, releaseAsset{}, false, fmt.Errorf("%w: %w: parse releases: %w", errThirdPartyRequest, ErrInvalidCatalog, err)
	}
	var (
		latestRelease githubRelease
		latestAsset   releaseAsset
		latestAt      time.Time
		found         bool
	)
	for _, release := range releases {
		publishedAt, err := parseTimestamp(release.PublishedAt)
		if err != nil || release.Draft || release.Prerelease || !isStrictVersion(strings.TrimPrefix(release.TagName, "v")) {
			continue
		}
		for _, asset := range release.Assets {
			if (wantedAsset == "" && strings.HasSuffix(asset.Name, ".nspp")) || asset.Name == wantedAsset {
				if err := validateAssetName(asset.Name); err == nil {
					if !found || publishedAt.After(latestAt) {
						latestRelease, latestAsset, latestAt, found = release, asset, publishedAt, true
					}
					break
				}
			}
		}
	}
	return latestRelease, latestAsset, found, nil
}

func thirdPartyRequestFailure(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden ||
		status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func parseThirdPartyManifest(readme []byte) (ThirdPartyManifest, error) {
	data, err := thirdPartyMetadataFence(readme)
	if err != nil {
		return ThirdPartyManifest{}, err
	}
	var metadata ThirdPartyManifest
	if err := json.Unmarshal(data, &metadata, json.RejectUnknownMembers(true)); err != nil {
		return ThirdPartyManifest{}, fmt.Errorf("%w: metadata: %w", ErrDiscovery, err)
	}
	if metadata.Format != "nspark-plugin" || metadata.FormatVersion != 1 || !manifest.ValidID(metadata.ID) {
		return ThirdPartyManifest{}, fmt.Errorf("%w: metadata identity", ErrDiscovery)
	}
	if strings.TrimSpace(metadata.Name) == "" || utf8.RuneCountInString(metadata.Name) > maxThirdPartyName || utf8.RuneCountInString(metadata.Description) > maxThirdPartyDescription {
		return ThirdPartyManifest{}, fmt.Errorf("%w: metadata text", ErrDiscovery)
	}
	return metadata, nil
}

func thirdPartyMetadataFence(readme []byte) ([]byte, error) {
	const marker = "```nspark-plugin"
	text := string(readme)
	start := strings.Index(text, marker)
	if start < 0 || strings.Contains(text[start+len(marker):], marker) {
		return nil, fmt.Errorf("%w: missing or duplicate nspark-plugin fence", ErrDiscovery)
	}
	start += len(marker)
	if start < len(text) && text[start] == '\r' {
		start++
	}
	if start < len(text) && text[start] == '\n' {
		start++
	}
	end := strings.Index(text[start:], "```")
	if end < 0 {
		return nil, fmt.Errorf("%w: unclosed nspark-plugin fence", ErrDiscovery)
	}
	return []byte(strings.TrimSpace(text[start : start+end])), nil
}

func (client *Client) thirdPartySearchURL() string {
	if client.ThirdPartySearchURL != "" {
		return client.ThirdPartySearchURL
	}
	return DefaultThirdPartySearchURL
}

func (client *Client) maxThirdPartyRepositories() int {
	if client.MaxThirdPartyRepositories > 0 {
		return min(client.MaxThirdPartyRepositories, maxThirdPartyRepositories)
	}
	return maxThirdPartyRepositories
}
