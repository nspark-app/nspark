//go:build windows && integration

package syncprofile_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncprofile"
)

type credentialFunc func(string) ([]byte, error)

func (read credentialFunc) Get(id string) ([]byte, error) { return read(id) }

func connectionOptions(test *testing.T, profile *syncprofile.Profile, client *http.Client) syncprofile.ConnectOptions {
	test.Helper()
	codec, err := settings.NewSyncConfigurationCodec()
	if err != nil {
		test.Fatal(err)
	}
	return syncprofile.ConnectOptions{
		Enabled: true, Codec: codec, HTTPClient: client,
		Credentials: credentialFunc(func(id string) ([]byte, error) {
			if id != profile.ID() {
				test.Error("credential identity mismatch")
			}
			return []byte("test-only-access-secret"), nil
		}),
	}
}

func localSnapshot(test *testing.T) syncmerge.Snapshot {
	test.Helper()
	codec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := codec.Snapshot(map[string]string{"appearance": "dark"})
	if err != nil {
		test.Fatal(err)
	}
	return snapshot
}

// 本地 TLS 服务验证真实传输和日志配对；不使用用户凭据，不访问真实远端账号。
func TestConnectionTLSCommitReopenAndRecovery(test *testing.T) {
	for _, kind := range []string{syncprofile.WebDAV, syncprofile.GitHub} {
		test.Run(kind, func(test *testing.T) {
			var mutex sync.Mutex
			var payload []byte
			writes, reads := 0, 0
			const version = "0123456789abcdef0123456789abcdef01234567"
			server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				mutex.Lock()
				defer mutex.Unlock()
				if kind == syncprofile.WebDAV {
					username, pw, ok := request.BasicAuth()
					if !ok || username != "sync-user" || pw != "test-only-access-secret" || request.URL.Path != "/dav/object.enc" {
						test.Error("WebDAV target or credential mismatch")
						response.WriteHeader(http.StatusUnauthorized)
						return
					}
					response.Header().Set("ETag", `"`+version+`"`)
				} else if request.Header.Get("Authorization") != "Bearer test-only-access-secret" ||
					request.URL.Path != "/api/v3/repos/example/config/contents/sync/nspark.enc" {
					test.Error("GitHub target or credential mismatch")
					response.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch request.Method {
				case http.MethodGet:
					reads++
					if len(payload) == 0 {
						response.WriteHeader(http.StatusNotFound)
						return
					}
					if kind == syncprofile.WebDAV {
						_, _ = response.Write(payload)
					} else {
						data, err := json.Marshal(map[string]any{
							"type": "file", "encoding": "base64", "sha": version,
							"size": len(payload), "content": base64.StdEncoding.EncodeToString(payload),
						})
						if err != nil {
							test.Error(err)
						}
						_, _ = response.Write(data)
					}
				case http.MethodPut:
					writes++
					body, err := io.ReadAll(request.Body)
					if err != nil {
						test.Error(err)
					}
					if kind == syncprofile.WebDAV {
						if writes == 1 && request.Header.Get("If-None-Match") != "*" ||
							writes == 2 && request.Header.Get("If-Match") != `"`+version+`"` {
							test.Error("missing WebDAV create or update condition")
						}
						payload = body
						response.WriteHeader(http.StatusCreated)
					} else {
						var put struct {
							Content string `json:"content"`
							SHA     string `json:"sha"`
						}
						if err := json.Unmarshal(body, &put); err != nil {
							test.Error(err)
						}
						if writes == 1 && put.SHA != "" || writes == 2 && put.SHA != version {
							test.Error("incorrect GitHub create or update SHA")
						}
						payload, err = base64.StdEncoding.DecodeString(put.Content)
						if err != nil {
							test.Error(err)
						}
						response.WriteHeader(http.StatusCreated)
						_, _ = response.Write([]byte(`{"content":{"sha":"` + version + `"}}`))
					}
				default:
					test.Error("unexpected request method")
					response.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			defer server.Close()
			target := syncprofile.Target{Kind: kind, Endpoint: server.URL + "/dav/object.enc", Username: "sync-user"}
			if kind == syncprofile.GitHub {
				target = syncprofile.Target{
					Kind: kind, Endpoint: server.URL + "/api/v3", Owner: "example", Repository: "config", Path: "sync/nspark.enc",
				}
			}
			directory := test.TempDir()
			profile, err := syncprofile.Create(test.Context(), directory, target)
			if err != nil {
				test.Fatal(err)
			}
			defer profile.Close()
			connection, err := profile.Connect(test.Context(), connectionOptions(test, profile, server.Client()))
			if err != nil {
				test.Fatal(err)
			}
			const passphrase = "test-only-sync-passphrase"
			applied, err := connection.ReadApplied(test.Context(), []byte(passphrase))
			if err != nil {
				test.Fatal(err)
			}
			plan, err := connection.Prepare(test.Context(), []byte(passphrase), syncflow.RecordedRequest{
				Enabled: true, Local: localSnapshot(test), AppliedRevision: applied.JournalRevision,
			})
			if err != nil {
				test.Fatal(err)
			}
			defer plan.Discard()
			result, err := plan.Commit(test.Context(), []byte(passphrase), nil)
			if err != nil || result.RecoveryRevision == "" {
				test.Fatalf("commit: %v", err)
			}
			if err := profile.Close(); err != nil {
				test.Fatal(err)
			}
			profile, err = syncprofile.Open(test.Context(), directory)
			if err != nil {
				test.Fatal(err)
			}
			defer profile.Close()
			connection, err = profile.Connect(test.Context(), connectionOptions(test, profile, server.Client()))
			if err != nil {
				test.Fatal(err)
			}
			if _, err := connection.ReadApplied(test.Context(), []byte(passphrase)); !errors.Is(err, syncflow.ErrRecoveryRequired) {
				test.Fatal("reopening falsely presented pending state as applied")
			}
			report, err := connection.InspectRecovery(test.Context(), []byte(passphrase))
			if err != nil || report.RemoteState != syncflow.RecoveryRemoteCandidate {
				test.Fatalf("recovery: %v", err)
			}
			codec, err := settings.NewSyncConfigurationCodec()
			if err != nil {
				test.Fatal(err)
			}
			checkpoint, err := codec.InventoryCheckpoint(result.Snapshot, nil)
			if err != nil {
				test.Fatal(err)
			}
			data, err := syncinventory.EncodeCheckpoint(checkpoint)
			if err != nil {
				test.Fatal(err)
			}
			// 只模拟宿主已应用通知；本用例不宣称实际偏好和系统资源已应用。
			completed, err := connection.CompleteApplied(test.Context(), []byte(passphrase), report.JournalRevision, data)
			if err != nil {
				test.Fatal(err)
			}
			restored, err := connection.ReadApplied(test.Context(), []byte(passphrase))
			if err != nil || !reflect.DeepEqual(restored, completed) {
				test.Fatalf("applied readback: %v", err)
			}
			const next = "replacement-sync-passphrase"
			rotated, err := connection.RotatePassphrase(test.Context(), []byte(passphrase), []byte(next))
			if err != nil || rotated.Generation != result.Generation || rotated.RemoteVersion == "" {
				test.Fatalf("换钥失败: %v", err)
			}
			restored, err = connection.ReadApplied(test.Context(), []byte(next))
			if err != nil || !reflect.DeepEqual(restored.Baseline, completed.Baseline) || !bytes.Equal(restored.Checkpoint, completed.Checkpoint) {
				test.Fatalf("换钥后无法读取配对状态: %v", err)
			}
			journalBytes, err := os.ReadFile(filepath.Join(directory, "state.json"))
			if err != nil {
				test.Fatal(err)
			}
			profileBytes, err := os.ReadFile(filepath.Join(directory, "profile.json"))
			if err != nil {
				test.Fatal(err)
			}
			mutex.Lock()
			defer mutex.Unlock()
			if reads != 3 || writes != 2 {
				test.Fatalf("unexpected remote operations: reads=%d writes=%d", reads, writes)
			}
			for _, secret := range []string{passphrase, next, "test-only-access-secret"} {
				for _, saved := range [][]byte{payload, journalBytes, profileBytes} {
					if bytes.Contains(saved, []byte(secret)) {
						test.Fatal("secret persisted in plaintext")
					}
				}
			}
			if strings.Contains(string(payload), "appearance") || bytes.Contains(journalBytes, []byte("appearance")) {
				test.Fatal("plaintext configuration escaped encryption")
			}
		})
	}
}
