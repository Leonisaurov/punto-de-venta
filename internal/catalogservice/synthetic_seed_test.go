package catalogservice

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/owner"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

func TestSeedSyntheticCatalogAuditsAtomicallyAndRequiresExplicitOwnerGrant(t *testing.T) {
	ctx := context.Background()
	installation := filepath.Join(t.TempDir(), "synthetic-installation")
	vault, _, err := keycustody.Initialize(ctx, installation, "synthetic storage passphrase for catalog seed")
	if err != nil {
		t.Fatalf("initialize encrypted synthetic installation: %v", err)
	}
	defer vault.Close()
	actorID, err := identity.ParseActorID("00000000000000000000000000000081")
	if err != nil {
		t.Fatal(err)
	}
	const roleID = "00000000000000000000000000000082"
	const credentialPassword = "synthetic catalog owner password"
	var credentialID credential.CredentialID
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name) VALUES (?, 'synthetic-operator')`, roleID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, actorID.String(), roleID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(authorization.PermissionCatalogRead))
			return err
		}); err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		credentialID, err = verifier.CreatePasswordCredential(ctx, actorID, credentialPassword)
		return err
	}); err != nil {
		t.Fatalf("seed explicit read-only identity and password credential: %v", err)
	}
	enroller, err := owner.NewEnroller(owner.Config{CredentialProfile: credential.CandidateOWASP9MiB})
	if err != nil {
		t.Fatal(err)
	}
	if err := enroller.Enroll(ctx, vault, owner.EnrollmentRequest{
		ActorID: actorID, CredentialID: credentialID, Password: credentialPassword,
		ConfirmedLocalAttendedEnrollment: true,
	}); err != nil {
		t.Fatalf("bind synthetic installation owner: %v", err)
	}
	ordinaryActorID, err := identity.ParseActorID("00000000000000000000000000000083")
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, ordinaryActorID.String(), roleID)
			return err
		})
	}); err != nil {
		t.Fatalf("seed ordinary actor sharing the read-only role: %v", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return SeedSyntheticCatalog(ctx, lease, ordinaryActorID)
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner seed error = %v; want ErrForbidden", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, roleID, string(authorization.PermissionCatalogRead))
			return err
		})
	}); err != nil {
		t.Fatalf("remove explicit read grant for negative seed case: %v", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return SeedSyntheticCatalog(ctx, lease, actorID)
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("owner without explicit catalog.read grant seed error = %v; want ErrForbidden", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(authorization.PermissionCatalogRead))
			return err
		})
	}); err != nil {
		t.Fatalf("restore explicit catalog.read grant: %v", err)
	}
	if err := verifySyntheticSeedCounts(ctx, vault, 0, 0, 0, 0); err != nil {
		t.Fatalf("denied synthetic seeds wrote data: %v", err)
	}

	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_synthetic_seed_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type = 'installation.synthetic.catalog_seeded' BEGIN SELECT RAISE(ABORT, 'synthetic seed outbox failure'); END`)
			return err
		})
	}); err != nil {
		t.Fatalf("install isolated synthetic outbox rejection trigger: %v", err)
	}
	err = vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return SeedSyntheticCatalog(ctx, lease, actorID)
	})
	if !errors.Is(err, ErrPersistence) {
		t.Fatalf("seed with rejected outbox event error = %v; want ErrPersistence", err)
	}
	if err := verifySyntheticSeedCounts(ctx, vault, 0, 0, 0, 0); err != nil {
		t.Fatalf("failed seed left partial catalog, audit, or outbox records: %v", err)
	}

	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER reject_synthetic_seed_outbox`)
			return err
		})
	}); err != nil {
		t.Fatalf("remove isolated synthetic outbox trigger: %v", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return SeedSyntheticCatalog(ctx, lease, actorID)
	}); err != nil {
		t.Fatalf("seed authorized fictitious catalog: %v", err)
	}
	if err := verifySyntheticSeedCounts(ctx, vault, 2, 3, 1, 1); err != nil {
		t.Fatalf("verify successful synthetic seed and durable event: %v", err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return SeedSyntheticCatalog(ctx, lease, actorID)
	}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("repeated seed error = %v; want ErrInvalidState", err)
	}
	if err := verifySyntheticSeedCounts(ctx, vault, 2, 3, 1, 1); err != nil {
		t.Fatalf("repeated seed changed catalog or history: %v", err)
	}
}

func verifySyntheticSeedCounts(ctx context.Context, vault *keycustody.Vault, categories, products, audits, events int) error {
	return vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			for _, check := range []struct {
				table string
				want  int
			}{
				{table: "categories", want: categories},
				{table: "products", want: products},
				{table: "audit_records", want: audits + 1},
				{table: "outbox_events", want: events},
			} {
				var count int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+check.table).Scan(&count); err != nil {
					return err
				}
				if count != check.want {
					return errors.New("synthetic seed wrote an unexpected number of durable rows")
				}
			}
			var action, payload string
			if audits == 0 {
				if err := tx.QueryRowContext(ctx, `SELECT action FROM audit_records WHERE action = 'installation.synthetic.catalog_seeded'`).Scan(&action); !errors.Is(err, sql.ErrNoRows) {
					return errors.New("failed synthetic seed left an audit row")
				}
				return nil
			}
			if err := tx.QueryRowContext(ctx, `SELECT action, details_json FROM audit_records WHERE action = 'installation.synthetic.catalog_seeded'`).Scan(&action, &payload); err != nil {
				return err
			}
			if action != "installation.synthetic.catalog_seeded" || !strings.Contains(payload, "attended_local_setup") || !strings.Contains(payload, "Agua de jamaica") {
				return errors.New("synthetic catalog audit record is missing setup provenance or catalog content")
			}
			if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM outbox_events WHERE event_type = 'installation.synthetic.catalog_seeded'`).Scan(&payload); err != nil {
				return err
			}
			if !strings.Contains(payload, "attended_local_setup") {
				return errors.New("synthetic catalog outbox event is missing local setup provenance")
			}
			var grants int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_permission_grants`).Scan(&grants); err != nil {
				return err
			}
			if grants != 1 {
				return errors.New("synthetic setup granted more than catalog.read")
			}
			return nil
		})
	})
}
