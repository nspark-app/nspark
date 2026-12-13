package telemetry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestNewHTTPSenderRejectsUnsafeEndpoints(test *testing.T) {
	for _, endpoint := range []string{
		"", "http://telemetry.example/v1/events", "https://user:pass@telemetry.example/v1/events",
		"https://telemetry.example/v1/events?token=secret", "https://telemetry.example/v1/events#fragment",
	} {
		if sender, err := NewHTTPSender(endpoint, "token", nil); sender != nil || !errors.Is(err, ErrInvalidEndpoint) {
			test.Errorf("NewHTTPSender(%q) = %v, %v", endpoint, sender, err)
		}
	}
}

func TestHTTPSenderSendsOnlyWorkerFields(test *testing.T) {
	var request *http.Request
	client := &http.Client{Transport: roundTripFunc(func(next *http.Request) (*http.Response, error) {
		request = next
		return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	sender, err := NewHTTPSender("https://telemetry.example/v1/events", "test-token", client)
	if err != nil {
		test.Fatal(err)
	}
	err = sender.Send(test.Context(), Report{
		InstallID: "ins_ABCDEFGHIJKLMNOPQRSTUVWXYZ", OS: "windows", OSVersion: "11", Architecture: "amd64",
		Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.2.3", OccurredAt: time.Now(),
	})
	if err != nil {
		test.Fatal(err)
	}
	if request == nil || request.URL.String() != "https://telemetry.example/v1/events" || request.Header.Get("Authorization") != "Bearer test-token" {
		test.Fatalf("request metadata = %+v", request)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		test.Fatal(err)
	}
	text := string(body)
	for _, forbidden := range []string{"occurred_at", "2026", "secret", "clipboard", "search"} {
		if strings.Contains(text, forbidden) {
			test.Fatalf("payload contains forbidden field %q: %s", forbidden, text)
		}
	}
	for _, required := range []string{"install_id", "os", "os_version", "architecture", "type", "plugin_id", "plugin_version"} {
		if !strings.Contains(text, required) {
			test.Fatalf("payload misses %q: %s", required, text)
		}
	}
}

func TestHTTPSenderPropagatesCancellationAndRejectsStatus(test *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	sender, err := NewHTTPSender("https://telemetry.example/v1/events", "token", client)
	if err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if err := sender.Send(ctx, Report{}); !errors.Is(err, context.Canceled) {
		test.Fatalf("canceled Send() = %v", err)
	}
	rejectedClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader("private response")), Header: make(http.Header)}, nil
	})}
	sender, err = NewHTTPSender("https://telemetry.example/v1/events", "token", rejectedClient)
	if err != nil {
		test.Fatal(err)
	}
	if err := sender.Send(test.Context(), Report{}); !errors.Is(err, ErrSenderResponse) {
		test.Fatalf("rejected Send() = %v", err)
	}
}
