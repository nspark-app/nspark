package syncflow

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncremote"
)

func TestRemoteErrorPreservesSafeHTTPStatus(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-GitHub-Request-Id", "AB12:CD34-56")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(writer, "private response body")
	}))
	t.Cleanup(server.Close)

	remote, err := syncremote.NewGitHubFile(server.URL, "owner", "repo", "sync.json", "test-token-do-not-log", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = remote.Read(t.Context())
	if err == nil {
		t.Fatal("GitHub request unexpectedly succeeded")
	}
	classified := remoteError(err)
	var statusError *syncremote.HTTPStatusError
	if !errors.Is(classified, syncremote.ErrUnauthorized) || !errors.As(classified, &statusError) ||
		statusError.StatusCode != http.StatusForbidden || statusError.RequestID != "AB12:CD34-56" {
		t.Fatalf("classified remote error = %v", classified)
	}
	if strings.Contains(classified.Error(), "private response body") || strings.Contains(classified.Error(), "test-token-do-not-log") {
		t.Fatalf("remote response leaked into classified error: %v", classified)
	}
}
