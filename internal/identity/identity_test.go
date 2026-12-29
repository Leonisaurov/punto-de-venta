package identity

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	testActorID = ActorID("00000000000000000000000000000001")
	testRoleID  = "0000000000000000000000000000000a"
	otherRoleID = "0000000000000000000000000000000b"
)

type identityFixture struct {
	store *storage.Store
	path  string
	key   []byte
}

func newIdentityFixture(t *testing.T, roleName string, grants ...authorization.Permission) *identityFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "identity.sqlite")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate synthetic identity database key: %v", err)
	}
	store, err := storage.Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted identity fixture: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	fixture := &identityFixture{store: store, path: path, key: key}
	fixture.seedRole(t, testRoleID, roleName, true, grants...)
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, string(testActorID), testRoleID)
		return err
	}); err != nil {
		t.Fatalf("seed synthetic actor: %v", err)
	}
	return fixture
}

func (fixture *identityFixture) seedRole(t *testing.T, roleID, name string, enabled bool, grants ...authorization.Permission) {
	t.Helper()
	enabledValue := 0
	if enabled {
		enabledValue = 1
	}
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, ?, ?)`, roleID, name, enabledValue); err != nil {
			return err
		}
		for _, permission := range grants {
			if _, err := tx.ExecContext(context.Background(), `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(permission)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed synthetic role %q: %v", name, err)
	}
}

func TestResolveRejectsMissingActorRoleAndDisabledRole(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "cashier", authorization.PermissionCatalogRead)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, _, err := Resolve(ctx, tx, ActorID("00000000000000000000000000000099"), nil)
		if !errors.Is(err, ErrActorNotFound) {
			return errors.New("missing actor was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("resolve absent actor: %v", err)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE roles SET is_enabled = 0 WHERE role_id = ?`, testRoleID); err != nil {
			return err
		}
		_, _, err := Resolve(ctx, tx, testActorID, nil)
		if !errors.Is(err, ErrRoleDisabled) {
			return errors.New("disabled assigned role was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("resolve disabled role: %v", err)
	}

	rollback := errors.New("rollback malformed reference fixture")
	err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE actors SET role_id = ? WHERE actor_id = ?`, otherRoleID, string(testActorID)); err != nil {
			return err
		}
		_, _, err := Resolve(ctx, tx, testActorID, nil)
		if !errors.Is(err, ErrRoleNotFound) {
			return errors.New("actor with missing assigned role was not rejected")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback missing-role fixture = %v; want callback rollback error", err)
	}
}

func TestResolveUsesPersistentActorStateAndRolePermissionPrecedence(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "cashier", authorization.PermissionCatalogRead)
	resolve := func(permission authorization.Permission) authorization.Decision {
		t.Helper()
		var decision authorization.Decision
		if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
			principal, policy, err := Resolve(ctx, tx, testActorID, nil)
			if err != nil {
				return err
			}
			decision = authorization.Evaluate(policy, &principal, permission)
			return nil
		}); err != nil {
			t.Fatalf("resolve current permission %q: %v", permission, err)
		}
		return decision
	}

	if decision := resolve(authorization.PermissionCatalogRead); !decision.Allowed || decision.Reason != authorization.ReasonRoleGrant {
		t.Fatalf("inherited role grant decision = %+v; want role grant", decision)
	}
	if decision := resolve(authorization.PermissionCatalogCreate); decision.Allowed || decision.Reason != authorization.ReasonDefaultDeny {
		t.Fatalf("ungranted permission decision = %+v; want default denial", decision)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'allow')`, string(testActorID), string(authorization.PermissionCatalogCreate)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("persist individual allow override: %v", err)
	}
	if decision := resolve(authorization.PermissionCatalogCreate); !decision.Allowed || decision.Reason != authorization.ReasonUserAllow {
		t.Fatalf("individual allow decision = %+v; want user override", decision)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'deny')`, string(testActorID), string(authorization.PermissionCatalogRead))
		return err
	}); err != nil {
		t.Fatalf("persist individual deny override: %v", err)
	}
	if decision := resolve(authorization.PermissionCatalogRead); decision.Allowed || decision.Reason != authorization.ReasonUserDeny {
		t.Fatalf("individual deny decision = %+v; want deny over role grant", decision)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, string(testActorID)); err != nil {
			return err
		}
		principal, policy, err := Resolve(ctx, tx, testActorID, nil)
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogCreate)
		if decision.Allowed || decision.Reason != authorization.ReasonDisabledPrincipal {
			return errors.New("disabled actor did not fail authorization")
		}
		return nil
	}); err != nil {
		t.Fatalf("resolve disabled actor: %v", err)
	}
}

func TestResolveRejectsUnknownPersistedPermissionsAndKeepsUnknownRequestsDenied(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "cashier", authorization.PermissionCatalogRead)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, 'catalog.future')`, testRoleID)
		return err
	}); err != nil {
		t.Fatalf("persist unknown synthetic role grant: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, _, err := Resolve(ctx, tx, testActorID, nil)
		if !errors.Is(err, ErrInvalidPermissionSet) {
			return errors.New("unknown persisted role grant was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("reject unknown persisted grant: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = 'catalog.future'`, testRoleID)
		return err
	}); err != nil {
		t.Fatalf("remove malformed synthetic grant: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, 'catalog.future', 'allow')`, string(testActorID))
		return err
	}); err != nil {
		t.Fatalf("persist unknown synthetic override: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, _, err := Resolve(ctx, tx, testActorID, nil)
		if !errors.Is(err, ErrInvalidPermissionSet) {
			return errors.New("unknown persisted override was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("reject unknown persisted override: %v", err)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM actor_permission_overrides WHERE actor_id = ?`, string(testActorID)); err != nil {
			return err
		}
		principal, policy, err := Resolve(ctx, tx, testActorID, nil)
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.Permission("catalog.future"))
		if decision.Allowed || decision.Reason != authorization.ReasonUnknownPermission {
			return errors.New("unknown requested permission was not denied")
		}
		return nil
	}); err != nil {
		t.Fatalf("deny unknown requested permission: %v", err)
	}
}

func TestOwnerNamedRoleAndIndividualAllowCannotAssertOwnerAuthority(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "owner", authorization.PermissionCatalogRead)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'allow')`, string(testActorID), string(authorization.PermissionCatalogRead))
		return err
	}); err != nil {
		t.Fatalf("persist individual owner-reserved allow: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		principal, policy, err := Resolve(ctx, tx, testActorID, []authorization.Permission{authorization.PermissionCatalogRead})
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead)
		if decision.Allowed || decision.Reason != authorization.ReasonOwnerReserved {
			return errors.New("owner-named role or individual allow established reserved authority")
		}
		return nil
	}); err != nil {
		t.Fatalf("protect reserved permission from ordinary identity state: %v", err)
	}
}

func TestResolveForInstallationRequiresMatchingBindingAndActiveCredential(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "owner", authorization.PermissionCatalogRead, authorization.PermissionCatalogArchive)
	installationID := "000000000000000000000000000000aa"
	seedOwnerCredentialAndBinding(t, fixture, installationID)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		principal, policy, err := resolve(ctx, tx, testActorID, installationID, []authorization.Permission{authorization.PermissionCatalogArchive})
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
		if !decision.Allowed || decision.Reason != authorization.ReasonOwnerAuthority {
			return errors.New("matching explicit binding did not establish only reserved owner authority")
		}
		unknown := authorization.Evaluate(policy, &principal, authorization.Permission("catalog.future"))
		if unknown.Allowed || unknown.Reason != authorization.ReasonUnknownPermission {
			return errors.New("owner authority allowed an unknown permission")
		}
		return nil
	}); err != nil {
		t.Fatalf("resolve explicit owner binding: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET generation = 2 WHERE credential_id = ?`, "0000000000000000000000000000000c")
		return err
	}); err != nil {
		t.Fatalf("advance owner credential generation: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		principal, policy, err := resolve(ctx, tx, testActorID, installationID, []authorization.Permission{authorization.PermissionCatalogArchive})
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
		if !decision.Allowed {
			return errors.New("credential generation change invalidated stable owner identity")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'deny')`, string(testActorID), string(authorization.PermissionCatalogArchive))
		if err != nil {
			return err
		}
		principal, policy, err = resolve(ctx, tx, testActorID, installationID, []authorization.Permission{authorization.PermissionCatalogArchive})
		if err != nil {
			return err
		}
		decision = authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
		if decision.Allowed || decision.Reason != authorization.ReasonUserDeny {
			return errors.New("explicit deny did not override installation owner authority")
		}
		return nil
	}); err != nil {
		t.Fatalf("preserve owner relationship and deny precedence: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET disabled_at = 'malformed', generation = generation + 1 WHERE credential_id = ?`, "0000000000000000000000000000000c"); err != nil {
			_, _ = tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`)
			return err
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`); err != nil {
			return err
		}
		principal, _, err := resolve(ctx, tx, testActorID, installationID, nil)
		if err != nil {
			return err
		}
		if principal.OwnerAuthority() {
			return errors.New("malformed credential lifecycle metadata retained owner authority")
		}
		_, err = tx.ExecContext(ctx, `UPDATE actor_password_credentials SET disabled_at = NULL, generation = generation + 1 WHERE credential_id = ?`, "0000000000000000000000000000000c")
		return err
	}); err != nil {
		t.Fatalf("reject malformed active credential lifecycle metadata: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, _, err := resolve(ctx, tx, testActorID, "000000000000000000000000000000bb", nil)
		if !errors.Is(err, ErrOwnerInstallationMismatch) {
			return errors.New("binding from another installation was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("reject mismatched installation binding: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET profile_id = 'unsupported', generation = generation + 1 WHERE credential_id = ?`, "0000000000000000000000000000000c")
		return err
	}); err != nil {
		t.Fatalf("make synthetic owner credential unavailable: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		principal, policy, err := resolve(ctx, tx, testActorID, installationID, []authorization.Permission{authorization.PermissionCatalogArchive})
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
		if decision.Allowed {
			return errors.New("owner authority remained usable without an eligible password credential")
		}
		return nil
	}); err != nil {
		t.Fatalf("deny owner without active supported credential: %v", err)
	}
}

func TestResolveForInstallationFailsClosedForDisabledActorRoleAndMalformedBinding(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "administrator", authorization.PermissionCatalogRead)
	installationID := "000000000000000000000000000000aa"
	seedOwnerCredentialAndBinding(t, fixture, installationID)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, string(testActorID)); err != nil {
			return err
		}
		principal, policy, err := resolve(ctx, tx, testActorID, installationID, []authorization.Permission{authorization.PermissionCatalogArchive})
		if err != nil {
			return err
		}
		decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
		if decision.Allowed || decision.Reason != authorization.ReasonDisabledPrincipal {
			return errors.New("disabled owner actor retained authority")
		}
		return nil
	}); err != nil {
		t.Fatalf("deny disabled owner actor: %v", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 1 WHERE actor_id = ?`, string(testActorID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE roles SET is_enabled = 0 WHERE role_id = ?`, testRoleID)
		if err != nil {
			return err
		}
		_, _, err = resolve(ctx, tx, testActorID, installationID, nil)
		if !errors.Is(err, ErrRoleDisabled) {
			return errors.New("disabled owner role was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("deny disabled owner role: %v", err)
	}

	malformedFixture := newIdentityFixture(t, "cashier")
	seedOwnerCredentialAndBinding(t, malformedFixture, installationID)
	if err := malformedFixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER installation_owner_bindings_no_update`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE installation_owner_bindings SET enrollment_origin = 'untrusted' WHERE binding_id = 1`); err != nil {
			_, _ = tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`)
			return err
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`); err != nil {
			return err
		}
		_, _, err := resolve(ctx, tx, testActorID, installationID, nil)
		if !errors.Is(err, ErrOwnerBindingInvalid) {
			return errors.New("malformed owner binding was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("reject malformed owner binding: %v", err)
	}
	if err := malformedFixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE installation_owner_bindings SET enrollment_origin = 'attended_local_setup', enrollment_credential_generation = 99 WHERE binding_id = 1`); err != nil {
			return err
		}
		_, _, err := resolve(ctx, tx, testActorID, installationID, nil)
		if !errors.Is(err, ErrOwnerBindingInvalid) {
			return errors.New("owner binding with unrelated credential evidence was not rejected")
		}
		return nil
	}); err != nil {
		t.Fatalf("reject inconsistent owner credential evidence: %v", err)
	}
}

func seedOwnerCredentialAndBinding(t *testing.T, fixture *identityFixture, installationID string) {
	t.Helper()
	ctx := context.Background()
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO actor_password_credentials (credential_id, actor_id, method, method_version, verifier_format_version, algorithm, algorithm_version, profile_id, salt, verifier, time_cost, memory_kib, parallelism, state, generation, created_at) VALUES (?, ?, 'password', 1, 1, 'argon2id', 19, 'argon2id-19mib-t2-p1', ?, ?, 2, 19456, 1, 'enabled', 1, '2026-12-28T00:00:00Z')`, "0000000000000000000000000000000c", string(testActorID), make([]byte, 16), make([]byte, 32)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO installation_owner_bindings (binding_id, installation_id, actor_id, enrollment_method, enrollment_origin, enrollment_credential_id, enrollment_credential_generation, enrolled_at) VALUES (1, ?, ?, 'password', 'attended_local_setup', ?, 1, '2026-12-28T00:00:00Z')`, installationID, string(testActorID), "0000000000000000000000000000000c")
		return err
	}); err != nil {
		t.Fatalf("seed synthetic owner binding: %v", err)
	}
}

func TestResolveFailsClosedForMalformedPersistedOverrideEffect(t *testing.T) {
	ctx := context.Background()
	fixture := newIdentityFixture(t, "cashier", authorization.PermissionCatalogRead)
	rollback := errors.New("rollback malformed override fixture")
	err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'owner')`, string(testActorID), string(authorization.PermissionCatalogCreate)); err != nil {
			_, _ = tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`)
			return err
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`); err != nil {
			return err
		}
		_, _, err := Resolve(ctx, tx, testActorID, nil)
		if !errors.Is(err, ErrInvalidPermissionSet) {
			return errors.New("malformed persisted override effect was not rejected")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback malformed override fixture = %v; want callback rollback error", err)
	}
}

func TestParseActorIDValidatesOpaqueReference(t *testing.T) {
	if actorID, err := ParseActorID(string(testActorID)); err != nil || actorID != testActorID {
		t.Fatalf("ParseActorID() = %q, %v; want canonical actor reference", actorID, err)
	}
	for _, value := range []string{"", "owner", "0000000000000000000000000000000A", "0000000000000000000000000000000g"} {
		if _, err := ParseActorID(value); !errors.Is(err, ErrInvalidActorID) {
			t.Errorf("ParseActorID(%q) error = %v; want ErrInvalidActorID", value, err)
		}
	}
}
