package catalogservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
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
		reader, err := NewSessionReader(lease, sessions, mustCurrency(t, "MXN", 2))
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
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, roleID, string(authorization.PermissionOrdersConfirmedLineMove))
			return err
		}); err != nil {
			return err
		}
		access, err := reader.Inspect(ctx, token, false, false)
		if err != nil {
			return err
		}
		foundMovePermission := false
		for _, permission := range access.Permissions {
			foundMovePermission = foundMovePermission || permission == authorization.PermissionOrdersConfirmedLineMove
		}
		if !foundMovePermission {
			return errors.New("explicit confirmed-line move grant was omitted from the session permission snapshot")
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
		// Browser-controlled currency/scale cannot override the configured catalog
		// currency. Every rejected create leaves all durable records intact and
		// no confirmed idempotency result.
		currencyBefore, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		for _, bad := range []SessionCommand{
			{Operation: "product.create", Key: "wrong-code", Name: "Foreign fixture", CategoryID: categoryID.String(), PriceMinor: 100, CurrencyCode: "USD", CurrencyScale: 2},
			{Operation: "product.create", Key: "wrong-scale", Name: "Wrong scale fixture", CategoryID: categoryID.String(), PriceMinor: 100, CurrencyCode: "MXN", CurrencyScale: 3},
		} {
			if _, err := reader.Mutate(ctx, token, bad); !errors.Is(err, ErrCurrencyMismatch) {
				return fmt.Errorf("invalid configured currency %s/%d: got %v, want ErrCurrencyMismatch", bad.CurrencyCode, bad.CurrencyScale, err)
			}
			proof, err := reader.Reconcile(ctx, token, bad)
			if err != nil || proof.State != ReconciliationInconclusive {
				return fmt.Errorf("rejected catalog create left a confirmed result: %v", err)
			}
		}
		omittedPrice := SessionCommand{Operation: "product.create", Key: "missing-price", Name: "No explicit price", CategoryID: categoryID.String(), CurrencyCode: "MXN", CurrencyScale: 2, PriceOmitted: true}
		if _, err := reader.Mutate(ctx, token, omittedPrice); !errors.Is(err, ErrMissingPrice) {
			return fmt.Errorf("missing price accepted: %v", err)
		}
		if proof, err := reader.Reconcile(ctx, token, omittedPrice); err != nil || proof.State != ReconciliationInconclusive {
			return fmt.Errorf("missing-price rejection left confirmation: %v", err)
		}
		currencyAfter, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if currencyBefore != currencyAfter {
			return errors.New("wrong currency created domain/audit/outbox/idempotency records")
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
		// A previously committed old-format canonical zero record is still
		// recoverable; an omitted price is never grounds for a new mutation.
		legacyZero := SessionCommand{Operation: "product.create", Key: "product-zero", Name: "Artículo gratuito", CategoryID: categoryID.String(), CurrencyCode: "MXN", CurrencyScale: 2, PriceOmitted: true}
		zeroBefore, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		proof, err := reader.Reconcile(ctx, token, legacyZero)
		if err != nil || proof.State != ReconciliationConfirmed || !bytes.Equal(proof.Result, zeroProduct) {
			return fmt.Errorf("old normalized zero proof lost: %v", err)
		}
		replay, err := reader.Mutate(ctx, token, legacyZero)
		if err != nil || !bytes.Equal(replay, zeroProduct) {
			return fmt.Errorf("old normalized zero replay lost: %v", err)
		}
		legacyZero.Key = "another-omitted-zero"
		if _, err := reader.Mutate(ctx, token, legacyZero); !errors.Is(err, ErrMissingPrice) {
			return fmt.Errorf("new omitted price reused legacy zero semantics: %v", err)
		}
		zeroAfter, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if zeroBefore != zeroAfter {
			return errors.New("legacy replay or missing-price rejection mutated durable records")
		}

		targetCategory, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-target", Name: "Destino activo"})
		if err != nil {
			return err
		}
		var targetCategoryResult struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(targetCategory, &targetCategoryResult); err != nil {
			return err
		}
		archivedCategory, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.create", Key: "category-destination-archived", Name: "Destino archivado"})
		if err != nil {
			return err
		}
		var archivedCategoryResult struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(archivedCategory, &archivedCategoryResult); err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "category.archive", Key: "category-destination-archive", ID: archivedCategoryResult.ID, ExpectedVersion: 1}); err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.create", Key: "product-duplicate-name", Name: "Nombre ocupado", CategoryID: targetCategoryResult.ID, PriceMinor: 250, CurrencyCode: "MXN", CurrencyScale: 2}); err != nil {
			return err
		}
		reassigned, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.update", Key: "product-reassign", ID: zeroResult.ID, ExpectedVersion: 1, Name: "Artículo gratuito reasignado", CategoryID: targetCategoryResult.ID})
		if err != nil {
			return err
		}
		var reassignedResult struct {
			Name       string `json:"name"`
			CategoryID string `json:"category_id"`
			Price      string `json:"price"`
			Version    string `json:"version"`
		}
		if err := json.Unmarshal(reassigned, &reassignedResult); err != nil {
			return err
		}
		if reassignedResult.Name != "Artículo gratuito reasignado" || reassignedResult.CategoryID != targetCategoryResult.ID || reassignedResult.Price != "0.00" || reassignedResult.Version != "2" {
			return errors.New("product edit did not preserve exact price and apply category/name/version")
		}
		beforeRejectedCommands, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.update", Key: "product-stale-edit", ID: zeroResult.ID, ExpectedVersion: 1, Name: "Versión obsoleta", CategoryID: targetCategoryResult.ID}); !errors.Is(err, ErrVersionConflict) {
			return errors.New("stale product version was not rejected")
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.update", Key: "product-duplicate-edit", ID: zeroResult.ID, ExpectedVersion: 2, Name: "Nombre ocupado", CategoryID: targetCategoryResult.ID}); !errors.Is(err, ErrDuplicateName) {
			return errors.New("duplicate product name in destination category was not rejected")
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.update", Key: "product-archived-destination", ID: zeroResult.ID, ExpectedVersion: 2, Name: "Artículo gratuito reasignado", CategoryID: archivedCategoryResult.ID}); !errors.Is(err, ErrInvalidState) {
			return errors.New("archived destination category was not rejected")
		}
		afterRejectedCommands, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if beforeRejectedCommands != afterRejectedCommands {
			return errors.New("rejected product edits left partial domain, audit, outbox, or idempotency records")
		}
		priceCmd := SessionCommand{Operation: "product.price.modify", Key: "price-one", ID: zeroResult.ID, ExpectedVersion: 2, PriceMinor: 9007199254740993, CurrencyCode: "MXN", CurrencyScale: 2}
		if _, err := reader.Mutate(ctx, token, priceCmd); !errors.Is(err, ErrForbidden) {
			return errors.New("edit grant allowed repricing")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, roleID, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		bad := priceCmd
		bad.CurrencyCode = "USD"
		if _, err := reader.Mutate(ctx, token, bad); !errors.Is(err, ErrCurrencyMismatch) {
			return errors.New("currency mismatch accepted")
		}
		bad = priceCmd
		bad.PriceMinor = -1
		if _, err := reader.Mutate(ctx, token, bad); !errors.Is(err, ErrInvalidPrice) {
			return errors.New("negative price accepted")
		}
		saved, err := reader.Mutate(ctx, token, priceCmd)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(saved, &reassignedResult); err != nil {
			return err
		}
		if reassignedResult.Price != "90071992547409.93" || reassignedResult.Version != "3" || reassignedResult.Name != "Artículo gratuito reasignado" || reassignedResult.CategoryID != targetCategoryResult.ID {
			return errors.New("price update lost precision or changed other fields")
		}
		if replay, err := reader.Mutate(ctx, token, priceCmd); err != nil || string(saved) != string(replay) {
			return errors.New("price replay failed")
		}
		// The reader's configured currency is explicit, not hardcoded. Emulate
		// reopening the lease-bound reader with a different configuration only in
		// this fixture: the old committed response must still be replayable, but
		// a new key cannot make a new wrong-currency write.
		if _, err := NewSessionReader(lease, sessions, money.Currency{}); !errors.Is(err, ErrInvalidCurrency) {
			return fmt.Errorf("invalid configured currency accepted: %v", err)
		}
		changedReader, err := NewSessionReader(lease, sessions, mustCurrency(t, "USD", 2))
		if err != nil {
			return err
		}
		if replay, err := changedReader.Mutate(ctx, token, priceCmd); err != nil || string(saved) != string(replay) {
			return fmt.Errorf("historical exact replay lost after currency change: %v", err)
		}
		changedCurrencyCommand := priceCmd
		changedCurrencyCommand.Key = "price-new-key-wrong-currency"
		changedCurrencyCommand.ExpectedVersion = 3
		if _, err := changedReader.Mutate(ctx, token, changedCurrencyCommand); !errors.Is(err, ErrCurrencyMismatch) {
			return fmt.Errorf("new write bypassed changed currency: %v", err)
		}
		historicalHashes, err := sessionCommandHashes(priceCmd)
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE idempotency_records SET request_hash=? WHERE scope=? AND idempotency_key=?`, historicalHashes[1][:], actorScope(catalog.ID(actorID.String())), priceCmd.Key)
			return err
		}); err != nil {
			return err
		}
		legacyShapeReplay, err := reader.Reconcile(ctx, token, priceCmd)
		if err != nil || legacyShapeReplay.State != ReconciliationConfirmed || string(legacyShapeReplay.Result) != string(saved) {
			return fmt.Errorf("first-v8 null-choice fingerprint did not reconcile exact saved result: state=%v err=%v", legacyShapeReplay.State, err)
		}
		if replay, err := reader.Mutate(ctx, token, priceCmd); err != nil || string(saved) != string(replay) {
			return fmt.Errorf("first-v8 null-choice exact replay failed: err=%v", err)
		}
		bad = priceCmd
		bad.PriceMinor++
		if _, err := reader.Mutate(ctx, token, bad); !errors.Is(err, ErrIdempotencyConflict) {
			return errors.New("changed price intent replayed")
		}
		bad.Key = "price-two"
		if _, err := reader.Mutate(ctx, token, bad); !errors.Is(err, ErrVersionConflict) {
			return errors.New("stale price accepted")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var audit, event string
			if err := tx.QueryRowContext(ctx, `SELECT a.details_json,o.payload_json FROM audit_records a JOIN outbox_events o ON a.action=o.event_type AND a.entity_id=o.aggregate_id WHERE a.entity_id=? AND a.action='catalog.product.price_modified' AND o.aggregate_version=3`, priceCmd.ID).Scan(&audit, &event); err != nil {
				return err
			}
			var history struct{ Previous, Result productSnapshot }
			if audit != event || json.Unmarshal([]byte(audit), &history) != nil || history.Previous.Version != 2 || history.Previous.BasePriceMinor != 0 || history.Result.BasePriceMinor != priceCmd.PriceMinor {
				return errors.New("price history mismatch")
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, roleID, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, priceCmd); !errors.Is(err, ErrForbidden) {
			return errors.New("revoked price permission replayed")
		}
		counts, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		want := afterRejectedCommands
		for i := 2; i < len(want); i++ {
			want[i]++
		}
		if counts != want {
			return errors.New("expected exactly one price audit, event and replay record")
		}
		if _, err := reader.Mutate(ctx, token, SessionCommand{Operation: "product.archive", Key: "product-archive", ID: zeroResult.ID, ExpectedVersion: 3}); err != nil {
			return err
		}

		result, err := reader.Read(ctx, token)
		if err != nil {
			return err
		}
		activeProducts := make(map[string]int64, len(result.Products))
		for _, product := range result.Products {
			activeProducts[product.Name] = product.BasePrice.MinorUnits()
		}
		if len(result.Categories) != 2 || len(result.Products) != 2 || activeProducts["Agua de jamaica"] != 4750 || activeProducts["Nombre ocupado"] != 250 ||
			len(result.Permissions) != 5 || result.Products[0].BasePrice.Currency().Code() != "MXN" {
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
		if _, err := reader.Mutate(ctx, token, priceCmd); !errors.Is(err, authentication.ErrSessionInvalid) {
			return errors.New("revoked session replayed price")
		}
		if _, err := reader.Read(ctx, token); !errors.Is(err, authentication.ErrSessionInvalid) {
			return errors.New("revoked session remained valid for a catalog read")
		}
		readOnlyActor, err := identity.ParseActorID("00000000000000000000000000000073")
		if err != nil {
			return err
		}
		const readOnlyRoleID = "00000000000000000000000000000074"
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles(role_id,name) VALUES(?, 'synthetic-read-only')`, readOnlyRoleID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors(actor_id,role_id) VALUES(?,?)`, readOnlyActor.String(), readOnlyRoleID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, readOnlyRoleID, string(authorization.PermissionCatalogRead))
			return err
		}); err != nil {
			return err
		}
		readOnlyCredential, err := verifier.CreatePasswordCredential(ctx, readOnlyActor, "synthetic read-only password 74")
		if err != nil {
			return err
		}
		readOnlyToken, err := sessions.Login(ctx, readOnlyCredential, "synthetic read-only password 74", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		readOnlyCatalog, err := reader.Read(ctx, readOnlyToken)
		if err != nil || len(readOnlyCatalog.Permissions) != 1 || readOnlyCatalog.Permissions[0] != authorization.PermissionCatalogRead {
			return errors.New("read-only identity could not read catalog with only catalog.read")
		}
		beforeReadOnlyMutations, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		for _, command := range []SessionCommand{
			{Operation: "category.create", Key: "readonly-create", Name: "No autorizado"},
			{Operation: "product.update", Key: "readonly-edit", ID: productID.String(), ExpectedVersion: 1, Name: "No autorizado", CategoryID: categoryID.String()},
			{Operation: "product.archive", Key: "readonly-archive", ID: productID.String(), ExpectedVersion: 1},
		} {
			if _, err := reader.Mutate(ctx, readOnlyToken, command); !errors.Is(err, ErrForbidden) {
				return errors.New("catalog.read-only identity was not denied create, edit, and archive")
			}
		}
		afterReadOnlyMutations, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if beforeReadOnlyMutations != afterReadOnlyMutations {
			return errors.New("read-only mutation denials left domain, audit, outbox, or idempotency records")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("resolve session, permissions, and catalog under the Vault lease: %v", err)
	}
}

func TestSessionReaderReplaysFirstV8FingerprintAfterV8ToV9Migration(t *testing.T) {
	ctx := context.Background()
	const unlock = "synthetic first-v8 migration unlock phrase"
	path := filepath.Join(t.TempDir(), "first-v8-catalog-installation")
	vault, _, err := keycustody.Initialize(ctx, path, unlock)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := identity.ParseActorID("00000000000000000000000000000091")
	if err != nil {
		t.Fatal(err)
	}
	const role = "00000000000000000000000000000092"
	category, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	product, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := money.NewCurrency("MXN", 2)
	price, _ := money.New(4750, cur)
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles(role_id,name,is_enabled) VALUES(?,?,1)`, role, "synthetic v8 role"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors(actor_id,role_id,is_enabled) VALUES(?,?,1)`, actor, role); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role, string(authorization.PermissionCatalogPriceModify)); err != nil {
				return err
			}
			if err := catalog.InsertCategory(ctx, tx, catalog.Category{ID: category, Name: "v8 category", IsActive: true, Version: 1}); err != nil {
				return err
			}
			return catalog.InsertProduct(ctx, tx, catalog.Product{ID: product, Name: "v8 product", CategoryID: category, BasePrice: price, IsActive: true, Version: 1})
		})
	}); err != nil {
		t.Fatal(err)
	}
	var oldSession *authentication.Service
	var credentialID credential.CredentialID
	var command SessionCommand
	var saved []byte
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		installationID, err := lease.InstallationID()
		if err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		credentialID, err = verifier.CreatePasswordCredential(ctx, actor, "synthetic v8 operator password")
		if err != nil {
			return err
		}
		config := authentication.SyntheticConfig()
		config.InstallationScope = installationID
		oldSession, err = authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		token, err := oldSession.Login(ctx, credentialID, "synthetic v8 operator password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		reader, err := NewSessionReader(lease, oldSession, mustCurrency(t, "MXN", 2))
		if err != nil {
			return err
		}
		command = SessionCommand{Operation: "product.price.modify", Key: "v8-price-commit", ID: product.String(), ExpectedVersion: 1, PriceMinor: 9100, CurrencyCode: "MXN", CurrencyScale: 2}
		saved, err = reader.Mutate(ctx, token, command)
		if err != nil {
			return err
		}
		oldHashes, err := sessionCommandHashes(command)
		if err != nil {
			return err
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE idempotency_records SET request_hash=? WHERE scope=? AND idempotency_key=?`, oldHashes[1][:], actorScope(catalog.ID(actor.String())), command.Key); err != nil {
				return err
			}
			for _, statement := range []string{`DROP TABLE IF EXISTS preparation_station_memberships`, `DROP TABLE IF EXISTS order_preparation_task_events`, `DROP TABLE IF EXISTS order_preparation_tasks`, `DROP TABLE IF EXISTS order_preparation_route_snapshots`, `DROP TABLE IF EXISTS product_preparation_routes`, `DROP TABLE IF EXISTS preparation_stations`, `DROP TABLE IF EXISTS order_preparation_line_snapshots`, `DROP TABLE IF EXISTS order_preparation_rounds`, `DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `ALTER TABLE order_accounts DROP COLUMN table_id`, `DROP TABLE inventory_reservations`, `DROP TABLE order_confirmation_lines`, `DROP TABLE order_confirmations`, `DROP TABLE product_inventory_state`, `ALTER TABLE order_accounts DROP COLUMN modality_code`, `PRAGMA user_version=8`} {
				if _, err := tx.ExecContext(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("seed first-v8 idempotency row: %v", err)
	}
	oldSession.Close()
	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	vault, err = keycustody.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if err := vault.UnlockOwner(ctx, unlock); err != nil {
		t.Fatal(err)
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
		config := authentication.SyntheticConfig()
		config.InstallationScope = installationID
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		defer sessions.Close()
		token, err := sessions.Login(ctx, credentialID, "synthetic v8 operator password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		reader, err := NewSessionReader(lease, sessions, mustCurrency(t, "MXN", 2))
		if err != nil {
			return err
		}
		var version int
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error { return tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version) }); err != nil || version != 16 {
			return fmt.Errorf("migrated schema version=%d err=%v", version, err)
		}
		reconciled, err := reader.Reconcile(ctx, token, command)
		if err != nil || reconciled.State != ReconciliationConfirmed || !bytes.Equal(reconciled.Result, saved) {
			return fmt.Errorf("v8 migration reconcile state=%v err=%v", reconciled.State, err)
		}
		replayed, err := reader.Mutate(ctx, token, command)
		if err != nil || !bytes.Equal(replayed, saved) {
			return fmt.Errorf("v8 migration exact replay err=%v", err)
		}
		changed := command
		changed.PriceMinor++
		if _, err := reader.Mutate(ctx, token, changed); !errors.Is(err, ErrIdempotencyConflict) {
			return fmt.Errorf("changed v8 replay error=%v", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, role, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		if result, err := reader.Reconcile(ctx, token, command); !errors.Is(err, ErrForbidden) || result.State != ReconciliationInconclusive {
			return fmt.Errorf("revoked permission reconciliation state=%v err=%v", result.State, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reopen, migrate and reconcile first-v8 encrypted database: %v", err)
	}
}

func sessionMutationRecordCounts(ctx context.Context, lease *keycustody.StoreLease) ([5]int64, error) {
	var counts [5]int64
	err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		for index, table := range []string{"categories", "products", "audit_records", "outbox_events", "idempotency_records"} {
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&counts[index]); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}

func TestSessionReaderReconcilesOnlyExactAuthorizedPersistedCommand(t *testing.T) {
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "synthetic-reconciliation-installation")
	const unlock = "synthetic reconciliation unlock passphrase"
	vault, _, err := keycustody.Initialize(ctx, directory, unlock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if vault != nil {
			_ = vault.Close()
		}
	}()
	actor, err := identity.ParseActorID("00000000000000000000000000000081")
	if err != nil {
		t.Fatal(err)
	}
	const role = "00000000000000000000000000000082"
	currency, err := money.NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	basePrice, err := money.ParseDecimal(currency, "5.00")
	if err != nil {
		t.Fatal(err)
	}
	categoryID, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	productID, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles(role_id,name,is_enabled) VALUES(?, 'synthetic reconciliation clerk', 1)`, role); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors(actor_id,role_id,is_enabled) VALUES(?,?,1)`, actor.String(), role); err != nil {
				return err
			}
			for _, permission := range []authorization.Permission{authorization.PermissionCatalogCreate, authorization.PermissionCatalogEdit, authorization.PermissionCatalogArchive, authorization.PermissionCatalogPriceModify} {
				if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role, string(permission)); err != nil {
					return err
				}
			}
			if err := catalog.InsertCategory(ctx, tx, catalog.Category{ID: categoryID, Name: "Categoría de reconciliación", IsActive: true, Version: 1}); err != nil {
				return err
			}
			return catalog.InsertProduct(ctx, tx, catalog.Product{ID: productID, Name: "Producto de reconciliación", CategoryID: categoryID, BasePrice: basePrice, IsActive: true, Version: 1})
		})
	}); err != nil {
		t.Fatal(err)
	}

	var credentialID credential.CredentialID
	var reconciled json.RawMessage
	command := SessionCommand{Operation: "product.price.modify", Key: "uncertain-commit-same-key", ID: productID.String(), ExpectedVersion: 1, PriceMinor: 9007199254740993, CurrencyCode: "MXN", CurrencyScale: 2}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		installation, err := lease.InstallationID()
		if err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		credentialID, err = verifier.CreatePasswordCredential(ctx, actor, "synthetic reconciliation password")
		if err != nil {
			return err
		}
		config := authentication.SyntheticConfig()
		config.InstallationScope = installation
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		defer sessions.Close()
		token, err := sessions.Login(ctx, credentialID, "synthetic reconciliation password", authentication.SessionOptions{AbsoluteLifetime: time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		reader, err := NewSessionReader(lease, sessions, mustCurrency(t, "MXN", 2))
		if err != nil {
			return err
		}
		expiredToken, err := sessions.Login(ctx, credentialID, "synthetic reconciliation password", authentication.SessionOptions{AbsoluteLifetime: time.Nanosecond, InactivityLifetime: time.Second})
		if err != nil {
			return err
		}
		time.Sleep(time.Millisecond)
		if _, err := reader.Reconcile(ctx, expiredToken, command); !errors.Is(err, authentication.ErrSessionInvalid) {
			return errors.New("expired current session still reconciled a result")
		}
		beforeMutation, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		type mutationResult struct {
			value json.RawMessage
			err   error
		}
		mutationResults := make(chan mutationResult, 2)
		var mutations sync.WaitGroup
		for i := 0; i < 2; i++ {
			mutations.Add(1)
			go func() {
				defer mutations.Done()
				value, err := reader.Mutate(ctx, token, command)
				mutationResults <- mutationResult{value: value, err: err}
			}()
		}
		mutations.Wait()
		close(mutationResults)
		var firstResponse json.RawMessage
		for outcome := range mutationResults {
			if outcome.err != nil {
				return outcome.err
			}
			if firstResponse == nil {
				firstResponse = outcome.value
			} else if string(firstResponse) != string(outcome.value) {
				return errors.New("concurrent retries did not return one stored response")
			}
		}
		if !bytes.Contains(firstResponse, []byte(`"price":"90071992547409.93"`)) {
			return errors.New("exact-money mutation result lost integer precision")
		}
		afterMutation, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil || afterMutation[0] != beforeMutation[0] || afterMutation[1] != beforeMutation[1] ||
			afterMutation[2] != beforeMutation[2]+1 || afterMutation[3] != beforeMutation[3]+1 || afterMutation[4] != beforeMutation[4]+1 {
			return errors.New("concurrent same-key attempts created duplicate catalog/audit/outbox/idempotency effects")
		}
		// Drop the mutation responses to model the client losing its reply. The
		// only recovery path exercised below is a read of the same operation/key.
		firstResponse = nil
		initialReconciliation, err := reader.Reconcile(ctx, token, command)
		if err != nil || initialReconciliation.State != ReconciliationConfirmed ||
			!bytes.Contains(initialReconciliation.Result, []byte(`"price":"90071992547409.93"`)) {
			return errors.New("lost-response recovery did not return the exact committed integer-price result")
		}
		reconciled = append(json.RawMessage(nil), initialReconciliation.Result...)
		const concurrentReads = 8
		readResults := make(chan ReconciliationResult, concurrentReads)
		readErrors := make(chan error, concurrentReads)
		var wait sync.WaitGroup
		for i := 0; i < concurrentReads; i++ {
			wait.Add(1)
			go func() {
				defer wait.Done()
				result, err := reader.Reconcile(ctx, token, command)
				readResults <- result
				readErrors <- err
			}()
		}
		wait.Wait()
		close(readResults)
		close(readErrors)
		for err := range readErrors {
			if err != nil {
				return err
			}
		}
		for result := range readResults {
			if result.State != ReconciliationConfirmed || string(result.Result) != string(reconciled) {
				return errors.New("concurrent reconciliation did not return the exact persisted result")
			}
		}
		after, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil || afterMutation != after {
			return errors.New("reconciliation changed catalog, audit, outbox, or idempotency state")
		}
		wrongRequest := command
		wrongRequest.PriceMinor++
		wrong, err := reader.Reconcile(ctx, token, wrongRequest)
		if err != nil || wrong.State != ReconciliationInconclusive || len(wrong.Result) != 0 {
			return errors.New("mismatched request fingerprint revealed a persisted result")
		}
		wrongOperation := SessionCommand{Operation: "product.update", Key: command.Key, ID: command.ID, ExpectedVersion: 2, Name: "Cambio ajeno", CategoryID: categoryID.String()}
		wrong, err = reader.Reconcile(ctx, token, wrongOperation)
		if err != nil || wrong.State != ReconciliationInconclusive || len(wrong.Result) != 0 {
			return errors.New("mismatched operation revealed a persisted result")
		}
		missingCommand := command
		missingCommand.Key = "not-yet-committed"
		missing, err := reader.Reconcile(ctx, token, missingCommand)
		if err != nil || missing.State != ReconciliationInconclusive || len(missing.Result) != 0 {
			return errors.New("missing operation was not reported as inconclusive")
		}
		if err := createReconciliationRollbackTrigger(ctx, lease); err != nil {
			return err
		}
		rolledBack := SessionCommand{Operation: "category.create", Key: "rollback-before-commit", Name: "No persistir"}
		beforeRollback, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil {
			return err
		}
		if _, err := reader.Mutate(ctx, token, rolledBack); !errors.Is(err, ErrPersistence) {
			return errors.New("injected pre-commit idempotency failure did not roll back")
		}
		afterRollback, err := sessionMutationRecordCounts(ctx, lease)
		if err != nil || beforeRollback != afterRollback {
			return errors.New("failed command left domain, audit, outbox, or idempotency state")
		}
		rolledBackResult, err := reader.Reconcile(ctx, token, rolledBack)
		if err != nil || rolledBackResult.State != ReconciliationInconclusive || len(rolledBackResult.Result) != 0 {
			return errors.New("rolled-back command was reported as confirmed")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER test_reject_reconcile_idempotency`)
			return err
		}); err != nil {
			return err
		}
		if _, err := reader.Reconcile(ctx, token, command); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, role, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		if _, err := reader.Reconcile(ctx, token, command); !errors.Is(err, ErrForbidden) {
			return errors.New("revoked current permission still exposed reconciliation result")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		otherActor, err := identity.ParseActorID("00000000000000000000000000000083")
		if err != nil {
			return err
		}
		const otherRole = "00000000000000000000000000000084"
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles(role_id,name,is_enabled) VALUES(?, 'synthetic other actor', 1)`, otherRole); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors(actor_id,role_id,is_enabled) VALUES(?,?,1)`, otherActor.String(), otherRole); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, otherRole, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		otherCredential, err := verifier.CreatePasswordCredential(ctx, otherActor, "synthetic different actor password")
		if err != nil {
			return err
		}
		otherToken, err := sessions.Login(ctx, otherCredential, "synthetic different actor password", authentication.SessionOptions{AbsoluteLifetime: time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		otherResult, err := reader.Reconcile(ctx, otherToken, command)
		if err != nil || otherResult.State != ReconciliationInconclusive || len(otherResult.Result) != 0 {
			return errors.New("another actor's scope revealed the stored idempotency result")
		}
		sessions.RevokeSession(token)
		if _, err := reader.Reconcile(ctx, token, command); !errors.Is(err, authentication.ErrSessionInvalid) {
			return errors.New("expired/revoked session still reconciled a result")
		}
		return nil
	}); err != nil {
		t.Fatalf("exercise exact authorized read-only reconciliation: %v", err)
	}

	if err := vault.Close(); err != nil {
		t.Fatal(err)
	}
	vault = nil
	reopened, err := keycustody.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	vault = reopened
	if err := vault.UnlockOwner(ctx, unlock); err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		config := authentication.SyntheticConfig()
		installation, err := lease.InstallationID()
		if err != nil {
			return err
		}
		config.InstallationScope = installation
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		defer sessions.Close()
		token, err := sessions.Login(ctx, credentialID, "synthetic reconciliation password", authentication.SessionOptions{AbsoluteLifetime: time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		reader, err := NewSessionReader(lease, sessions, mustCurrency(t, "MXN", 2))
		if err != nil {
			return err
		}
		result, err := reader.Reconcile(ctx, token, command)
		if err != nil {
			return err
		}
		if result.State != ReconciliationConfirmed || string(result.Result) != string(reconciled) {
			return errors.New("restart/relogin did not recover the exact committed result")
		}
		return nil
	}); err != nil {
		t.Fatalf("reconcile the durable result after encrypted Vault restart and relogin: %v", err)
	}
}

func createReconciliationRollbackTrigger(ctx context.Context, lease *keycustody.StoreLease) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_reject_reconcile_idempotency BEFORE INSERT ON idempotency_records WHEN NEW.idempotency_key='rollback-before-commit' BEGIN SELECT RAISE(ABORT, 'synthetic idempotency failure'); END`)
		return err
	})
}

func TestSessionCommandWithoutChoicesPreservesV7FingerprintShape(t *testing.T) {
	legacy := struct {
		Operation       string
		Key             string
		ID              string
		ExpectedVersion int64
		Name            string
		CategoryID      string
		PriceMinor      int64
		CurrencyCode    string
		CurrencyScale   uint8
	}{"product.price.modify", "legacy-price-key", "00000000000000000000000000000001", 7, "", "", 9007199254740993, "MXN", 2}
	want, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(SessionCommand{Operation: legacy.Operation, Key: legacy.Key, ID: legacy.ID, ExpectedVersion: legacy.ExpectedVersion, Name: legacy.Name, CategoryID: legacy.CategoryID, PriceMinor: legacy.PriceMinor, CurrencyCode: legacy.CurrencyCode, CurrencyScale: legacy.CurrencyScale})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("v8 no-choice command serialization changed v7 hash input:\n got %s\nwant %s", got, want)
	}
	nilHashes, err := sessionCommandHashes(SessionCommand{Operation: "product.choices.replace", Key: "choice-null", ID: legacy.ID})
	if err != nil {
		t.Fatal(err)
	}
	emptyHashes, err := sessionCommandHashes(SessionCommand{Operation: "product.choices.replace", Key: "choice-empty", ID: legacy.ID, ChoiceGroups: []ChoiceGroupInput{}})
	if err != nil {
		t.Fatal(err)
	}
	if nilHashes[1] == emptyHashes[1] {
		t.Fatal("first-v8 null and empty choice arrays collapsed to one fingerprint")
	}
}
