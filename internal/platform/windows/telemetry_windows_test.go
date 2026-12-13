package windows

import (
	"testing"

	win "golang.org/x/sys/windows"
)

func TestTelemetryVersion(test *testing.T) {
	for _, scenario := range []struct {
		version *win.OsVersionInfoEx
		want    string
	}{
		{nil, "unknown"},
		{&win.OsVersionInfoEx{}, "unknown"},
		{&win.OsVersionInfoEx{MajorVersion: 10, BuildNumber: 19045, ProductType: 1}, "10"},
		{&win.OsVersionInfoEx{MajorVersion: 10, BuildNumber: 22000, ProductType: 1}, "11"},
		{&win.OsVersionInfoEx{MajorVersion: 10, BuildNumber: 26100, ProductType: 3}, "10"},
	} {
		if got := telemetryVersion(scenario.version); got != scenario.want {
			test.Errorf("系统大版本 = %q，期望 %q", got, scenario.want)
		}
	}
}
