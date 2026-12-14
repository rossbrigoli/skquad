package storage

// S-389: the ceiling check and the grant writes serialize on the resource
// row. A ceiling update locks the row (FOR UPDATE) and checks every grant
// on it against the new ceiling in the same transaction; a grant write
// locks each constrained grant's resource row (FOR SHARE) and checks the
// grant against the ceiling it then reads. Whichever commits second sees
// the other's write, so a narrower ceiling can never be left with a wider
// grant behind it. The HTTP handlers still check first, for a fast answer
// before any side effect; the store check is the one that holds.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
)

// GrantCeilingError is a grant write refused because the grant's
// constraints exceed its resource's policy ceiling as read under the
// resource row lock.
type GrantCeilingError struct {
	ResourceType domain.ResourceType
	ResourceID   string
	Violations   egresspolicy.Violations
}

func (e *GrantCeilingError) Error() string {
	return fmt.Sprintf("grant on %s/%s exceeds the resource policy ceiling: %s", e.ResourceType, e.ResourceID, e.Violations.Error())
}

// CeilingGrantConflict is one existing grant that a proposed ceiling
// would leave wider than the ceiling.
type CeilingGrantConflict struct {
	AgentID    string
	GrantID    string
	Violations egresspolicy.Violations
}

// CeilingConflictsError is a resource update refused because existing
// grants exceed its new ceiling.
type CeilingConflictsError struct {
	Conflicts []CeilingGrantConflict
}

func (e *CeilingConflictsError) Error() string {
	return fmt.Sprintf("%d existing grant(s) exceed the new policy ceiling", len(e.Conflicts))
}

type uncheckedGrantWritesKey struct{}

// WithUncheckedGrantWrites turns off the S-389 ceiling re-check for grant
// writes made with ctx. It exists for tests that plant rows a ceiling
// would refuse (legacy data, secret-stripping fixtures). No production
// code calls it; TestUncheckedGrantWritesOnlyInTests enforces that.
func WithUncheckedGrantWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, uncheckedGrantWritesKey{}, true)
}

func grantChecksOff(ctx context.Context) bool {
	off, _ := ctx.Value(uncheckedGrantWritesKey{}).(bool)
	return off
}

// constrainedGrant reports whether a grant carries constraints that need
// checking against the ceiling (empty constraints inherit it).
func constrainedGrant(constraints json.RawMessage) bool {
	return len(constraints) != 0 && string(constraints) != "{}"
}

// grantCeilingTargets returns the constrained grants of perms in resource
// order (type, then id), the lock order every writer uses.
func grantCeilingTargets(perms []domain.AgentPermission) []domain.AgentPermission {
	out := make([]domain.AgentPermission, 0, len(perms))
	for _, p := range perms {
		if constrainedGrant(p.Constraints) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b domain.AgentPermission) int {
		if c := strings.Compare(string(domain.CanonicalResourceType(a.ResourceType)), string(domain.CanonicalResourceType(b.ResourceType))); c != 0 {
			return c
		}
		return strings.Compare(a.ResourceID, b.ResourceID)
	})
	return out
}

// grantViolationsFor checks one grant against a resource.
func grantViolationsFor(resource *domain.RegistryResource, constraints json.RawMessage) egresspolicy.Violations {
	return egresspolicy.GrantViolations(string(resource.Type), resource.EndpointConfig, resource.PolicyCeiling, constraints)
}

// ceilingConflictsFor lists the grants that exceed resource's ceiling.
func ceilingConflictsFor(resource *domain.RegistryResource, perms []*domain.AgentPermission) []CeilingGrantConflict {
	var out []CeilingGrantConflict
	for _, p := range perms {
		if v := grantViolationsFor(resource, p.Constraints); len(v) > 0 {
			out = append(out, CeilingGrantConflict{AgentID: p.AgentID, GrantID: p.ID, Violations: v})
		}
	}
	return out
}

// checkGrantCeilingsTx locks the resource row of each constrained grant
// in perms (FOR SHARE, in resource order) and checks the grant against
// the ceiling it reads there. A ceiling update holding the row waits for
// this transaction, and this one waits for it, so the check always sees
// the ceiling that will be in force when the grant commits.
//
// A grant whose resource row is missing is not checked: whether the
// resource exists is the caller's check, and there is no ceiling to hold.
func checkGrantCeilingsTx(ctx context.Context, tx pgx.Tx, perms []domain.AgentPermission) error {
	if grantChecksOff(ctx) {
		return nil
	}
	for _, p := range grantCeilingTargets(perms) {
		typ := domain.CanonicalResourceType(p.ResourceType)
		resource := domain.RegistryResource{Type: typ, ID: p.ResourceID}
		var config, ceiling []byte
		err := tx.QueryRow(ctx, `
			SELECT endpoint_config, policy_ceiling
			FROM registry_resources
			WHERE type = $1 AND id = $2
			FOR SHARE
		`, typ, p.ResourceID).Scan(&config, &ceiling)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return mapPgErr(err)
		}
		resource.EndpointConfig, resource.PolicyCeiling = config, ceiling
		if v := grantViolationsFor(&resource, p.Constraints); len(v) > 0 {
			return &GrantCeilingError{ResourceType: typ, ResourceID: p.ResourceID, Violations: v}
		}
	}
	return nil
}

// checkResourceGrantsTx checks every grant on resource against its new
// ceiling and config. The caller holds the resource row FOR UPDATE.
func checkResourceGrantsTx(ctx context.Context, tx pgx.Tx, resource *domain.RegistryResource) error {
	perms, err := listPermissionsByResource(ctx, tx, resource.Type, resource.ID)
	if err != nil {
		return err
	}
	if conflicts := ceilingConflictsFor(resource, perms); len(conflicts) > 0 {
		return &CeilingConflictsError{Conflicts: conflicts}
	}
	return nil
}

// checkGrantCeilingsLocked is checkGrantCeilingsTx for the memory store;
// the caller holds m.mu, which serializes it with resource updates.
func (m *MemoryStore) checkGrantCeilingsLocked(ctx context.Context, perms []domain.AgentPermission) error {
	if grantChecksOff(ctx) {
		return nil
	}
	for _, p := range grantCeilingTargets(perms) {
		typ := domain.CanonicalResourceType(p.ResourceType)
		resource, ok := m.resources[p.ResourceID]
		if !ok || resource.Type != typ {
			continue
		}
		if v := grantViolationsFor(resource, p.Constraints); len(v) > 0 {
			return &GrantCeilingError{ResourceType: typ, ResourceID: p.ResourceID, Violations: v}
		}
	}
	return nil
}
