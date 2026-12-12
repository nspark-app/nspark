package syncremote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	// MaxGitHubFileBytes 将当前 Base64 Contents 实现保守限制在 1 MB 内。
	// 更大文件需要 raw/blob 路径，未接入前不能写入随后无法读取的对象。
	MaxGitHubFileBytes     = 1_000_000
	maxGitHubResponseBytes = MaxGitHubFileBytes*2 + 64<<10
	githubAPIVersion       = "2022-11-28"
	defaultCommitMessage   = "Update NSpark sync payload"
)

// GitHubFile 操作默认分支的一个文件。更新使用 blob SHA，创建不携带 SHA；
// 它不是仓库级事务，也不制定最终的多设备分支、合并或重试策略。
type GitHubFile struct {
	client   *http.Client
	endpoint *url.URL
	token    string
}

// NewGitHubFile 接受 https://api.github.com 或用户配置的 HTTPS Enterprise API。
// URL 保留 API 基路径，文件路径逐段限制，认证只进入请求头。
func NewGitHubFile(
	apiBaseURL, owner, repository, filePath, token string,
	client *http.Client,
) (*GitHubFile, error) {
	base, err := parseEndpoint(apiBaseURL)
	if err != nil {
		return nil, err
	}
	schema, err := githubRepositorySchema()
	if err != nil {
		return nil, ErrInvalidRequest
	}
	fields := map[string]any{"owner": owner, "repository": repository, "path": filePath}
	if err := schema.Validate(fields); err != nil || !utf8.ValidString(filePath) {
		return nil, ErrInvalidRequest
	}
	for _, part := range strings.Split(filePath, "/") {
		if part == "" || part == "." || part == ".." {
			return nil, ErrInvalidRequest
		}
	}
	base.Path = strings.TrimSuffix(base.Path, "/") + "/repos/" + owner + "/" + repository + "/contents/" + filePath
	base.RawPath = ""
	return &GitHubFile{client: remoteClient(client), endpoint: base, token: token}, nil
}

func (store *GitHubFile) Read(ctx context.Context) (Object, error) {
	request, cancel, err := store.newRequest(ctx, http.MethodGet, nil)
	if err != nil {
		return Object{}, err
	}
	defer cancel()
	body, _, err := execute(store.client, request, maxGitHubResponseBytes, http.StatusOK)
	if err != nil {
		return Object{}, err
	}
	schema, err := githubReadSchema()
	if err != nil {
		return Object{}, ErrResponse
	}
	var payload struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
		Size    int    `json:"size"`
	}
	if err := decodeResponse(body, schema, &payload); err != nil {
		return Object{}, err
	}
	// Go Base64 解码接受 GitHub 的 CR/LF 折行，但拒绝空格、制表符和非规范尾位。
	data, err := base64.StdEncoding.Strict().DecodeString(payload.Content)
	if err != nil || len(data) != payload.Size || len(data) > MaxGitHubFileBytes {
		return Object{}, ErrResponse
	}
	return Object{Data: data, Version: payload.SHA}, nil
}

// Write 不重试任何提交。422 可能是验证失败或限流，不能一律声称版本冲突。
// 与 WebDAV 相同，响应失败不代表远端没有提交，重试前必须重新读取并核对。
func (store *GitHubFile) Write(ctx context.Context, data []byte, options WriteOptions) (Object, error) {
	schema, err := githubWriteSchema()
	if err != nil {
		return Object{}, ErrInvalidRequest
	}
	if err := validateWrite(data, options, MaxGitHubFileBytes, schema); err != nil {
		return Object{}, err
	}
	message := options.CommitMessage
	if message == "" {
		message = defaultCommitMessage
	}
	payload := struct {
		Message string `json:"message"`
		Content string `json:"content"`
		SHA     string `json:"sha,omitzero"`
	}{Message: message, Content: base64.StdEncoding.EncodeToString(data), SHA: options.ExpectedVersion}
	body, err := json.Marshal(payload)
	if err != nil {
		return Object{}, ErrInvalidRequest
	}
	request, cancel, err := store.newRequest(ctx, http.MethodPut, body)
	if err != nil {
		return Object{}, err
	}
	defer cancel()
	request.Header.Set("Content-Type", "application/json")
	responseBody, _, err := execute(store.client, request, maxWriteResponseBytes, http.StatusOK, http.StatusCreated)
	if err != nil {
		return Object{}, err
	}
	responseSchema, err := githubWriteResponseSchema()
	if err != nil {
		return Object{}, ErrResponse
	}
	var result struct {
		Content struct {
			SHA string `json:"sha"`
		} `json:"content"`
	}
	if err := decodeResponse(responseBody, responseSchema, &result); err != nil {
		return Object{}, err
	}
	return Object{Version: result.Content.SHA}, nil
}

func (store *GitHubFile) newRequest(ctx context.Context, method string, body []byte) (*http.Request, context.CancelFunc, error) {
	if store == nil || store.client == nil || store.endpoint == nil {
		return nil, nil, ErrInvalidRequest
	}
	request, cancel, err := newRequest(ctx, method, store.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	if store.token != "" {
		request.Header.Set("Authorization", "Bearer "+store.token)
	}
	return request, cancel, nil
}
