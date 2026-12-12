// Package syncprofile 将本机同步目标、访问凭据标识和恢复日志绑定到同一不可变 profile。
// 创建或打开 profile 不联网，也不表示用户已经启用同步。
package syncprofile

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

var (
	ErrInvalidTarget       = errors.New("syncprofile: invalid target")
	ErrInvalidProfile      = errors.New("syncprofile: invalid profile")
	ErrNotConfigured       = errors.New("syncprofile: target is not configured")
	ErrChanged             = errors.New("syncprofile: profile changed")
	ErrExists              = errors.New("syncprofile: profile already exists")
	ErrClosed              = errors.New("syncprofile: closed")
	ErrIO                  = errors.New("syncprofile: storage operation failed")
	ErrCredential          = errors.New("syncprofile: access credential unavailable")
	ErrUnsupportedPlatform = errors.New("syncprofile: unsupported platform")
)

const (
	WebDAV          = "webdav"
	GitHub          = "github"
	profileFilename = "profile.json"
	maxProfileBytes = 16 << 10
)

// Target 只含本机连接元数据，不含访问密码、令牌或同步口令。
// Endpoint 对 WebDAV 是完整对象地址，对 GitHub 是 API 基址；后者使用默认分支。
// 未使用的字段必须为空。地址和账号也属于私密信息，不应进入日志或同步载荷。
type Target struct {
	Kind       string `json:"kind"`
	Endpoint   string `json:"endpoint"`
	Username   string `json:"username"`
	Owner      string `json:"owner"`
	Repository string `json:"repository"`
	Path       string `json:"path"`
}

func targetSchema() *jsonschema.Schema {
	empty := func() *jsonschema.Schema { return &jsonschema.Schema{Const: jsonschema.Ptr(any(""))} }
	return &jsonschema.Schema{
		Type: "object", Required: []string{"kind", "endpoint", "username", "owner", "repository", "path"},
		Properties: map[string]*jsonschema.Schema{
			"kind":       {Type: "string", Enum: []any{WebDAV, GitHub}},
			"endpoint":   {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(4096), Pattern: `^[^\x00-\x20\x7f]+$`},
			"username":   {Type: "string", MaxLength: jsonschema.Ptr(256), Pattern: `^[^:\x00-\x1f\x7f]*$`},
			"owner":      {Type: "string", MaxLength: jsonschema.Ptr(100)},
			"repository": {Type: "string", MaxLength: jsonschema.Ptr(100)},
			"path":       {Type: "string", MaxLength: jsonschema.Ptr(1024)},
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		OneOf: []*jsonschema.Schema{
			{Properties: map[string]*jsonschema.Schema{
				"kind": {Const: jsonschema.Ptr(any(WebDAV))}, "owner": empty(), "repository": empty(), "path": empty(),
			}},
			{Properties: map[string]*jsonschema.Schema{
				"kind": {Const: jsonschema.Ptr(any(GitHub))}, "username": empty(),
			}},
		},
	}
}

var resolveTargetSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return targetSchema().Resolve(nil)
})

func (target Target) Validate() error {
	data, err := json.Marshal(target)
	if err != nil {
		return ErrInvalidTarget
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return ErrInvalidTarget
	}
	schema, err := resolveTargetSchema()
	if err != nil || schema.Validate(raw) != nil {
		return ErrInvalidTarget
	}
	// 复用传输层的 URL、路径和仓库约束；构造适配器不会发出请求。
	_, err = target.remote("", nil)
	return err
}

func (target Target) remote(secret string, client *http.Client) (syncflow.Remote, error) {
	var remote syncflow.Remote
	var err error
	switch target.Kind {
	case WebDAV:
		remote, err = syncremote.NewWebDAV(target.Endpoint, target.Username, secret, client)
	case GitHub:
		remote, err = syncremote.NewGitHubFile(target.Endpoint, target.Owner, target.Repository, target.Path, secret, client)
	default:
		return nil, ErrInvalidTarget
	}
	if err != nil {
		return nil, ErrInvalidTarget
	}
	return remote, nil
}

type document struct {
	Format   string `json:"format"`
	Version  uint32 `json:"version"`
	Instance string `json:"instance"`
	ID       string `json:"id"`
	Target   Target `json:"target"`
}

var resolveProfileSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object", Required: []string{"format", "version", "instance", "id", "target"},
		Properties: map[string]*jsonschema.Schema{
			"format":   {Const: jsonschema.Ptr(any("nspark.sync.profile"))},
			"version":  {Const: jsonschema.Ptr(any(1.0))},
			"instance": {Type: "string", Pattern: `^[A-Z2-7]{26}$`},
			"id":       {Type: "string", Pattern: `^[a-z2-7]{52}$`},
			"target":   targetSchema(),
		},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

// profileID 绑定完整目标和随机实例，换址或重新创建均不能沿用旧凭据与日志身份。
// 这是防止误配的关联校验，不是对同一用户恶意程序的认证或隔离。
func profileID(instance string, target Target) (string, error) {
	data, err := json.Marshal(struct {
		Instance string `json:"instance"`
		Target   Target `json:"target"`
	}{Instance: instance, Target: target})
	if err != nil {
		return "", ErrInvalidProfile
	}
	digest := sha256.Sum256(append([]byte("nspark.sync.profile.v1\x00"), data...))
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:])), nil
}

func decodeProfile(data []byte) (document, error) {
	if len(data) == 0 || len(data) > maxProfileBytes {
		return document{}, ErrInvalidProfile
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return document{}, ErrInvalidProfile
	}
	schema, err := resolveProfileSchema()
	if err != nil || schema.Validate(raw) != nil {
		return document{}, ErrInvalidProfile
	}
	var profile document
	if err := json.Unmarshal(data, &profile, json.RejectUnknownMembers(true)); err != nil {
		return document{}, ErrInvalidProfile
	}
	if err := profile.Target.Validate(); err != nil {
		return document{}, ErrInvalidProfile
	}
	id, err := profileID(profile.Instance, profile.Target)
	if err != nil || id != profile.ID {
		return document{}, ErrInvalidProfile
	}
	return profile, nil
}
