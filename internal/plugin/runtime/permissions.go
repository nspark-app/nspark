package runtime

import (
	"context"
	"slices"
	"sync"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

// CapabilityDecision 是首次敏感能力提示的明确结果。
type CapabilityDecision uint8

const (
	CapabilityCanceled CapabilityDecision = iota
	CapabilityGranted
	CapabilityDenied
)

// ConfirmCapability 仅在后台操作中调用。宿主负责展示提示、核对身份并保存决定。
type ConfirmCapability func(context.Context, Identity, string, uint64) (CapabilityDecision, error)

// 会话内同一能力首次调用共享确认结果，等待期间不持有桥的生命周期锁。
type permissionGate struct {
	identity      Identity
	policyVersion uint64
	confirm       ConfirmCapability
	pending       map[string]*permissionRequest
}

type permissionRequest struct {
	mu     sync.Mutex
	active *permissionAttempt
}

type permissionAttempt struct {
	done     chan struct{}
	decision CapabilityDecision
}

func newPermissionGate(identity Identity, declared, granted []string, options Options) (*permissionGate, []string) {
	if options.ConfirmCapability == nil || options.DynamicSearch || len(options.PendingCapabilities) == 0 {
		return nil, granted
	}
	gate := &permissionGate{
		identity: identity, policyVersion: options.PolicyVersion,
		confirm: options.ConfirmCapability, pending: make(map[string]*permissionRequest),
	}
	methods := slices.Clone(granted)
	for _, name := range declared {
		if capability.NeedsConfirmation(name) && slices.Contains(options.PendingCapabilities, name) && !slices.Contains(granted, name) {
			gate.pending[name] = &permissionRequest{}
			methods = append(methods, name)
		}
	}
	return gate, methods
}

func (gate *permissionGate) allow(ctx context.Context, name string) bool {
	if ctx.Err() != nil {
		return false
	}
	if gate == nil || gate.pending[name] == nil {
		return true
	}
	request := gate.pending[name]
	request.mu.Lock()
	attempt := request.active
	if attempt == nil {
		attempt = &permissionAttempt{done: make(chan struct{})}
		request.active = attempt
		request.mu.Unlock()
		decision, err := gate.confirm(ctx, gate.identity, name, gate.policyVersion)
		if err != nil || decision > CapabilityDenied {
			decision = CapabilityCanceled
		}
		request.mu.Lock()
		attempt.decision = decision
		close(attempt.done)
		if decision == CapabilityCanceled {
			request.active = nil
		}
		request.mu.Unlock()
		return decision == CapabilityGranted && ctx.Err() == nil
	}
	request.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-attempt.done:
		return attempt.decision == CapabilityGranted && ctx.Err() == nil
	}
}
