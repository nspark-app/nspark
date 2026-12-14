package capability

import (
	"slices"
	"testing"
)

func TestSupportedIncludesImplementedCapabilities(t *testing.T) {
	t.Parallel()
	want := []string{
		Storage, Resource, Network, OpenURL, FilesystemRead, FilesystemWrite,
		WindowCreateManage, ProcessLaunch, ProcessQuery, BackgroundRunning,
	}
	got := Supported()
	if !slices.Equal(got, want) {
		t.Fatalf("Supported() = %v, want %v", got, want)
	}
	if len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Fatalf("Supported() contains duplicates: %v", got)
	}
}
