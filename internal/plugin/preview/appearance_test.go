package preview

import (
	"runtime"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// TestResolveTheme 覆盖默认值、固定选项和未知值。
func TestResolveTheme(t *testing.T) {
	tests := []struct {
		value     string
		wantValue string
		want      core.Appearance
		wantErr   bool
	}{
		{value: "", wantValue: "system", want: core.AppearanceSystem},
		{value: "system", wantValue: "system", want: core.AppearanceSystem},
		{value: "light", wantValue: "light", want: core.AppearanceLight},
		{value: "dark", wantValue: "dark", want: core.AppearanceDark},
		{value: "sepia", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			choice, err := resolveTheme(tt.value)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveTheme(%q) error = nil", tt.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveTheme(%q) error = %v", tt.value, err)
			}
			if choice.value != tt.wantValue || choice.appearance != tt.want {
				t.Fatalf("resolveTheme(%q) = %+v", tt.value, choice)
			}
		})
	}
}

// TestResolveMaterial 覆盖默认值、固定选项和未知值。
func TestResolveMaterial(t *testing.T) {
	defaultValue := "none"
	if runtime.GOOS == "windows" {
		defaultValue = "mica"
	}

	tests := []struct {
		value     string
		wantValue string
		want      desktop.WindowMaterial
		wantErr   bool
	}{
		{value: "", wantValue: defaultValue},
		{value: "none", wantValue: "none", want: desktop.WindowMaterialNone},
		{value: "mica", wantValue: "mica", want: desktop.WindowMaterialMica},
		{value: "acrylic", wantValue: "acrylic", want: desktop.WindowMaterialAcrylic},
		{value: "tabbed", wantValue: "tabbed", want: desktop.WindowMaterialTabbed},
		{value: "glass", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			choice, err := resolveMaterial(tt.value)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveMaterial(%q) error = nil", tt.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveMaterial(%q) error = %v", tt.value, err)
			}
			if choice.value != tt.wantValue {
				t.Fatalf("resolveMaterial(%q).value = %q, want %q", tt.value, choice.value, tt.wantValue)
			}
			if tt.want != 0 && choice.material != tt.want {
				t.Fatalf("resolveMaterial(%q).material = %v, want %v", tt.value, choice.material, tt.want)
			}
		})
	}
}

// TestBootstrapMaterial 验证 Windows 上从云母合成通道启动，之后可切回实色。
func TestBootstrapMaterial(t *testing.T) {
	got := bootstrapMaterial(desktop.WindowMaterialNone)
	want := desktop.WindowMaterialNone
	if runtime.GOOS == "windows" {
		want = desktop.WindowMaterialMica
	}
	if got != want {
		t.Fatalf("bootstrapMaterial(None) = %v, want %v", got, want)
	}
	if got := bootstrapMaterial(desktop.WindowMaterialAcrylic); got != desktop.WindowMaterialAcrylic {
		t.Fatalf("bootstrapMaterial(Acrylic) = %v", got)
	}
}
