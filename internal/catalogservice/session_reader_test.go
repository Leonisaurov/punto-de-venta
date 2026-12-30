package catalogservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

func TestSessionReaderUsesLeaseTransactionAndCurrentCatalogPermission(t *testing.T) {
	ctx := context.Background()
	installation := filepath.Join(t.TempDir(), "synthetic-installation")
	vault, _, err := keycustody.Initialize(ctx, installation, "synthetic storage unlock passphrase")
	if err != nil {
		t.Fatalf("initialize encrypted synthetic installation: %v", err)
	}
	defer vault.Close()

	actorID, err := identity.ParseActorID("00000000000000000000000000000071")
	if err != nil {
		t.Fatal(err)
	}
	const roleID = "00000000000000000000000000000072"
	categoryID, err := catalog.NewID()
	if err != nil {
		t.Fatalf("generate synthetic category ID: %v", err)
	}
	productID, err := catalog.NewID()
	if err != nil {
		t.Fatalf("generate synthetic product ID: %v", err)
	}
	currency, err := money.NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	price, err := money.ParseDecimal(currency, "47.50")
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, 'owner', 1)`, roleID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, actorID.String(), roleID); err != nil {
				return err
			}
			if err := catalog.InsertCategory(ctx, tx, catalog.Category{ID: categoryID, Name: "Bebidas sintéticas", IsActive: true, Version: 1}); err != nil {
				return err
			}
			return catalog.InsertProduct(ctx, tx, catalog.Product{
				ID: productID, Name: "Agua de jamaica", CategoryID: categoryID,
				BasePrice: price, IsActive: true, Version: 1,
			})
		})
	}); err != nil {
		t.Fatalf("seed fictitious catalog and ordinary owner-named role: %v", err)
	}

	err = vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		installationID, err := lease.InstallationID()
		if err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		credentialID, err := verifier.CreatePasswordCredential(ctx, actorID, "synthetic owner password 47")
		if err != nil {
			return err
		}
		config := authentication.SyntheticConfig()
		config.InstallationScope = installationID
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		defer sessions.Close()
		token, err := sessions.Login(ctx, credentialID, "synthetic owner password 47", authentication.SessionOptions{
			AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute,
		})
		if err != nil {
			return err
		}
		reader, err := NewSessionReader(lease, sessions)
		if err != nil {
			return err
		}

		if _, err := reader.Read(ctx, token); !errors.Is(err, ErrForbidden) {
			return errors.New("owner-named role received catalog.read without a persisted grant")
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "unauthorized-create", Name: "Bebidas nuevas"}); !errors.Is(err, ErrForbidden) {
			return errors.New("catalog mutation succeeded without an explicit current grant")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(authorization.PermissionCatalogRead))
			return err
		}); err != nil {
			return err
		}
		for _, permission := range []authorization.Permission{authorization.PermissionCatalogCreate, authorization.PermissionCatalogEdit, authorization.PermissionCatalogArchive} {
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
				_, e := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, roleID, string(permission))
				return e
			}); err != nil {
				return err
			}
		}
		created, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-intent-1", Name: "Comida nueva"})
		if err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-intent-1", Name: "Comida nueva"}); err != nil {
			return errors.New("same category intent was not replayed")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, roleID, string(authorization.PermissionCatalogCreate))
			return e
		}); err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-intent-1", Name: "Comida nueva"}); !errors.Is(err, ErrForbidden) {
			return errors.New("revoked create permission was bypassed by idempotency replay")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, roleID, string(authorization.PermissionCatalogCreate))
			return e
		}); err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-intent-1", Name: "Otra comida"}); !errors.Is(err, ErrIdempotencyConflict) {
			return errors.New("changed intent reused the old idempotency key")
		}
		var createdResult struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created, &createdResult); err != nil {
			return err
		}
		updated, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.update", Key: "category-intent-2", ID: createdResult.ID, ExpectedVersion: 1, Name: "Comida editada"})
		if err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.archive", Key: "category-intent-3", ID: createdResult.ID, ExpectedVersion: 1}); !errors.Is(err, ErrVersionConflict) {
			return errors.New("stale category version was not rejected")
		}
		var updatedResult struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(updated, &updatedResult); err != nil {
			return err
		}
		version, err := strconv.ParseInt(updatedResult.Version, 10, 64)
		if err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.archive", Key: "category-intent-4", ID: createdResult.ID, ExpectedVersion: version}); err != nil {
			return err
		}
		zeroProduct, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.create", Key: "product-zero", Name: "Artículo gratuito", CategoryID: categoryID.String(), PriceMinor: 0, CurrencyCode: "MXN", CurrencyScale: 2})
		if err != nil {
			return err
		}
		var zeroResult struct {
			ID      string `json:"id"`
			Price   string `json:"price"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(zeroProduct, &zeroResult); err != nil {
			return err
		}
		if zeroResult.Price != "0.00" || zeroResult.Version != "1" {
			return errors.New("zero price or exact version was not preserved")
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.archive", Key: "product-archive", ID: zeroResult.ID, ExpectedVersion: 1}); err != nil {
			return err
		}

		result, err := reader.Read(ctx, token)
		if err != nil {
			return err
		}
		if len(result.Categories) != 1 || result.Categories[0].Name != "Bebidas sintéticas" ||
			len(result.Products) != 1 || result.Products[0].Name != "Agua de jamaica" ||
			result.Products[0].BasePrice.MinorUnits() != 4750 || result.Products[0].BasePrice.Currency().Code() != "MXN" {
			return errors.New("session reader did not return the authorized active catalog and exact price")
		}

		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, roleID, string(authorization.PermissionCatalogRead))
			return err
		}); err != nil {
			return err
		}
		if _, err := reader.Read(ctx, token); !errors.Is(err, ErrForbidden) {
			return errors.New("revoked catalog.read grant remained effective for an existing session")
		}
		if err := vault.WithStore(func(*storage.Store) error { return nil }); !errors.Is(err, keycustody.ErrStoreLeaseBusy) {
			return errors.New("ordinary Vault store access competed with the active serving lease")
		}
		sessions.RevokeSession(token)
		if _, err := reader.Read(ctx, token); !errors.Is(err, authentication.ErrSessionInvalid) {
			return errors.New("revoked session remained valid for a catalog read")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("resolve session, permissions, and catalog under the Vault lease: %v", err)
	}
}
