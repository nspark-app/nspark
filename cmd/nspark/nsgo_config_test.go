package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/project"

	"github.com/nspark-dev/nspark/internal/app"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// TestNSGoConfigAssociatesNSParkPackage 固定 Windows 安装程序的文件关联声明。
// 声明缺失时安装后不会注册 .nspp，双击包文件的入口会静默失效；
// 这里同时要求扩展名与运行时的安装包后缀一致，避免两处定义漂移。
func TestNSGoConfigAssociatesNSParkPackage(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller() failed")
	}
	config, err := project.Load(filepath.Dir(sourceFile))
	if err != nil {
		t.Fatalf("project.Load() error = %v", err)
	}

	if config.Version != app.Version {
		t.Fatalf("nsgo.yaml version %q 与 app.Version %q 不一致", config.Version, app.Version)
	}

	extension := strings.TrimPrefix(install.Extension, ".")
	for _, fileType := range config.FileTypes {
		for _, declared := range fileType.Extensions {
			if strings.EqualFold(declared, extension) {
				return
			}
		}
	}
	t.Fatalf("nsgo.yaml 未声明 %s 文件关联", install.Extension)
}
