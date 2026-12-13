package windows

import (
	"strconv"

	win "golang.org/x/sys/windows"
)

// TelemetryVersion 只提供系统大版本，不上报构建号、补丁号或版本名称。
func TelemetryVersion() string {
	return telemetryVersion(win.RtlGetVersion())
}

func telemetryVersion(version *win.OsVersionInfoEx) string {
	if version == nil || version.MajorVersion == 0 {
		return "unknown"
	}
	// Windows 11 客户端沿用 NT 10.0，不能按构建号给服务器版本贴上客户端标签。
	const workstation = 1
	if version.ProductType == workstation && version.MajorVersion == 10 && version.BuildNumber >= 22000 {
		return "11"
	}
	return strconv.FormatUint(uint64(version.MajorVersion), 10)
}
