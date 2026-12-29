package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

var (
	ErrInvalidResolver           = errors.New("identity resolver is invalid")
	ErrInvalidActorID            = errors.New("identity actor reference is invalid")
	ErrActorNotFound             = errors.New("identity actor was not found")
	ErrRoleNotFound              = errors.New("identity role was not found")
	ErrRoleDisabled              = errors.New("identity role is disabled")
	ErrInvalidActorState         = errors.New("persisted actor state is invalid")
	ErrInvalidRoleState          = errors.New("persisted role state is invalid")
	ErrInvalidPermissionSet      = errors.New("persisted permission data is invalid")
	ErrInvalidInstallationID     = errors.New("identity installation reference is invalid")
	ErrOwnerBindingInvalid       = errors.New("persisted installation owner binding is invalid")
	ErrOwnerInstallationMismatch = errors.New("owner binding belongs to a different installation")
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
	return resolve(ctx, tx, actorID, "", ownerReserved)
}

// ResolveForInstallation resolves current permissions and asserts owner
// authority only through the live StoreLease capability minted by the
// unlocked Vault that owns tx. A lease or transaction cannot be supplied by a
// request field, and this function is not a public authentication mechanism.
func ResolveForInstallation(ctx context.Context, tx *sql.Tx, actorID ActorID, lease *keycustody.StoreLease, ownerReserved []authorization.Permission) (authorization.Principal, authorization.Policy, error) {
	if lease == nil || !lease.OwnsTransaction(tx) {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidResolver
	}
	installationID, err := lease.InstallationID()
	if err != nil || !validStableID(installationID) {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidInstallationID
	}
	return resolve(ctx, tx, actorID, installationID, ownerReserved)
}

func resolve(ctx context.Context, tx *sql.Tx, actorID ActorID, installationID string, ownerReserved []authorization.Permission) (authorization.Principal, authorization.Policy, error) {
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
	if roleEnabled == 0 {
		return authorization.Principal{}, authorization.Policy{}, ErrRoleDisabled
	}
	ownerAuthority := false
	if installationID != "" {
		ownerAuthority, err = resolveOwnerAuthority(ctx, tx, actorID, installationID, actorEnabled == 1)
		if err != nil {
			return authorization.Principal{}, authorization.Policy{}, err
		}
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
		OwnerAuthority: ownerAuthority,
	})
	if err != nil {
		return authorization.Principal{}, authorization.Policy{}, ErrInvalidPermissionSet
	}
	return principal, policy, nil
}

func resolveOwnerAuthority(ctx context.Context, tx *sql.Tx, actorID ActorID, installationID string, actorEnabled bool) (bool, error) {
	var bindingCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&bindingCount); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, ErrOwnerBindingInvalid
	}
	if bindingCount == 0 {
		return false, nil
	}
	if bindingCount != 1 {
		return false, ErrOwnerBindingInvalid
	}
	var boundInstallationID, boundActorID, method, origin, credentialID, enrolledAt string
	var credentialGeneration int64
	err := tx.QueryRowContext(ctx, `SELECT installation_id, actor_id, enrollment_method, enrollment_origin, enrollment_credential_id, enrollment_credential_generation, enrolled_at FROM installation_owner_bindings WHERE binding_id = 1`).Scan(
		&boundInstallationID, &boundActorID, &method, &origin, &credentialID, &credentialGeneration, &enrolledAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrOwnerBindingInvalid
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, ErrOwnerBindingInvalid
	}
	if !validStableID(boundInstallationID) || !validStableID(boundActorID) || !validStableID(credentialID) ||
		method != "password" || origin != "attended_local_setup" || credentialGeneration < 1 || !validOwnerTimestamp(enrolledAt) {
		return false, ErrOwnerBindingInvalid
	}
	if boundInstallationID != installationID {
		return false, ErrOwnerInstallationMismatch
	}
	evidenceExists, err := ownerCredentialEvidenceExists(ctx, tx, boundActorID, credentialID, credentialGeneration)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, ErrOwnerBindingInvalid
	}
	if !evidenceExists {
		return false, ErrOwnerBindingInvalid
	}
	if boundActorID != string(actorID) || !actorEnabled {
		return false, nil
	}
	available, err := hasEligiblePasswordCredential(ctx, tx, actorID)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, ErrOwnerBindingInvalid
	}
	return available, nil
}

func ownerCredentialEvidenceExists(ctx context.Context, tx *sql.Tx, actorID, credentialID string, generation int64) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM actor_password_credentials
		WHERE credential_id = ? AND actor_id = ? AND method = 'password' AND generation >= ?
	)`, credentialID, actorID, generation).Scan(&exists)
	return exists == 1, err
}

func hasEligiblePasswordCredential(ctx context.Context, tx *sql.Tx, actorID ActorID) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT credential_id, actor_id, method, method_version, verifier_format_version,
		algorithm, algorithm_version, profile_id, typeof(salt), salt, typeof(verifier), verifier,
		time_cost, memory_kib, parallelism, state, generation, created_at, disabled_at, revoked_at
		FROM actor_password_credentials WHERE actor_id = ? AND state = 'enabled'`, string(actorID))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var credentialID, storedActorID, method, algorithm, profileID string
	var saltType, verifierType, state, createdAt string
	var salt, verifier []byte
	var methodVersion, formatVersion, algorithmVersion, timeCost, memoryKiB, parallelism, generation int64
	var disabledAt, revokedAt sql.NullString
	if err := rows.Scan(&credentialID, &storedActorID, &method, &methodVersion, &formatVersion,
		&algorithm, &algorithmVersion, &profileID, &saltType, &salt, &verifierType, &verifier,
		&timeCost, &memoryKiB, &parallelism, &state, &generation, &createdAt, &disabledAt, &revokedAt); err != nil {
		return false, err
	}
	if !validOwnerCredentialRecord(credentialID, storedActorID, string(actorID), method, methodVersion, formatVersion,
		algorithm, algorithmVersion, profileID, saltType, salt, verifierType, verifier,
		timeCost, memoryKiB, parallelism, state, generation, createdAt, disabledAt, revokedAt) {
		return false, nil
	}
	if rows.Next() {
		return false, nil
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func validOwnerCredentialRecord(credentialID, storedActorID, actorID, method string, methodVersion, formatVersion int64,
	algorithm string, algorithmVersion int64, profileID, saltType string, salt []byte, verifierType string, verifier []byte,
	timeCost, memoryKiB, parallelism int64, state string, generation int64, createdAt string,
	disabledAt, revokedAt sql.NullString) bool {
	if !validStableID(credentialID) || storedActorID != actorID || method != "password" || methodVersion != 1 ||
		formatVersion != 1 || algorithm != "argon2id" || algorithmVersion != 19 || state != "enabled" || generation < 1 ||
		saltType != "blob" || len(salt) != 16 || verifierType != "blob" || len(verifier) != 32 ||
		disabledAt.Valid || revokedAt.Valid || !validOwnerTimestamp(createdAt) {
		return false
	}
	return (profileID == "argon2id-19mib-t2-p1" && timeCost == 2 && memoryKiB == 19456 && parallelism == 1) ||
		(profileID == "argon2id-9mib-t4-p1" && timeCost == 4 && memoryKiB == 9216 && parallelism == 1)
}

func validOwnerTimestamp(value string) bool {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !parsed.IsZero()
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
