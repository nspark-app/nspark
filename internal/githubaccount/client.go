// Package githubaccount 提供 GitHub Device Flow 与当前用户私有仓库 API。
package githubaccount

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultClientID 是 NSpark GitHub OAuth App 的公开 Client ID。
	DefaultClientID       = "Ov23linq2WctlnEtg0LY"
	defaultRequestTimeout = 20 * time.Second
	maxResponseBytes      = 4 << 20
	maxDeviceResponseSize = 32 << 10
	maxRepositoryPages    = 50
	repositoriesPerPage   = 100
	maxAccessTokenBytes   = 2560
	deviceGrantType       = "urn:ietf:params:oauth:grant-type:device_code"
)

var (
	ErrInvalidRequest      = errors.New("githubaccount: invalid request")
	ErrInvalidResponse     = errors.New("githubaccount: invalid response")
	ErrUnavailable         = errors.New("githubaccount: service unavailable")
	ErrUnauthorized        = errors.New("githubaccount: unauthorized")
	ErrForbidden           = errors.New("githubaccount: forbidden")
	ErrRateLimited         = errors.New("githubaccount: rate limited")
	ErrConflict            = errors.New("githubaccount: conflict")
	ErrInvalidRepository   = errors.New("githubaccount: invalid repository")
	ErrTooManyRepositories = errors.New("githubaccount: too many repositories")
	ErrCreationUncertain   = errors.New("githubaccount: repository creation result uncertain")
	ErrRequestRejected     = errors.New("githubaccount: request rejected")
	ErrDeviceExpired       = errors.New("githubaccount: device authorization expired")
	ErrAccessDenied        = errors.New("githubaccount: access denied")
	ErrDeviceFlowDisabled  = errors.New("githubaccount: device flow unavailable")
	ErrMissingScope        = errors.New("githubaccount: required authorization scope missing")
)

// Config 固定 GitHub API 地址和公开 OAuth client ID；不包含 client secret。
type Config struct {
	ClientID   string
	HTTPClient *http.Client
}

// Client 不保留用户访问令牌；每个 API 调用都由调用方显式传入令牌。
type Client struct {
	clientID string
	oauthURL *url.URL
	apiURL   *url.URL
	http     *http.Client
}

// DevicePrompt 只包含可展示给用户的验证码和官方验证页地址。
type DevicePrompt struct {
	UserCode        string
	VerificationURL string
}

// AccessToken 由调用方负责清理；访问令牌不得写入普通配置或日志。
type AccessToken struct {
	Value []byte
}

// ResponseError 仅暴露 GitHub HTTP 状态码和安全的请求 ID，不包含响应正文。
type ResponseError struct {
	StatusCode int
	RequestID  string
	cause      error
}

func (responseError *ResponseError) Error() string {
	causeMessage := "unexpected response status"
	if responseError.cause != nil {
		causeMessage = responseError.cause.Error()
	}
	if responseError.RequestID == "" {
		return fmt.Sprintf("githubaccount: HTTP %d: %s", responseError.StatusCode, causeMessage)
	}
	return fmt.Sprintf("githubaccount: HTTP %d (request ID %s): %s",
		responseError.StatusCode, responseError.RequestID, causeMessage)
}

func (responseError *ResponseError) Unwrap() error {
	return responseError.cause
}

// Clear 清理访问令牌的底层字节。
func (token *AccessToken) Clear() {
	if token == nil {
		return
	}
	clear(token.Value)
	token.Value = nil
}

// User 是 GitHub 当前认证用户的最小身份信息。
type User struct {
	Login string
}

// Repository 仅包含设置页选择同步目标需要的仓库信息。
type Repository struct {
	ID            int64
	Name          string
	FullName      string
	Owner         string
	DefaultBranch string
	IsPrivate     bool
}

// RepositoryInput 描述要创建的私有同步仓库。
type RepositoryInput struct {
	Name        string
	Description string
}

// New 构造固定 API 客户端，并禁止认证请求跟随重定向。
func New(config Config) (*Client, error) {
	clientID := config.ClientID
	if !validClientID(clientID) {
		return nil, ErrInvalidRequest
	}
	return newClient(clientID, "https://github.com", "https://api.github.com", config.HTTPClient)
}

func newClient(clientID, oauthBaseURL, apiBaseURL string, transportClient *http.Client) (*Client, error) {
	oauthURL, err := parseBaseURL(oauthBaseURL)
	if err != nil {
		return nil, err
	}
	apiURL, err := parseBaseURL(apiBaseURL)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{}
	if transportClient != nil {
		*httpClient = *transportClient
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Client{clientID: clientID, oauthURL: oauthURL, apiURL: apiURL, http: httpClient}, nil
}

// Authorize 执行 Device Flow；onDevice 只收到可展示信息，取消由 ctx 传播。
func (client *Client) Authorize(ctx context.Context, onDevice func(DevicePrompt)) (AccessToken, error) {
	if client == nil || client.http == nil || onDevice == nil {
		return AccessToken{}, ErrInvalidRequest
	}
	if err := ctxError(ctx); err != nil {
		return AccessToken{}, err
	}
	body := url.Values{
		"client_id": {client.clientID},
		"scope":     {"repo read:user"},
	}.Encode()
	responseBody, _, err := client.execute(ctx, requestOptions{
		method:      http.MethodPost,
		target:      endpoint(client.oauthURL, "/login/device/code"),
		body:        []byte(body),
		contentType: "application/x-www-form-urlencoded",
		accept:      "application/json",
		limit:       maxDeviceResponseSize,
		statuses:    []int{http.StatusOK},
	})
	if err != nil {
		return AccessToken{}, err
	}
	var response deviceCodeResponse
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return AccessToken{}, ErrInvalidResponse
	}
	if !validDeviceCodeResponse(response) {
		return AccessToken{}, ErrInvalidResponse
	}
	session := deviceSession{
		code:      []byte(response.DeviceCode),
		expiresAt: time.Now().Add(time.Duration(response.ExpiresIn) * time.Second),
		interval:  time.Duration(response.Interval) * time.Second,
	}
	response.DeviceCode = ""
	onDevice(DevicePrompt{UserCode: response.UserCode, VerificationURL: response.VerificationURL})
	return client.awaitAuthorization(ctx, &session)
}

// CurrentUser 验证令牌对应的 GitHub 用户身份。
func (client *Client) CurrentUser(ctx context.Context, token []byte) (User, error) {
	if !validToken(token) || client == nil || client.http == nil {
		return User{}, ErrInvalidRequest
	}
	body, _, err := client.execute(ctx, requestOptions{
		method:   http.MethodGet,
		target:   endpoint(client.apiURL, "/user"),
		accept:   "application/vnd.github+json",
		token:    token,
		limit:    maxResponseBytes,
		statuses: []int{http.StatusOK},
	})
	if err != nil {
		return User{}, err
	}
	var response userResponse
	if err := json.Unmarshal(body, &response); err != nil || response.Login == "" || response.ID <= 0 {
		return User{}, ErrInvalidResponse
	}
	return User{Login: response.Login}, nil
}

// ListPrivateRepositories 返回当前用户可写的私有仓库，不包含组织或协作者仓库。
func (client *Client) ListPrivateRepositories(ctx context.Context, token []byte) ([]Repository, error) {
	user, err := client.CurrentUser(ctx, token)
	if err != nil {
		return nil, err
	}
	repositories := make([]Repository, 0)
	for page := 1; page <= maxRepositoryPages; page++ {
		query := url.Values{
			"affiliation": {"owner"},
			"direction":   {"asc"},
			"page":        {strconv.Itoa(page)},
			"per_page":    {strconv.Itoa(repositoriesPerPage)},
			"sort":        {"full_name"},
			"visibility":  {"private"},
		}
		requestURL := endpoint(client.apiURL, "/user/repos")
		requestURL.RawQuery = query.Encode()
		body, _, err := client.execute(ctx, requestOptions{
			method:   http.MethodGet,
			target:   requestURL,
			accept:   "application/vnd.github+json",
			token:    token,
			limit:    maxResponseBytes,
			statuses: []int{http.StatusOK},
		})
		if err != nil {
			return nil, err
		}
		var pageItems []repositoryResponse
		if err := json.Unmarshal(body, &pageItems); err != nil {
			return nil, ErrInvalidResponse
		}
		for _, item := range pageItems {
			if !item.IsPrivate || !item.Permissions.CanPush || item.Owner.Login != user.Login {
				continue
			}
			repository, err := decodeRepository(item)
			if err != nil {
				return nil, err
			}
			repositories = append(repositories, repository)
		}
		if len(pageItems) < repositoriesPerPage {
			return repositories, nil
		}
	}
	return nil, ErrTooManyRepositories
}

// CreatePrivateRepository 创建带 README 初始提交的私有仓库；写入失败时不自动重试。
func (client *Client) CreatePrivateRepository(
	ctx context.Context,
	token []byte,
	input RepositoryInput,
) (Repository, error) {
	if !validToken(token) || client == nil || client.http == nil || !validRepositoryInput(input) {
		return Repository{}, ErrInvalidRequest
	}
	body, err := json.Marshal(createRepositoryRequest{
		Name:        input.Name,
		Description: input.Description,
		IsPrivate:   true,
		Initialize:  true,
	})
	if err != nil {
		return Repository{}, ErrInvalidRequest
	}
	responseBody, _, err := client.execute(ctx, requestOptions{
		method:      http.MethodPost,
		target:      endpoint(client.apiURL, "/user/repos"),
		body:        body,
		contentType: "application/json",
		accept:      "application/vnd.github+json",
		token:       token,
		limit:       maxResponseBytes,
		statuses:    []int{http.StatusCreated},
	})
	if err != nil {
		if !errors.Is(err, ErrUnauthorized) && !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrRateLimited) &&
			!errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalidRepository) && !errors.Is(err, ErrInvalidRequest) &&
			!errors.Is(err, ErrRequestRejected) {
			return Repository{}, errors.Join(ErrCreationUncertain, err)
		}
		return Repository{}, err
	}
	var response repositoryResponse
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return Repository{}, errors.Join(ErrCreationUncertain, ErrInvalidResponse)
	}
	if !response.IsPrivate {
		return Repository{}, errors.Join(ErrCreationUncertain, ErrInvalidResponse)
	}
	repository, err := decodeRepository(response)
	if err != nil {
		return Repository{}, errors.Join(ErrCreationUncertain, err)
	}
	return repository, nil
}

type deviceSession struct {
	code      []byte
	expiresAt time.Time
	interval  time.Duration
}

func (client *Client) awaitAuthorization(ctx context.Context, session *deviceSession) (AccessToken, error) {
	defer func() {
		clear(session.code)
		session.code = nil
	}()
	for {
		if err := ctxError(ctx); err != nil {
			return AccessToken{}, err
		}
		remaining := time.Until(session.expiresAt)
		if remaining <= 0 {
			return AccessToken{}, ErrDeviceExpired
		}
		timer := time.NewTimer(min(session.interval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return AccessToken{}, ctx.Err()
		case <-timer.C:
		}
		if time.Until(session.expiresAt) <= 0 {
			return AccessToken{}, ErrDeviceExpired
		}
		form := url.Values{
			"client_id":   {client.clientID},
			"device_code": {string(session.code)},
			"grant_type":  {deviceGrantType},
		}.Encode()
		body, _, err := client.execute(ctx, requestOptions{
			method:      http.MethodPost,
			target:      endpoint(client.oauthURL, "/login/oauth/access_token"),
			body:        []byte(form),
			contentType: "application/x-www-form-urlencoded",
			accept:      "application/json",
			limit:       maxDeviceResponseSize,
			statuses:    []int{http.StatusOK},
		})
		if err != nil {
			return AccessToken{}, err
		}
		var response tokenResponse
		if err := json.Unmarshal(body, &response); err != nil {
			return AccessToken{}, ErrInvalidResponse
		}
		switch response.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			session.interval = slowedPollInterval(session.interval, response.Interval)
			continue
		case "expired_token":
			return AccessToken{}, ErrDeviceExpired
		case "access_denied":
			return AccessToken{}, ErrAccessDenied
		case "device_flow_disabled":
			return AccessToken{}, ErrDeviceFlowDisabled
		case "incorrect_client_credentials":
			return AccessToken{}, ErrUnauthorized
		case "":
		default:
			return AccessToken{}, ErrInvalidResponse
		}
		if !validToken([]byte(response.AccessToken)) || !strings.EqualFold(response.TokenType, "bearer") {
			return AccessToken{}, ErrInvalidResponse
		}
		scopes := strings.FieldsFunc(response.Scope, func(character rune) bool {
			return character == ',' || character == ' ' || character == '\t'
		})
		if !slices.Contains(scopes, "repo") || !slices.Contains(scopes, "read:user") {
			return AccessToken{}, ErrMissingScope
		}
		return AccessToken{Value: []byte(response.AccessToken)}, nil
	}
}

type requestOptions struct {
	method      string
	target      *url.URL
	body        []byte
	contentType string
	accept      string
	token       []byte
	limit       int
	statuses    []int
}

func (client *Client) execute(ctx context.Context, options requestOptions) ([]byte, http.Header, error) {
	if client == nil || client.http == nil || options.target == nil || !options.target.IsAbs() {
		return nil, nil, ErrInvalidRequest
	}
	if err := ctxError(ctx); err != nil {
		return nil, nil, err
	}
	requestContext, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(
		requestContext,
		options.method,
		options.target.String(),
		bytes.NewReader(options.body),
	)
	if err != nil {
		return nil, nil, ErrInvalidRequest
	}
	request.Header.Set("Accept", options.accept)
	request.Header.Set("User-Agent", "NSpark")
	if options.contentType != "" {
		request.Header.Set("Content-Type", options.contentType)
	}
	if len(options.token) > 0 {
		if !validToken(options.token) {
			return nil, nil, ErrInvalidRequest
		}
		request.Header.Set("Authorization", "Bearer "+string(options.token))
	}
	response, err := client.http.Do(request)
	if err != nil {
		return nil, nil, transportError(ctx, err)
	}
	defer response.Body.Close()
	if !slices.Contains(options.statuses, response.StatusCode) {
		return nil, nil, statusError(response.StatusCode, response.Header)
	}
	if response.ContentLength > int64(options.limit) {
		return nil, nil, ErrInvalidResponse
	}
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, int64(options.limit)+1))
	if err != nil {
		return nil, nil, transportError(ctx, err)
	}
	if err := ctxError(ctx); err != nil {
		return nil, nil, err
	}
	if len(responseBody) > options.limit {
		return nil, nil, ErrInvalidResponse
	}
	return responseBody, response.Header, nil
}

func statusError(status int, headers http.Header) error {
	var cause error
	switch {
	case status == http.StatusUnauthorized:
		cause = ErrUnauthorized
	case status == http.StatusForbidden:
		if headers.Get("X-RateLimit-Remaining") == "0" || headers.Get("Retry-After") != "" {
			cause = ErrRateLimited
		} else {
			cause = ErrForbidden
		}
	case status == http.StatusTooManyRequests:
		cause = ErrRateLimited
	case status == http.StatusConflict || status == http.StatusPreconditionFailed:
		cause = ErrConflict
	case status == http.StatusUnprocessableEntity:
		cause = ErrInvalidRepository
	case status == http.StatusRequestTimeout || status >= http.StatusInternalServerError:
		cause = ErrUnavailable
	case status >= http.StatusBadRequest && status < http.StatusInternalServerError:
		cause = ErrRequestRejected
	default:
		cause = ErrInvalidResponse
	}
	return &ResponseError{
		StatusCode: status,
		RequestID:  safeRequestID(headers.Get("X-GitHub-Request-Id")),
		cause:      cause,
	}
}

func safeRequestID(value string) string {
	if value == "" || len(value) > 128 {
		return ""
	}
	for _, character := range value {
		isLowercaseLetter := character >= 'a' && character <= 'z'
		isUppercaseLetter := character >= 'A' && character <= 'Z'
		isDigit := character >= '0' && character <= '9'
		if !isLowercaseLetter && !isUppercaseLetter && !isDigit && character != '-' {
			return ""
		}
	}
	return value
}

func transportError(ctx context.Context, err error) error {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var networkError net.Error
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &networkError) && networkError.Timeout() {
		return fmt.Errorf("%w: %w", ErrUnavailable, context.DeadlineExceeded)
	}
	return ErrUnavailable
}

func parseBaseURL(value string) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	isHTTPS := parsed.Scheme == "https"
	hasHost := parsed.Hostname() != ""
	hasCredentials := parsed.User != nil
	hasQuery := parsed.RawQuery != "" || parsed.ForceQuery
	hasFragment := parsed.Fragment != "" || strings.Contains(value, "#")
	hasInvalidPath := parsed.Opaque != "" || strings.ContainsAny(parsed.Path, "\\\x00\r\n")
	if !isHTTPS || !hasHost || hasCredentials || hasQuery || hasFragment || hasInvalidPath {
		return nil, ErrInvalidRequest
	}
	return parsed, nil
}

func endpoint(base *url.URL, path string) *url.URL {
	resolved := *base
	resolved.Path = strings.TrimSuffix(base.Path, "/") + path
	resolved.RawPath = ""
	return &resolved
}

func ctxError(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalidRequest
	}
	return ctx.Err()
}

func validToken(token []byte) bool {
	if len(token) == 0 || len(token) > maxAccessTokenBytes {
		return false
	}
	for _, character := range token {
		if character < 0x21 || character > 0x7e {
			return false
		}
	}
	return true
}

func validVerificationURL(value string) bool {
	return value == "https://github.com/login/device"
}

func validClientID(clientID string) bool {
	return clientID != "" && len(clientID) <= 256 && strings.TrimSpace(clientID) == clientID &&
		!strings.ContainsAny(clientID, "\r\n\x00")
}

func validDeviceCodeResponse(response deviceCodeResponse) bool {
	validCodes := response.DeviceCode != "" && len(response.DeviceCode) <= 256 &&
		response.UserCode != "" && len(response.UserCode) <= 32
	validTiming := response.ExpiresIn >= 1 && response.ExpiresIn <= 1800 &&
		response.Interval >= 1 && response.Interval <= 60
	return validCodes && validTiming && validVerificationURL(response.VerificationURL)
}

func validRepositoryInput(input RepositoryInput) bool {
	validName := input.Name != "" && len(input.Name) <= 100 && utf8.ValidString(input.Name) &&
		strings.TrimSpace(input.Name) == input.Name && !strings.ContainsAny(input.Name, "/\\\r\n\x00")
	validDescription := len(input.Description) <= 350 && utf8.ValidString(input.Description)
	if !validName || !validDescription {
		return false
	}
	for _, character := range input.Name + input.Description {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

func decodeRepository(response repositoryResponse) (Repository, error) {
	if response.ID <= 0 || response.Name == "" || response.FullName == "" || response.Owner.Login == "" || !response.IsPrivate {
		return Repository{}, ErrInvalidResponse
	}
	return Repository{
		ID: response.ID, Name: response.Name, FullName: response.FullName, Owner: response.Owner.Login,
		DefaultBranch: response.DefaultBranch, IsPrivate: response.IsPrivate,
	}, nil
}

func slowedPollInterval(current time.Duration, serverInterval int) time.Duration {
	minimum := current + 5*time.Second
	if serverInterval > 0 {
		minimum = max(minimum, time.Duration(serverInterval)*time.Second)
	}
	return minimum
}

type deviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
	Error       string `json:"error"`
	Interval    int    `json:"interval"`
}

type userResponse struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type repositoryResponse struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	IsPrivate     bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
	Permissions struct {
		CanPush bool `json:"push"`
	} `json:"permissions"`
}

type createRepositoryRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	IsPrivate   bool   `json:"private"`
	Initialize  bool   `json:"auto_init"`
}
