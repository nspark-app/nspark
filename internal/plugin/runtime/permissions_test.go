package runtime

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

func TestPermissionGateCoalescesConcurrentConfirmation(test *testing.T) {
	started := make(chan struct{})
	finish := make(chan struct{})
	var calls atomic.Int32
	options := Options{
		PendingCapabilities: []string{capability.FilesystemRead},
		PolicyVersion:       7,
		ConfirmCapability: func(_ context.Context, identity Identity, name string, version uint64) (CapabilityDecision, error) {
			calls.Add(1)
			if identity.PluginID != "dev.example.plugin" || name != capability.FilesystemRead || version != 7 {
				test.Errorf("confirmation identity = %+v, capability = %q, policy version = %d", identity, name, version)
			}
			close(started)
			<-finish
			return CapabilityGranted, nil
		},
	}
	gate, _ := newPermissionGate(Identity{PluginID: "dev.example.plugin"},
		[]string{capability.FilesystemRead}, nil, options)
	results := make(chan bool, 2)
	for range 2 {
		go func() { results <- gate.allow(test.Context(), capability.FilesystemRead) }()
	}
	<-started
	close(finish)
	for range 2 {
		if !<-results {
			test.Fatal("concurrent request was not granted")
		}
	}
	if calls.Load() != 1 {
		test.Fatalf("confirmation called %d times, want one", calls.Load())
	}
}

func TestPermissionGateCachesDenialAndRetriesCancellation(test *testing.T) {
	var calls atomic.Int32
	options := Options{
		PendingCapabilities: []string{capability.ProcessLaunch},
		ConfirmCapability: func(context.Context, Identity, string, uint64) (CapabilityDecision, error) {
			if calls.Add(1) == 1 {
				return CapabilityDenied, nil
			}
			return CapabilityCanceled, nil
		},
	}
	gate, _ := newPermissionGate(Identity{}, []string{capability.ProcessLaunch}, nil, options)
	if gate.allow(test.Context(), capability.ProcessLaunch) {
		test.Fatal("denied request was allowed")
	}
	if gate.allow(test.Context(), capability.ProcessLaunch) {
		test.Fatal("cached denial was allowed")
	}
	if calls.Load() != 1 {
		test.Fatalf("cached denial prompted %d times, want one", calls.Load())
	}

	gate, _ = newPermissionGate(Identity{}, []string{capability.ProcessLaunch}, nil, Options{
		PendingCapabilities: []string{capability.ProcessLaunch},
		ConfirmCapability: func(context.Context, Identity, string, uint64) (CapabilityDecision, error) {
			if calls.Add(1) == 2 {
				return CapabilityCanceled, nil
			}
			return CapabilityGranted, nil
		},
	})
	if gate.allow(test.Context(), capability.ProcessLaunch) {
		test.Fatal("canceled request was allowed")
	}
	if !gate.allow(test.Context(), capability.ProcessLaunch) {
		test.Fatal("request did not retry after cancellation")
	}
}

func TestPermissionGateRejectsLateConfirmation(test *testing.T) {
	ctx, cancel := context.WithCancel(test.Context())
	started := make(chan struct{})
	finish := make(chan struct{})
	gate, _ := newPermissionGate(Identity{}, []string{capability.FilesystemWrite}, nil, Options{
		PendingCapabilities: []string{capability.FilesystemWrite},
		ConfirmCapability: func(context.Context, Identity, string, uint64) (CapabilityDecision, error) {
			close(started)
			<-finish
			return CapabilityGranted, nil
		},
	})
	result := make(chan bool, 1)
	go func() { result <- gate.allow(ctx, capability.FilesystemWrite) }()
	<-started
	cancel()
	close(finish)
	if <-result {
		test.Fatal("late confirmation allowed a canceled operation")
	}
}
