package syncprofile

import (
	"bytes"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

func webDAVTarget() Target {
	return Target{Kind: WebDAV, Endpoint: "https://dav.example.test/nspark.enc", Username: "sync-user"}
}

func githubTarget() Target {
	return Target{Kind: GitHub, Endpoint: "https://api.github.com", Owner: "example", Repository: "config", Path: "sync/nspark.enc"}
}

func TestTargetValidate(test *testing.T) {
	test.Parallel()
	for _, target := range []Target{webDAVTarget(), githubTarget()} {
		if err := target.Validate(); err != nil {
			test.Fatalf("valid target rejected: %v", err)
		}
	}
	tests := []struct {
		name   string
		change func(*Target)
	}{
		{name: "kind", change: func(target *Target) { target.Kind = "unknown" }},
		{name: "http", change: func(target *Target) { target.Endpoint = "http://example.test/data" }},
		{name: "userinfo", change: func(target *Target) { target.Endpoint = "https://user:secret@example.test/data" }},
		{name: "query", change: func(target *Target) { target.Endpoint += "?token=private" }},
		{name: "fragment", change: func(target *Target) { target.Endpoint += "#part" }},
		{name: "space", change: func(target *Target) { target.Endpoint += " with-space" }},
		{name: "size", change: func(target *Target) { target.Endpoint += strings.Repeat("a", 4096) }},
		{name: "colon username", change: func(target *Target) { target.Username = "other:secret" }},
		{name: "control username", change: func(target *Target) { target.Username = "user\n" }},
		{name: "webdav repository", change: func(target *Target) { target.Repository = "other" }},
		{name: "github username", change: func(target *Target) { *target = githubTarget(); target.Username = "user" }},
		{name: "missing owner", change: func(target *Target) { *target = githubTarget(); target.Owner = "" }},
		{name: "repository path", change: func(target *Target) { *target = githubTarget(); target.Repository = "other/repo" }},
		{name: "path traversal", change: func(target *Target) { *target = githubTarget(); target.Path = "../data" }},
		{name: "empty path segment", change: func(target *Target) { *target = githubTarget(); target.Path = "sync//data" }},
	}
	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			target := webDAVTarget()
			testCase.change(&target)
			if err := target.Validate(); !errors.Is(err, ErrInvalidTarget) {
				test.Fatalf("invalid target = %v", err)
			}
		})
	}
}

func testDocument(test *testing.T) (document, []byte) {
	test.Helper()
	profile := document{Format: "nspark.sync.profile", Version: 1, Instance: rand.Text(), Target: webDAVTarget()}
	var err error
	profile.ID, err = profileID(profile.Instance, profile.Target)
	if err != nil {
		test.Fatal(err)
	}
	data, err := json.Marshal(profile)
	if err != nil {
		test.Fatal(err)
	}
	return profile, data
}

func TestProfileDocumentBindsEveryTargetField(test *testing.T) {
	test.Parallel()
	profile, data := testDocument(test)
	got, err := decodeProfile(data)
	if err != nil || got != profile {
		test.Fatalf("round trip = %v", err)
	}
	for _, testCase := range []struct {
		name   string
		change func(*document)
	}{
		{name: "instance", change: func(profile *document) { profile.Instance = rand.Text() }},
		{name: "id", change: func(profile *document) { profile.ID = strings.Repeat("a", 52) }},
		{name: "endpoint", change: func(profile *document) { profile.Target.Endpoint += "/other" }},
		{name: "username", change: func(profile *document) { profile.Target.Username = "other" }},
		{name: "backend", change: func(profile *document) { profile.Target = githubTarget() }},
		{name: "version", change: func(profile *document) { profile.Version = 2 }},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			changed := profile
			testCase.change(&changed)
			encoded, err := json.Marshal(changed)
			if err != nil {
				test.Fatal(err)
			}
			if _, err := decodeProfile(encoded); !errors.Is(err, ErrInvalidProfile) {
				test.Fatalf("unbound document accepted: %v", err)
			}
		})
	}
	for _, field := range []string{"endpoint", "owner", "repository", "path"} {
		test.Run("github "+field, func(test *testing.T) {
			target := githubTarget()
			before, _ := profileID(profile.Instance, target)
			switch field {
			case "endpoint":
				target.Endpoint += "/api/v3"
			case "owner":
				target.Owner = "other"
			case "repository":
				target.Repository = "other"
			case "path":
				target.Path = "other.enc"
			}
			after, _ := profileID(profile.Instance, target)
			if before == after {
				test.Fatal("target change retained profile identity")
			}
		})
	}
}

func TestProfileDocumentRejectsMalformedInput(test *testing.T) {
	test.Parallel()
	_, data := testDocument(test)
	for _, testCase := range []struct {
		name string
		data []byte
	}{
		{name: "empty", data: nil},
		{name: "partial", data: data[:len(data)-1]},
		{name: "unknown", data: bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"password":"private"`), 1)},
		{name: "duplicate", data: bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)},
		{name: "missing", data: bytes.Replace(data, []byte(`"version":1,`), nil, 1)},
		{name: "too large", data: bytes.Repeat([]byte(" "), maxProfileBytes+1)},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			if _, err := decodeProfile(testCase.data); !errors.Is(err, ErrInvalidProfile) {
				test.Fatalf("malformed profile accepted: %v", err)
			}
		})
	}
}
