package capability

import (
	"slices"
	"testing"
)

func TestSupportedIncludesImplementedCapabilities(t *testing.T) {
	t.Parallel()
	want := []string{
		Storage, Resource, Network, OpenURL, ClipboardRead, ClipboardWrite, FilesystemRead, FilesystemWrite,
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

func TestCanUseClipboardRequiresBothCapabilities(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name     string
		granted  []string
		wantOpen bool
	}{
		{name: "neither"},
		{name: "read only", granted: []string{ClipboardRead}},
		{name: "write only", granted: []string{ClipboardWrite}},
		{name: "both", granted: []string{ClipboardRead, ClipboardWrite}, wantOpen: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := CanUseClipboard(testCase.granted); got != testCase.wantOpen {
				t.Fatalf("CanUseClipboard(%v) = %t, want %t", testCase.granted, got, testCase.wantOpen)
			}
		})
	}
}
