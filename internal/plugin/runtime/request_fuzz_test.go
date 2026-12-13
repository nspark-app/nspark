package runtime

import (
	"encoding/json/v2"
	"reflect"
	"testing"
)

// FuzzDecodeHostRequests 验证各 Host API 请求解码器能安全拒绝任意 JSON 值。
// fuzz 只调用纯解码函数，不创建窗口、文件或辅助进程；输入限长避免测试自身
// 占用无界资源。每个解码器都要求失败时返回零值，避免调用方误用半份请求。
func FuzzDecodeHostRequests(fuzz *testing.F) {
	seeds := []struct {
		data []byte
		mode byte
	}{
		{data: []byte(`{"version":1,"export":"Panel"}`), mode: 0},
		{data: []byte(`{"version":1,"windowId":"win_test","operation":"close"}`), mode: 1},
		{data: []byte(`{"version":1,"processId":"helper","args":["--safe"]}`), mode: 2},
		{data: []byte(`{"version":1,"processId":"proc_ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"}`), mode: 3},
		{data: []byte(`{"version":1,"path":"C:\\temp\\input.txt"}`), mode: 4},
		{data: []byte(`{"version":1,"path":"C:\\temp\\output.txt","data":"hello"}`), mode: 5},
		{data: []byte(`{"version":1,"unknown":true}`), mode: 0},
		{data: []byte(`not-json`), mode: 3},
	}
	for _, seed := range seeds {
		fuzz.Add(seed.data, seed.mode)
	}

	fuzz.Fuzz(func(test *testing.T, data []byte, mode byte) {
		if len(data) > 128<<10 {
			return
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return
		}

		switch mode % 6 {
		case 0:
			request, err := decodeWindowCreateRequest(value)
			if err != nil && !reflect.DeepEqual(request, windowCreateRequest{}) {
				test.Fatalf("窗口创建请求失败时返回了半份数据: %+v", request)
			}
		case 1:
			request, err := decodeWindowManageRequest(value)
			if err != nil && !reflect.DeepEqual(request, windowManageRequest{}) {
				test.Fatalf("窗口管理请求失败时返回了半份数据: %+v", request)
			}
		case 2:
			request, err := decodeProcessLaunchRequest(value)
			if err != nil && !reflect.DeepEqual(request, processLaunchRequest{}) {
				test.Fatalf("辅助程序启动请求失败时返回了半份数据: %+v", request)
			}
		case 3:
			request, err := decodeProcessWaitRequest(value)
			if err != nil && !reflect.DeepEqual(request, processWaitRequest{}) {
				test.Fatalf("辅助程序等待请求失败时返回了半份数据: %+v", request)
			}
		case 4:
			request, err := decodeFilesystemReadRequest(value)
			if err != nil && !reflect.DeepEqual(request, filesystemReadRequest{}) {
				test.Fatalf("文件读取请求失败时返回了半份数据: %+v", request)
			}
		case 5:
			request, err := decodeFilesystemWriteRequest(value)
			if err != nil && !reflect.DeepEqual(request, filesystemWriteRequest{}) {
				test.Fatalf("文件写入请求失败时返回了半份数据: %+v", request)
			}
		}
	})
}
