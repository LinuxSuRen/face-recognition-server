package guard

import (
	"context"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// TrustPolicy is the resolved set of faces the guard may trust.
//
// With TrustModeAll every enrolled employee and every platform-bound face
// counts as trusted, preserving the original behaviour. TrustModeAllowlist
// narrows it to the employees an admin selected: anybody else — including
// colleagues that are enrolled but not on the list — is treated as a
// stranger, which is what arms the "no trusted person in view" trigger.
type TrustPolicy struct {
	Mode        string
	EmployeeIDs map[int64]struct{}
}

// LoadTrustPolicy resolves the persisted trust settings.
func LoadTrustPolicy(ctx context.Context, st *store.Store) TrustPolicy {
	settings := LoadSettings(ctx, st)
	policy := TrustPolicy{Mode: settings.TrustMode}
	if settings.TrustMode == TrustModeAllowlist {
		policy.EmployeeIDs = make(map[int64]struct{}, len(settings.TrustedEmployeeIDs))
		for _, id := range settings.TrustedEmployeeIDs {
			policy.EmployeeIDs[id] = struct{}{}
		}
	}
	return policy
}

// Trusts reports whether faces enrolled for employeeID are trusted.
// Platform-account faces carry negative ids and are therefore only trusted in
// TrustModeAll.
func (p TrustPolicy) Trusts(employeeID int64) bool {
	if p.Mode != TrustModeAllowlist {
		return true
	}
	_, trusted := p.EmployeeIDs[employeeID]
	return trusted
}

// IsAllowlist reports whether the policy is the narrowed mode.
func (p TrustPolicy) IsAllowlist() bool { return p.Mode == TrustModeAllowlist }
