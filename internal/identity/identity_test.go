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
