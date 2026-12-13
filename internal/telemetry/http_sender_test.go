package telemetry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func windowsReport() Report {
	return Report{
		InstallID: "ins_ABCDEFGHIJKLMNOPQRSTUVWXYZ", OS: "windows", OSVersion: "11", Architecture: "amd64",
		Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.2.3", OccurredAt: time.Now(),
	}
}

func TestHTTPSenderRejectsInvalidFieldsBeforeTransport(test *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		test.Fatal("无效字段不应到达传输层")
		return nil, nil
	})}
	sender, err := NewHTTPSender("https://telemetry.example/v1/events", "test-token", client)
	if err != nil {
		test.Fatal(err)
	}
	for _, change := range []func(*Report){
		func(report *Report) { report.InstallID = "invalid" },
		func(report *Report) { report.OS = "Windows 11" },
		func(report *Report) { report.OSVersion = "11.0.26000" },
		func(report *Report) { report.Architecture = report.InstallID },
		func(report *Report) { report.Type = "diagnostic" },
		func(report *Report) { report.PluginID = "dev.example tool" },
		func(report *Report) { report.PluginVersion = "1.0" },
		func(report *Report) { report.PluginVersion = "1.0.0+" + strings.Repeat("a", 59) },
	} {
		report := windowsReport()
		change(&report)
		if err := sender.Send(test.Context(), report); err != ErrInvalidEvent {
			test.Fatal("无效报告应只返回固定错误")
		}
	}
}

func TestHTTPSenderAcceptsEmptyResponseBody(test *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header)}, nil
	})}
	sender, err := NewHTTPSender("https://telemetry.example/v1/events", "token", client)
	if err != nil {
		test.Fatal(err)
	}
	report := windowsReport()
	report.OSVersion = "unknown"
	report.PluginVersion = "0.1.0-rc.1+build.5"
	if err := sender.Send(test.Context(), report); err != nil {
		test.Fatalf("Send() with empty response body = %v", err)
	}
}

func TestNewHTTPSenderRejectsUnsafeEndpoints(test *testing.T) {
	for _, endpoint := range []string{
		"", "http://telemetry.example/v1/events", "https://user:pass@telemetry.example/v1/events",
		"https://telemetry.example/v1/events?token=secret", "https://telemetry.example/v1/events#fragment",
		"https://:443/v1/events", "https://telemetry.example/v1/events?", "https://telemetry.example/v1/events#",
	} {
		if sender, err := NewHTTPSender(endpoint, "token", nil); sender != nil || !errors.Is(err, ErrInvalidEndpoint) {
			test.Errorf("NewHTTPSender(%q) = %v, %v", endpoint, sender, err)
		}
	}
	for _, token := range []string{"", " token", "token ", "token\r\nX-Leak: value", "to\x7fken"} {
		if sender, err := NewHTTPSender("https://telemetry.example/v1/events", token, nil); sender != nil || !errors.Is(err, ErrInvalidEndpoint) {
			test.Errorf("NewHTTPSender token %q = %v, %v", token, sender, err)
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
	err = sender.Send(test.Context(), windowsReport())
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
		test.Error("已取消的请求到达传输层")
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
	if err := sender.Send(test.Context(), windowsReport()); !errors.Is(err, ErrSenderResponse) {
		test.Fatalf("rejected Send() = %v", err)
	}
}

func TestManagerStopsHTTPWhenDisabled(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		var started, canceled int
		client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			started++
			<-request.Context().Done()
			if errors.Is(request.Context().Err(), context.Canceled) {
				canceled++
			}
			return nil, request.Context().Err()
		})}
		sender, err := NewHTTPSender("https://telemetry.example/v1/events", "token", client)
		if err != nil {
			test.Fatal(err)
		}
		manager, err := New(test.Context(), nil, sender, Options{Disabled: true})
		if err != nil {
			test.Fatal(err)
		}
		defer manager.Close()
		event := Event{Type: EventUse, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}
		if !errors.Is(manager.Record(event), ErrDisabled) {
			test.Fatal("启动时未拒绝事件")
		}
		synctest.Wait()
		if started != 0 {
			test.Fatal("启动时已关闭统计，仍发送请求")
		}
		manager.SetEnabled(true)
		if err := manager.Record(event); err != nil {
			test.Fatal(err)
		}
		synctest.Wait()
		if err := manager.Record(event); err != nil {
			test.Fatal(err)
		}
		manager.SetEnabled(false)
		if !errors.Is(manager.Record(event), ErrDisabled) {
			test.Fatal("关闭后未拒绝事件")
		}
		manager.SetEnabled(true)
		synctest.Wait()
		if started != 1 || canceled != 1 {
			test.Fatalf("HTTP 请求启动 %d 次，取消 %d 次，期望各一次", started, canceled)
		}
	})
}
