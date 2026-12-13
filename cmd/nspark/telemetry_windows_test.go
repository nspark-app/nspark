package main

import (
	"testing"

	"github.com/nspark-dev/nspark/internal/platform/windows"
)

func TestTelemetryConfiguration(test *testing.T) {
	const endpoint = "https://telemetry.example/v1/events"
	for _, scenario := range []struct {
		endpoint string
		token    string
		online   bool
	}{
		{"", "token", false},
		{endpoint, "", false},
		{"http://telemetry.example/v1/events", "token", false},
		{endpoint, "token", true},
	} {
		test.Setenv("NSPARK_TELEMETRY_ENDPOINT", scenario.endpoint)
		test.Setenv("NSPARK_TELEMETRY_INGEST_TOKEN", scenario.token)
		sender, version := telemetryConfiguration()
		if (sender != nil) != scenario.online || (version != "") != scenario.online {
			test.Fatalf("端点 %q 的上报配置与预期不符", scenario.endpoint)
		}
		if scenario.online && version != windows.TelemetryVersion() {
			test.Fatal("入口未注入 Windows 系统大版本")
		}
	}
}
