package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
)

var (
	ErrInvalidResolver      = errors.New("identity resolver is invalid")
	ErrInvalidActorID       = errors.New("identity actor reference is invalid")
	ErrActorNotFound        = errors.New("identity actor was not found")
	ErrRoleNotFound         = errors.New("identity role was not found")
	ErrRoleDisabled         = errors.New("identity role is disabled")
	ErrInvalidActorState    = errors.New("persisted actor state is invalid")
	ErrInvalidRoleState     = errors.New("persisted role state is invalid")
	ErrInvalidPermissionSet = errors.New("persisted permission data is invalid")
)

// ActorID is an opaque reference for trusted internal callers, not an
// authentication credential or a public login mechanism.
type ActorID string

func ParseActorID(value string) (ActorID, error) {
	if !validStableID(value) {
		return "", ErrInvalidActorID
	}
	return ActorID(value), nil
}

func (actorID ActorID) String() string {
	return string(actorID)
}

// Resolve reads the current actor, role, grants, and overrides from the
// caller-owned transaction. It never asserts installation-bound owner status.
func Resolve(ctx context.Context, tx *sql.Tx, actorID ActorID, ownerReserved []authorization.Permission) (authorization.Principal, authorization.Policy, error) {
	if ctx == nil || tx == nil {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidResolver
	}
	if !validStableID(string(actorID)) {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidActorID
	}

	var actorEnabled int
	var roleID string
	err := tx.QueryRowContext(ctx, `SELECT is_enabled, role_id FROM actors WHERE actor_id = ?`, string(actorID)).Scan(&actorEnabled, &roleID)
	if errors.Is(err, sql.ErrNoRows) {
		return authorization.Principal{}, authorization.Policy{}, ErrActorNotFound
	}
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, err
	}
	if actorEnabled != 0 && actorEnabled != 1 {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidActorState
	}
	if !validStableID(roleID) {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidPermissionSet
	}

	var roleEnabled int
	err = tx.QueryRowContext(ctx, `SELECT is_enabled FROM roles WHERE role_id = ?`, roleID).Scan(&roleEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return authorization.Principal{}, authorization.Policy{}, ErrRoleNotFound
	}
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, err
	}
	if roleEnabled != 0 && roleEnabled != 1 {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidRoleState
	}

	grants, err := readRoleGrants(ctx, tx, authorization.RoleID(roleID))
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, err
	}
	overrides, err := readActorOverrides(ctx, tx, actorID)
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, err
	}
	policy, err := authorization.NewPolicy(authorization.PolicyInput{
		RoleGrants:    map[authorization.RoleID][]authorization.Permission{authorization.RoleID(roleID): grants},
		OwnerReserved: ownerReserved,
	})
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidPermissionSet
	}
	state := authorization.ActorActive
	if actorEnabled == 0 {
		state = authorization.ActorDisabled
	}
	principal, err := authorization.NewPrincipal(authorization.PrincipalInput{
		UserID:         authorization.UserID(actorID),
		RoleID:         authorization.RoleID(roleID),
		State:          state,
		Overrides:      overrides,
		OwnerAuthority: false,
	})
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidPermissionSet
	}
	if roleEnabled == 0 {
		return authorization.Principal{}, authorization.Policy{}, ErrRoleDisabled
	}
	return principal, policy, nil
}

func readRoleGrants(ctx context.Context, tx *sql.Tx, roleID authorization.RoleID) ([]authorization.Permission, error) {
	rows, err := tx.QueryContext(ctx, `SELECT permission_id FROM role_permission_grants WHERE role_id = ? ORDER BY permission_id`, string(roleID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	permissions := make([]authorization.Permission, 0)
	for rows.Next() {
		var permission string
		if err := rows.Scan(&permission); err != nil {
			return nil, ErrInvalidPermissionSet
		}
		permissions = append(permissions, authorization.Permission(permission))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return permissions, nil
}

func readActorOverrides(ctx context.Context, tx *sql.Tx, actorID ActorID) (map[authorization.Permission]authorization.Override, error) {
	rows, err := tx.QueryContext(ctx, `SELECT permission_id, effect FROM actor_permission_overrides WHERE actor_id = ? ORDER BY permission_id`, string(actorID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	overrides := make(map[authorization.Permission]authorization.Override)
	for rows.Next() {
		var permission, effect string
		if err := rows.Scan(&permission, &effect); err != nil {
			return nil, ErrInvalidPermissionSet
		}
		var override authorization.Override
		switch effect {
		case "allow":
			override = authorization.OverrideAllow
		case "deny":
			override = authorization.OverrideDeny
		default:
			return nil, ErrInvalidPermissionSet
		}
		overrides[authorization.Permission(permission)] = override
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return overrides, nil
}

func validStableID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}
