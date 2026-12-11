//go:build windows

package windows

import "testing"

// TestSetWindowAppUserModelIDRejectsInvalidInput 验证空句柄与空 ID 不会调用系统 API。
func TestSetWindowAppUserModelIDRejectsInvalidInput(t *testing.T) {
	if err := SetWindowAppUserModelID(0, "nspark.plugin.dev.example"); err == nil {
		t.Fatal("空 HWND 应返回错误")
	}
	if err := SetWindowAppUserModelID(1, ""); err == nil {
		t.Fatal("空 AppUserModelID 应返回错误")
	}
}
