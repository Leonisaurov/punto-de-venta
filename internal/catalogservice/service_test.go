package catalogservice

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	testRole                   = "0000000000000000000000000000000a"
	testActor identity.ActorID = "00000000000000000000000000000001"
)

type serviceFixture struct {
	service  *Service
	store    *storage.Store
	path     string
	key      []byte
	actor    identity.ActorID
	currency money.Currency
}

func newServiceFixture(t *testing.T, grants ...authorization.Permission) *serviceFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "catalog.sqlite")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate synthetic database key: %v", err)
	}
	store, err := storage.Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted synthetic database: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	currency := mustCurrency(t, "USD", 2)
	if err := seedPersistentIdentity(t, store, testActor, testRole, "cashier", true, grants); err != nil {
		t.Fatalf("seed synthetic persistent identity: %v", err)
	}
	service, err := New(store, currency)
	if err != nil {
		t.Fatalf("construct catalog service: %v", err)
	}
	return &serviceFixture{service: service, store: store, path: path, key: key, actor: testActor, currency: currency}
}

func seedPersistentIdentity(t *testing.T, store *storage.Store, actor identity.ActorID, roleID, roleName string, enabled bool, grants []authorization.Permission) error {
	t.Helper()
	actorEnabled := 0
	if enabled {
		actorEnabled = 1
	}
	return store.Transaction(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, ?, 1)`, roleID, roleName); err != nil {
			return err
		}
		for _, permission := range grants {
			if _, err := tx.ExecContext(context.Background(), `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(permission)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(context.Background(), `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, ?)`, actor.String(), roleID, actorEnabled)
		return err
	})
}

func seedAdditionalActor(t *testing.T, store *storage.Store, actor identity.ActorID, roleID string, enabled bool) {
	t.Helper()
	actorEnabled := 0
	if enabled {
		actorEnabled = 1
	}
	if err := store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, ?)`, actor.String(), roleID, actorEnabled)
		return err
	}); err != nil {
		t.Fatalf("seed additional synthetic actor: %v", err)
	}
}

func setActorOverride(t *testing.T, store *storage.Store, actor identity.ActorID, permission authorization.Permission, effect string) {
	t.Helper()
	if err := store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, ?) ON CONFLICT(actor_id, permission_id) DO UPDATE SET effect = excluded.effect`, actor.String(), string(permission), effect)
		return err
	}); err != nil {
		t.Fatalf("update synthetic actor override: %v", err)
	}
}

func fullCatalogGrants() []authorization.Permission {
	return []authorization.Permission{
		authorization.PermissionCatalogRead,
		authorization.PermissionCatalogCreate,
		authorization.PermissionCatalogEdit,
		authorization.PermissionCatalogPriceModify,
		authorization.PermissionCatalogArchive,
	}
}

func mustCurrency(t *testing.T, code string, scale uint8) money.Currency {
	t.Helper()
	currency, err := money.NewCurrency(code, scale)
	if err != nil {
		t.Fatalf("construct test currency: %v", err)
	}
	return currency
}

func mustMoney(t *testing.T, minor int64, currency money.Currency) money.Money {
	t.Helper()
	amount, err := money.New(minor, currency)
	if err != nil {
		t.Fatalf("construct test amount: %v", err)
	}
	return amount
}

func createCategory(t *testing.T, fixture *serviceFixture, name, key string) catalog.Category {
	t.Helper()
	category, err := fixture.service.CreateCategory(context.Background(), fixture.actor, name, key)
	if err != nil {
		t.Fatalf("create synthetic category %q: %v", name, err)
	}
	return category
}

func createProduct(t *testing.T, fixture *serviceFixture, name string, category catalog.Category, price money.Money, key string) catalog.Product {
	t.Helper()
	product, err := fixture.service.CreateProduct(context.Background(), fixture.actor, name, category.ID.String(), price, key)
	if err != nil {
		t.Fatalf("create synthetic product %q: %v", name, err)
	}
	return product
}

type recordCounts struct {
	categories  int
	products    int
	audits      int
	events      int
	idempotency int
}

func counts(t *testing.T, store *storage.Store) recordCounts {
	t.Helper()
	var result recordCounts
	err := store.Transaction(context.Background(), func(tx *sql.Tx) error {
		for _, item := range []struct {
			table string
			dest  *int
		}{
			{table: "categories", dest: &result.categories},
			{table: "products", dest: &result.products},
			{table: "audit_records", dest: &result.audits},
			{table: "outbox_events", dest: &result.events},
			{table: "idempotency_records", dest: &result.idempotency},
		} {
			if err := tx.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+item.table).Scan(item.dest); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("count synthetic catalog records: %v", err)
	}
	return result
}

func TestCreateGetAndListUseConfiguredExactCurrencyAndDeterministicOrdering(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	second := createCategory(t, fixture, "  Zumo  ", "category-zumo")
	first := createCategory(t, fixture, "Agua", "category-agua")
	if second.Name != "Zumo" || first.Name != "Agua" || second.Version != 1 || !second.IsActive {
		t.Fatalf("created category values = %+v and %+v", second, first)
	}
	product := createProduct(t, fixture, "  Agua natural  ", first, mustMoney(t, 1999, fixture.currency), "product-water")
	zeroPrice := createProduct(t, fixture, "Vaso de agua", first, mustMoney(t, 0, fixture.currency), "product-free-water")
	if product.Name != "Agua natural" || product.BasePrice.MinorUnits() != 1999 || product.BasePrice.Currency().Code() != "USD" || product.BasePrice.Currency().Scale() != 2 {
		t.Fatalf("created product did not preserve configured exact money: %+v", product)
	}
	if zeroPrice.BasePrice.MinorUnits() != 0 {
		t.Fatalf("zero-price product amount = %d, want 0", zeroPrice.BasePrice.MinorUnits())
	}

	got, err := fixture.service.GetProduct(ctx, fixture.actor, product.ID.String(), ReadOptions{})
	if err != nil || got.ID != product.ID || got.BasePrice.MinorUnits() != 1999 {
		t.Fatalf("GetProduct() = %+v, %v", got, err)
	}
	categories, err := fixture.service.ListCategories(ctx, fixture.actor, ReadOptions{})
	if err != nil || len(categories) != 2 || categories[0].ID != first.ID || categories[1].ID != second.ID {
		t.Fatalf("ListCategories() = %+v, %v; want deterministic name order", categories, err)
	}
	products, err := fixture.service.ListProducts(ctx, fixture.actor, ReadOptions{})
	if err != nil || len(products) != 2 || products[0].Name != "Agua natural" || products[1].Name != "Vaso de agua" {
		t.Fatalf("ListProducts() = %+v, %v; want deterministic name order", products, err)
	}
	if _, err := fixture.service.CreateProduct(ctx, fixture.actor, "Invalid currency", first.ID.String(), mustMoney(t, 100, mustCurrency(t, "MXN", 2)), "wrong-currency"); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("CreateProduct with inconsistent configured currency error = %v; want ErrCurrencyMismatch", err)
	}
	if _, err := fixture.service.CreateProduct(ctx, fixture.actor, "Negative price", first.ID.String(), mustMoney(t, -1, fixture.currency), "negative-price"); !errors.Is(err, ErrInvalidPrice) {
		t.Fatalf("CreateProduct with negative price error = %v; want ErrInvalidPrice", err)
	}
}

func TestCreatePermissionIncludesInitialPriceButPriceAndArchivePermissionsStaySeparate(t *testing.T) {
	fixture := newServiceFixture(t, authorization.PermissionCatalogRead, authorization.PermissionCatalogCreate, authorization.PermissionCatalogEdit)
	category := createCategory(t, fixture, "Bebidas", "category-create")
	product := createProduct(t, fixture, "Agua", category, mustMoney(t, 22500, fixture.currency), "product-create")
	if product.BasePrice.MinorUnits() != 22500 {
		t.Fatalf("initial price = %d, want 22500", product.BasePrice.MinorUnits())
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.ModifyProductPrice(context.Background(), fixture.actor, product.ID.String(), product.Version, mustMoney(t, 30000, fixture.currency), "denied-price"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("price modification without catalog.price.modify error = %v; want ErrForbidden", err)
	}
	if _, err := fixture.service.ArchiveProduct(context.Background(), fixture.actor, product.ID.String(), product.Version, "denied-archive"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("archive without catalog.archive error = %v; want ErrForbidden", err)
	}
	if _, err := fixture.service.ModifyProductPrice(context.Background(), fixture.actor, product.ID.String(), product.Version, mustMoney(t, 30000, mustCurrency(t, "MXN", 2)), "wrong-price-currency"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized inconsistent price error = %v; want authorization to fail before command validation", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("denied commands changed persisted records: before=%+v after=%+v", before, after)
	}
}

func TestMissingDisabledInvalidAndNoncanonicalActorsFailClosed(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	disabledActor := identity.ActorID("00000000000000000000000000000002")
	missingActor := identity.ActorID("00000000000000000000000000000003")
	seedAdditionalActor(t, fixture.store, disabledActor, testRole, false)
	for _, test := range []struct {
		name  string
		actor identity.ActorID
		want  error
	}{
		{name: "missing persistent actor", actor: missingActor, want: ErrForbidden},
		{name: "disabled persistent actor", actor: disabledActor, want: ErrForbidden},
		{name: "invalid actor reference", actor: "synthetic-user", want: ErrInvalidActor},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := counts(t, fixture.store)
			if _, err := fixture.service.CreateCategory(context.Background(), test.actor, "Rejected", "actor-rejection"); !errors.Is(err, test.want) {
				t.Fatalf("CreateCategory error = %v; want %v", err, test.want)
			}
			if after := counts(t, fixture.store); after != before {
				t.Fatalf("rejected actor changed persisted records: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestReadPermissionAndMissingEntityFailuresAreClosed(t *testing.T) {
	ctx := context.Background()
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	missingID := "00000000000000000000000000000099"
	before := counts(t, fixture.store)
	if _, err := fixture.service.GetCategory(ctx, fixture.actor, missingID, ReadOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetCategory for missing ID error = %v; want ErrNotFound", err)
	}
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, missingID, 1, "Missing", "update-missing-category"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateCategory for missing ID error = %v; want ErrNotFound", err)
	}
	if _, err := fixture.service.ArchiveProduct(ctx, fixture.actor, missingID, 1, "archive-missing-product"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ArchiveProduct for missing ID error = %v; want ErrNotFound", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("missing-entity commands wrote records: before=%+v after=%+v", before, after)
	}

	readDenied := newServiceFixture(t, authorization.PermissionCatalogCreate)
	createCategory(t, readDenied, "Solo creación", "read-denied-setup")
	readCounts := counts(t, readDenied.store)
	if _, err := readDenied.service.ListCategories(ctx, readDenied.actor, ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ListCategories without catalog.read error = %v; want ErrForbidden", err)
	}
	if _, err := readDenied.service.ListProducts(ctx, readDenied.actor, ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ListProducts without catalog.read error = %v; want ErrForbidden", err)
	}
	if after := counts(t, readDenied.store); after != readCounts {
		t.Fatalf("denied reads changed persisted records: before=%+v after=%+v", readCounts, after)
	}
}

func TestOwnerAndAdministratorRoleNamesCannotGrantOwnerReservedPermission(t *testing.T) {
	ctx := context.Background()
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	service, err := New(fixture.store, fixture.currency, authorization.PermissionCatalogRead)
	if err != nil {
		t.Fatalf("construct catalog service with reserved synthetic read permission: %v", err)
	}
	setActorOverride(t, fixture.store, fixture.actor, authorization.PermissionCatalogRead, "allow")
	for _, roleName := range []string{"owner", "administrator"} {
		if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE roles SET name = ? WHERE role_id = ?`, roleName, testRole)
			return err
		}); err != nil {
			t.Fatalf("set synthetic role label %q: %v", roleName, err)
		}
		if _, err := service.ListCategories(ctx, fixture.actor, ReadOptions{}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("role named %q accessed owner-reserved permission: %v", roleName, err)
		}
	}
}

func TestUpdatePriceAndArchiveMutationsPersistExactAuditAndOutboxSnapshots(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	category := createCategory(t, fixture, "Bebidas", "category-source")
	destination := createCategory(t, fixture, "Comida", "category-destination")
	product := createProduct(t, fixture, "Agua", category, mustMoney(t, 1999, fixture.currency), "product-mutation")
	updatedCategory, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), category.Version, "Bebidas frías", "category-update")
	if err != nil || updatedCategory.Version != 2 || updatedCategory.Name != "Bebidas frías" {
		t.Fatalf("UpdateCategory() = %+v, %v", updatedCategory, err)
	}
	updatedProduct, err := fixture.service.UpdateProduct(ctx, fixture.actor, product.ID.String(), product.Version, "Agua mineral", destination.ID.String(), "product-update")
	if err != nil || updatedProduct.Version != 2 || updatedProduct.CategoryID != destination.ID || updatedProduct.BasePrice.MinorUnits() != 1999 {
		t.Fatalf("UpdateProduct() = %+v, %v; non-price update must preserve price", updatedProduct, err)
	}
	pricedProduct, err := fixture.service.ModifyProductPrice(ctx, fixture.actor, product.ID.String(), updatedProduct.Version, mustMoney(t, 22500, fixture.currency), "product-price")
	if err != nil || pricedProduct.Version != 3 || pricedProduct.BasePrice.MinorUnits() != 22500 {
		t.Fatalf("ModifyProductPrice() = %+v, %v", pricedProduct, err)
	}
	archived, err := fixture.service.ArchiveProduct(ctx, fixture.actor, product.ID.String(), pricedProduct.Version, "product-archive")
	if err != nil || archived.IsActive || archived.Version != 4 {
		t.Fatalf("ArchiveProduct() = %+v, %v", archived, err)
	}
	if _, err := fixture.service.GetProduct(ctx, fixture.actor, product.ID.String(), ReadOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("default GetProduct on archived product error = %v; want ErrNotFound", err)
	}
	archivedView, err := fixture.service.GetProduct(ctx, fixture.actor, product.ID.String(), ReadOptions{IncludeArchived: true})
	if err != nil || archivedView.IsActive || archivedView.Version != 4 {
		t.Fatalf("explicit archived product inspection = %+v, %v", archivedView, err)
	}
	visibleProducts, err := fixture.service.ListProducts(ctx, fixture.actor, ReadOptions{})
	if err != nil || len(visibleProducts) != 0 {
		t.Fatalf("default list after product archive = %+v, %v; archived product must be hidden", visibleProducts, err)
	}

	type productSnapshot struct {
		ID             catalog.ID `json:"id"`
		Name           string     `json:"name"`
		CategoryID     catalog.ID `json:"category_id"`
		BasePriceMinor int64      `json:"base_price_minor"`
		CurrencyCode   string     `json:"currency_code"`
		CurrencyScale  uint8      `json:"currency_scale"`
		IsActive       bool       `json:"is_active"`
		Version        int64      `json:"version"`
	}
	var details struct {
		Previous productSnapshot `json:"previous"`
		Result   productSnapshot `json:"result"`
	}
	var action, entityType, entityID, detailsJSON string
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT action, entity_type, entity_id, details_json FROM audit_records WHERE action = ?`, "catalog.product.price_modified").Scan(&action, &entityType, &entityID, &detailsJSON)
	}); err != nil {
		t.Fatalf("read price audit record: %v", err)
	}
	if err := json.Unmarshal([]byte(detailsJSON), &details); err != nil {
		t.Fatalf("decode price audit details: %v", err)
	}
	if action != "catalog.product.price_modified" || entityType != "product" || entityID != product.ID.String() || details.Previous.BasePriceMinor != 1999 || details.Previous.CurrencyCode != "USD" || details.Previous.CurrencyScale != 2 || details.Result.BasePriceMinor != 22500 || details.Result.CurrencyCode != "USD" || details.Result.CurrencyScale != 2 || details.Result.Version != 3 {
		t.Fatalf("price audit details do not preserve exact previous/result values: action=%q type=%q id=%q details=%+v", action, entityType, entityID, details)
	}
	var eventType, aggregateType, payloadJSON string
	var aggregateVersion int64
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT event_type, aggregate_type, aggregate_version, payload_json FROM outbox_events WHERE event_type = ?`, "catalog.product.price_modified").Scan(&eventType, &aggregateType, &aggregateVersion, &payloadJSON)
	}); err != nil {
		t.Fatalf("read price outbox event: %v", err)
	}
	if eventType != "catalog.product.price_modified" || aggregateType != "product" || aggregateVersion != 3 || payloadJSON != detailsJSON {
		t.Fatalf("price outbox event = (%q, %q, %d, %s), want matching durable price snapshot", eventType, aggregateType, aggregateVersion, payloadJSON)
	}
}

func TestArchivedCategoryHidesActiveProductsUnlessExplicitlyIncluded(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	category := createCategory(t, fixture, "Temporada", "category-archived")
	activeCategory := createCategory(t, fixture, "General", "category-active")
	product := createProduct(t, fixture, "Bebida temporal", category, mustMoney(t, 1, fixture.currency), "product-hidden")
	archivedCategory, err := fixture.service.ArchiveCategory(ctx, fixture.actor, category.ID.String(), category.Version, "archive-category")
	if err != nil || archivedCategory.IsActive || archivedCategory.Version != 2 {
		t.Fatalf("ArchiveCategory() = %+v, %v", archivedCategory, err)
	}
	if _, err := fixture.service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("default GetCategory on archived category error = %v; want ErrNotFound", err)
	}
	archivedCategoryView, err := fixture.service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{IncludeArchived: true})
	if err != nil || archivedCategoryView.IsActive || archivedCategoryView.Version != 2 {
		t.Fatalf("explicit archived category inspection = %+v, %v", archivedCategoryView, err)
	}
	if _, err := fixture.service.GetProduct(ctx, fixture.actor, product.ID.String(), ReadOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("default GetProduct through archived category error = %v; want ErrNotFound", err)
	}
	products, err := fixture.service.ListProducts(ctx, fixture.actor, ReadOptions{})
	if err != nil || len(products) != 0 {
		t.Fatalf("default product selector = %+v, %v; archived category product must be hidden", products, err)
	}
	historical, err := fixture.service.GetProduct(ctx, fixture.actor, product.ID.String(), ReadOptions{IncludeArchived: true})
	if err != nil || historical.ID != product.ID || !historical.IsActive {
		t.Fatalf("explicit archived inspection = %+v, %v; archive must not cascade", historical, err)
	}
	allCategories, err := fixture.service.ListCategories(ctx, fixture.actor, ReadOptions{IncludeArchived: true})
	if err != nil || len(allCategories) != 2 || allCategories[0].IsActive == allCategories[1].IsActive {
		t.Fatalf("explicit category list = %+v, %v; want active and archived records", allCategories, err)
	}
	if _, err := fixture.service.CreateProduct(ctx, fixture.actor, "Rejected", category.ID.String(), mustMoney(t, 0, fixture.currency), "create-archived-category"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("CreateProduct into archived category error = %v; want ErrInvalidState", err)
	}
	otherProduct := createProduct(t, fixture, "Bebida general", activeCategory, mustMoney(t, 1, fixture.currency), "product-reassign-source")
	if _, err := fixture.service.UpdateProduct(ctx, fixture.actor, otherProduct.ID.String(), otherProduct.Version, "Bebida movida", category.ID.String(), "move-archived-category"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reassign active product into archived category error = %v; want ErrInvalidState", err)
	}
	if _, err := fixture.service.UpdateProduct(ctx, fixture.actor, product.ID.String(), product.Version, "Moved", activeCategory.ID.String(), "move-active-category"); err != nil {
		t.Fatalf("reassign active product to active category: %v", err)
	}
	if _, err := fixture.service.ArchiveProduct(ctx, fixture.actor, product.ID.String(), 1, "stale-archive-after-update"); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale archive error = %v; want ErrVersionConflict", err)
	}
}

func TestDuplicateNamesFollowSchemaNOCASEAndArchiveRules(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	category := createCategory(t, fixture, "Bebidas", "category-unique")
	if _, err := fixture.service.CreateCategory(context.Background(), fixture.actor, " bebidas ", "duplicate-category"); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("duplicate active category name error = %v; want ErrDuplicateName", err)
	}
	otherCategory := createCategory(t, fixture, "Alimentos", "category-other")
	if _, err := fixture.service.UpdateCategory(context.Background(), fixture.actor, otherCategory.ID.String(), otherCategory.Version, "BEBIDAS", "duplicate-category-update"); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("duplicate category name during update error = %v; want ErrDuplicateName", err)
	}
	product := createProduct(t, fixture, "Agua", category, mustMoney(t, 10, fixture.currency), "product-unique")
	if _, err := fixture.service.CreateProduct(context.Background(), fixture.actor, "agua", category.ID.String(), mustMoney(t, 20, fixture.currency), "duplicate-product"); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("duplicate active product name in category error = %v; want ErrDuplicateName", err)
	}
	if _, err := fixture.service.CreateProduct(context.Background(), fixture.actor, "Agua", otherCategory.ID.String(), mustMoney(t, 20, fixture.currency), "same-name-other-category"); err != nil {
		t.Fatalf("same product name in a different category: %v", err)
	}
	otherProduct := createProduct(t, fixture, "Jugo", category, mustMoney(t, 15, fixture.currency), "product-update-unique")
	if _, err := fixture.service.UpdateProduct(context.Background(), fixture.actor, otherProduct.ID.String(), otherProduct.Version, "agua", category.ID.String(), "duplicate-product-update"); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("duplicate product name during update error = %v; want ErrDuplicateName", err)
	}
	if _, err := fixture.service.ArchiveProduct(context.Background(), fixture.actor, product.ID.String(), product.Version, "archive-for-name-reuse"); err != nil {
		t.Fatalf("archive product for name reuse: %v", err)
	}
	if _, err := fixture.service.CreateProduct(context.Background(), fixture.actor, "Agua", category.ID.String(), mustMoney(t, 30, fixture.currency), "reused-archived-product-name"); err != nil {
		t.Fatalf("reuse archived product name: %v", err)
	}
	if _, err := fixture.service.ArchiveCategory(context.Background(), fixture.actor, category.ID.String(), category.Version, "archive-for-category-name-reuse"); err != nil {
		t.Fatalf("archive category for name reuse: %v", err)
	}
	if _, err := fixture.service.CreateCategory(context.Background(), fixture.actor, "BEBIDAS", "reused-archived-category-name"); err != nil {
		t.Fatalf("reuse archived category name: %v", err)
	}
}

func TestOptimisticVersionConflictAndInt64BoundaryAreSafe(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	category := createCategory(t, fixture, "Bebidas", "category-version")
	updated, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), 1, "Bebidas frías", "category-version-update")
	if err != nil || updated.Version != 2 {
		t.Fatalf("first versioned update = %+v, %v", updated, err)
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), 1, "Stale overwrite", "stale-category-update"); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale update error = %v; want ErrVersionConflict", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("stale update wrote records: before=%+v after=%+v", before, after)
	}
	const maxInt64 = int64(9223372036854775807)
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE categories SET version = ? WHERE id = ?`, maxInt64, category.ID.String())
		return err
	}); err != nil {
		t.Fatalf("set synthetic version boundary: %v", err)
	}
	before = counts(t, fixture.store)
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), maxInt64, "Overflow", "max-version-update"); !errors.Is(err, ErrVersionExhausted) {
		t.Fatalf("max-version update error = %v; want ErrVersionExhausted", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("max-version rejection wrote records: before=%+v after=%+v", before, after)
	}
	current, err := fixture.service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{})
	if err != nil || current.Name != "Bebidas frías" || current.Version != maxInt64 {
		t.Fatalf("record after version-boundary rejection = %+v, %v", current, err)
	}
}

func TestIdempotencyReplaysBeforeVersionCheckAndIsActorScoped(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	created := createCategory(t, fixture, "Primera", "same-create-key")
	var auditActor string
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT actor_id FROM audit_records WHERE entity_id = ? AND action = 'catalog.category.created'`, created.ID.String()).Scan(&auditActor)
	}); err != nil || auditActor != fixture.actor.String() {
		t.Fatalf("historical audit actor = %q, %v; want persisted actor identity %q", auditActor, err, fixture.actor)
	}
	replayed, err := fixture.service.CreateCategory(ctx, fixture.actor, "Primera", "same-create-key")
	if err != nil || replayed.ID != created.ID || replayed.Version != created.Version {
		t.Fatalf("identical create retry = %+v, %v; want original result %+v", replayed, err, created)
	}
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Otra", "same-create-key"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different request with reused idempotency key error = %v; want ErrIdempotencyConflict", err)
	}
	updated, err := fixture.service.UpdateCategory(ctx, fixture.actor, created.ID.String(), 1, "Segunda", "update-once")
	if err != nil || updated.Version != 2 {
		t.Fatalf("first update result = %+v, %v", updated, err)
	}
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, created.ID.String(), 2, "Tercera", "update-later"); err != nil {
		t.Fatalf("later update result: %v", err)
	}
	updatedReplay, err := fixture.service.UpdateCategory(ctx, fixture.actor, created.ID.String(), 1, "Segunda", "update-once")
	if err != nil || updatedReplay.Version != 2 || updatedReplay.Name != "Segunda" {
		t.Fatalf("old-version identical retry = %+v, %v; want stored original response", updatedReplay, err)
	}
	current, err := fixture.service.GetCategory(ctx, fixture.actor, created.ID.String(), ReadOptions{})
	if err != nil || current.Version != 3 || current.Name != "Tercera" {
		t.Fatalf("replay overwrote current category: %+v, %v", current, err)
	}
	actorB := identity.ActorID("00000000000000000000000000000002")
	seedAdditionalActor(t, fixture.store, actorB, testRole, true)
	actorBResult, err := fixture.service.CreateCategory(ctx, actorB, "Actor B", "same-actor-key")
	if err != nil {
		t.Fatalf("actor B create: %v", err)
	}
	actorAResult, err := fixture.service.CreateCategory(ctx, fixture.actor, "Actor A", "same-actor-key")
	if err != nil || actorAResult.ID == actorBResult.ID {
		t.Fatalf("same key across actors = %+v, %v; actor B result=%+v", actorAResult, err, actorBResult)
	}
	setActorOverride(t, fixture.store, fixture.actor, authorization.PermissionCatalogCreate, "deny")
	before := counts(t, fixture.store)
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Primera", "same-create-key"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("authorization on idempotent replay error = %v; want ErrForbidden", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("denied replay changed records: before=%+v after=%+v", before, after)
	}
}

func TestPersistentAuthorizationChangesApplyWithoutServiceReconstruction(t *testing.T) {
	ctx := context.Background()
	fixture := newServiceFixture(t, authorization.PermissionCatalogRead, authorization.PermissionCatalogCreate)
	category := createCategory(t, fixture, "Autorización dinámica", "dynamic-auth-create")
	service := fixture.service

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, testRole, string(authorization.PermissionCatalogRead))
		return err
	}); err != nil {
		t.Fatalf("revoke current role read grant: %v", err)
	}
	if _, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after grant revocation = %v; want ErrForbidden", err)
	}

	const reassignedRole = "0000000000000000000000000000000b"
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, 'manager', 1)`, reassignedRole); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, reassignedRole, string(authorization.PermissionCatalogRead)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE actors SET role_id = ? WHERE actor_id = ?`, reassignedRole, fixture.actor.String())
		return err
	}); err != nil {
		t.Fatalf("reassign actor to currently authorized role: %v", err)
	}
	if got, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); err != nil || got.ID != category.ID {
		t.Fatalf("read after role reassignment without service reconstruction = %+v, %v", got, err)
	}

	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id = ? AND permission_id = ?`, reassignedRole, string(authorization.PermissionCatalogRead))
		return err
	}); err != nil {
		t.Fatalf("revoke reassigned role read grant: %v", err)
	}
	if _, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after current role grant revocation = %v; want ErrForbidden", err)
	}

	setActorOverride(t, fixture.store, fixture.actor, authorization.PermissionCatalogRead, "allow")
	if got, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); err != nil || got.ID != category.ID {
		t.Fatalf("read after individual allow without service reconstruction = %+v, %v", got, err)
	}
	setActorOverride(t, fixture.store, fixture.actor, authorization.PermissionCatalogRead, "deny")
	if _, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after individual deny = %v; want ErrForbidden", err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM actor_permission_overrides WHERE actor_id = ? AND permission_id = ?`, fixture.actor.String(), string(authorization.PermissionCatalogRead)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, fixture.actor.String())
		return err
	}); err != nil {
		t.Fatalf("clear override and deactivate persistent actor: %v", err)
	}
	before := counts(t, fixture.store)
	if _, err := service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after actor deactivation = %v; want ErrForbidden", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("denied read after actor deactivation changed records: before=%+v after=%+v", before, after)
	}
}

func TestMutationAndAuditOutboxIdempotencyRollbackTogether(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_reject_catalog_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type = 'catalog.category.created' BEGIN SELECT RAISE(ABORT, 'synthetic outbox failure'); END`)
		return err
	}); err != nil {
		t.Fatalf("install test-only outbox failure trigger: %v", err)
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Rollback", "retry-after-failure"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("triggered outbox failure error = %v; want ErrPersistence", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("failed mutation did not roll back domain/audit/outbox/idempotency writes: before=%+v after=%+v", before, after)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER test_reject_catalog_outbox`)
		return err
	}); err != nil {
		t.Fatalf("remove test-only outbox failure trigger: %v", err)
	}
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Rollback", "retry-after-failure"); err != nil {
		t.Fatalf("retry after rolled-back operation: %v", err)
	}
	if got := counts(t, fixture.store); got != (recordCounts{categories: 1, audits: 1, events: 1, idempotency: 1}) {
		t.Fatalf("successful retry counts = %+v", got)
	}
}

func TestCatalogDataPersistsWhenEncryptedStoreClosesAndReopens(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	category := createCategory(t, fixture, "Persistente", "persistent-category")
	product := createProduct(t, fixture, "Registro sintético", category, mustMoney(t, 9223372036854775807, fixture.currency), "persistent-product")
	if err := fixture.store.Close(); err != nil {
		t.Fatalf("close encrypted store: %v", err)
	}
	reopened, err := storage.Open(context.Background(), fixture.path, fixture.key)
	if err != nil {
		t.Fatalf("reopen existing encrypted store: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	service, err := New(reopened, fixture.currency)
	if err != nil {
		t.Fatalf("construct service around reopened store: %v", err)
	}
	got, err := service.GetProduct(context.Background(), fixture.actor, product.ID.String(), ReadOptions{})
	if err != nil || got.ID != product.ID || got.BasePrice.MinorUnits() != 9223372036854775807 || got.BasePrice.Currency().Code() != "USD" {
		t.Fatalf("reopened product = %+v, %v", got, err)
	}
}

type concurrentResult[T any] struct {
	value T
	err   error
}

func runConcurrently[T any](calls ...func() (T, error)) []concurrentResult[T] {
	ready := make(chan struct{}, len(calls))
	start := make(chan struct{})
	results := make(chan concurrentResult[T], len(calls))
	for _, call := range calls {
		go func(call func() (T, error)) {
			ready <- struct{}{}
			<-start
			value, err := call()
			results <- concurrentResult[T]{value: value, err: err}
		}(call)
	}
	for range calls {
		<-ready
	}
	close(start)
	completed := make([]concurrentResult[T], 0, len(calls))
	for range calls {
		completed = append(completed, <-results)
	}
	return completed
}

func TestConcurrentIdenticalCreateCommitsOneMutation(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	results := runConcurrently(
		func() (catalog.Category, error) {
			return fixture.service.CreateCategory(ctx, fixture.actor, "Concurrente", "same-retry")
		},
		func() (catalog.Category, error) {
			return fixture.service.CreateCategory(ctx, fixture.actor, "Concurrente", "same-retry")
		},
	)
	if results[0].err != nil || results[1].err != nil {
		t.Fatalf("identical concurrent results errors = %v, %v; want both successful", results[0].err, results[1].err)
	}
	if results[0].value.ID != results[1].value.ID || results[0].value.Version != 1 || results[1].value.Version != 1 {
		t.Fatalf("identical concurrent results differ: %+v and %+v", results[0].value, results[1].value)
	}
	if got := counts(t, fixture.store); got != (recordCounts{categories: 1, audits: 1, events: 1, idempotency: 1}) {
		t.Fatalf("identical concurrent calls committed duplicate records: %+v", got)
	}
}

func TestConcurrentConflictingCreateRequestsCannotBothUseOneKey(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	results := runConcurrently(
		func() (catalog.Category, error) {
			return fixture.service.CreateCategory(ctx, fixture.actor, "Primera", "conflicting-retry")
		},
		func() (catalog.Category, error) {
			return fixture.service.CreateCategory(ctx, fixture.actor, "Segunda", "conflicting-retry")
		},
	)
	successes, conflicts := 0, 0
	for _, result := range results {
		if result.err == nil {
			successes++
		} else if errors.Is(result.err, ErrIdempotencyConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent conflicting request error: %v", result.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent same-key outcomes: successes=%d conflicts=%d; want one each", successes, conflicts)
	}
	if got := counts(t, fixture.store); got != (recordCounts{categories: 1, audits: 1, events: 1, idempotency: 1}) {
		t.Fatalf("conflicting requests committed inconsistent records: %+v", got)
	}
}

func TestConcurrentUpdatesWithSameExpectedVersionHaveOneWinner(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	category := createCategory(t, fixture, "Concurrente", "concurrent-update-setup")
	before := counts(t, fixture.store)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	results := runConcurrently(
		func() (catalog.Category, error) {
			return fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), category.Version, "Nombre A", "update-a")
		},
		func() (catalog.Category, error) {
			return fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), category.Version, "Nombre B", "update-b")
		},
	)
	successes, conflicts := 0, 0
	for _, result := range results {
		if result.err == nil {
			successes++
			if result.value.Version != category.Version+1 {
				t.Fatalf("winning update version = %d; want %d", result.value.Version, category.Version+1)
			}
		} else if errors.Is(result.err, ErrVersionConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent update error: %v", result.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("same-version update outcomes: successes=%d conflicts=%d; want one each", successes, conflicts)
	}
	current, err := fixture.service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{})
	if err != nil || current.Version != category.Version+1 || (current.Name != "Nombre A" && current.Name != "Nombre B") {
		t.Fatalf("concurrent update winner state = %+v, %v", current, err)
	}
	if got, want := counts(t, fixture.store), (recordCounts{categories: before.categories, audits: before.audits + 1, events: before.events + 1, idempotency: before.idempotency + 1}); got != want {
		t.Fatalf("concurrent updates wrote other than one complete mutation: got=%+v want=%+v", got, want)
	}
}

func TestIdempotentRetrySurvivesEncryptedStoreAndServiceRestart(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Original", "lost-response"); err != nil {
		t.Fatalf("commit operation whose response is treated as lost: %v", err)
	}
	created, err := fixture.service.ListCategories(ctx, fixture.actor, ReadOptions{})
	if err != nil || len(created) != 1 || created[0].Version != 1 {
		t.Fatalf("read committed synthetic entity before restart: %+v, %v", created, err)
	}
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, created[0].ID.String(), 1, "Actual posterior", "advance-version"); err != nil {
		t.Fatalf("advance entity after the original response was lost: %v", err)
	}
	if err := fixture.store.Close(); err != nil {
		t.Fatalf("close encrypted installation before restart: %v", err)
	}
	reopened, err := storage.Open(ctx, fixture.path, fixture.key)
	if err != nil {
		t.Fatalf("reopen encrypted installation after process restart: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restartedService, err := New(reopened, fixture.currency)
	if err != nil {
		t.Fatalf("reconstruct catalog service after restart: %v", err)
	}
	beforeRetry := counts(t, reopened)
	replayed, err := restartedService.CreateCategory(ctx, fixture.actor, "Original", "lost-response")
	if err != nil || replayed.ID != created[0].ID || replayed.Name != "Original" || replayed.Version != 1 {
		t.Fatalf("post-restart retry = %+v, %v; want the original version-1 result", replayed, err)
	}
	current, err := restartedService.GetCategory(ctx, fixture.actor, created[0].ID.String(), ReadOptions{})
	if err != nil || current.Name != "Actual posterior" || current.Version != 2 {
		t.Fatalf("post-restart retry changed current entity: %+v, %v", current, err)
	}
	if _, err := restartedService.CreateCategory(ctx, fixture.actor, "Different request", "lost-response"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("post-restart idempotency-key reuse error = %v; want ErrIdempotencyConflict", err)
	}
	setActorOverride(t, reopened, fixture.actor, authorization.PermissionCatalogCreate, "deny")
	if _, err := restartedService.CreateCategory(ctx, fixture.actor, "Original", "lost-response"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("post-restart replay without permission error = %v; want ErrForbidden", err)
	}
	if after := counts(t, reopened); after != beforeRetry {
		t.Fatalf("post-restart retry/rejections wrote duplicate or partial records: before=%+v after=%+v", beforeRetry, after)
	}
}

func TestAuditInsertionFailureRollsBackAndAllowsRetry(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_reject_catalog_audit BEFORE INSERT ON audit_records WHEN NEW.action = 'catalog.category.created' BEGIN SELECT RAISE(ABORT, 'synthetic audit failure'); END`)
		return err
	}); err != nil {
		t.Fatalf("install test-only audit failure trigger: %v", err)
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Audit rollback", "retry-after-audit-failure"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("triggered audit insertion error = %v; want ErrPersistence", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("audit failure partially committed catalog state: before=%+v after=%+v", before, after)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER test_reject_catalog_audit`)
		return err
	}); err != nil {
		t.Fatalf("remove test-only audit failure trigger: %v", err)
	}
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Audit rollback", "retry-after-audit-failure"); err != nil {
		t.Fatalf("retry after rolled-back audit insertion: %v", err)
	}
	if got := counts(t, fixture.store); got != (recordCounts{categories: 1, audits: 1, events: 1, idempotency: 1}) {
		t.Fatalf("audit failure retry counts = %+v", got)
	}
}

func TestIdempotencyInsertionFailureRollsBackAllAssociatedRecords(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_reject_catalog_idempotency BEFORE INSERT ON idempotency_records WHEN NEW.idempotency_key = 'retry-after-idempotency-failure' BEGIN SELECT RAISE(ABORT, 'synthetic idempotency failure'); END`)
		return err
	}); err != nil {
		t.Fatalf("install test-only idempotency failure trigger: %v", err)
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Idempotency rollback", "retry-after-idempotency-failure"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("triggered idempotency insertion error = %v; want ErrPersistence", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("idempotency failure partially committed associated records: before=%+v after=%+v", before, after)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER test_reject_catalog_idempotency`)
		return err
	}); err != nil {
		t.Fatalf("remove test-only idempotency failure trigger: %v", err)
	}
	if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Idempotency rollback", "retry-after-idempotency-failure"); err != nil {
		t.Fatalf("retry after rolled-back idempotency insertion: %v", err)
	}
	if got := counts(t, fixture.store); got != (recordCounts{categories: 1, audits: 1, events: 1, idempotency: 1}) {
		t.Fatalf("idempotency failure retry counts = %+v", got)
	}
}

func TestSelectedEntityUpdateFailurePreservesContentsAndVersion(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	ctx := context.Background()
	category := createCategory(t, fixture, "Preservada", "update-failure-setup")
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_reject_catalog_update BEFORE UPDATE OF name ON categories WHEN NEW.name = 'Update rechazado' BEGIN SELECT RAISE(ABORT, 'synthetic mutation failure'); END`)
		return err
	}); err != nil {
		t.Fatalf("install test-only catalog update failure trigger: %v", err)
	}
	before := counts(t, fixture.store)
	if _, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), category.Version, "Update rechazado", "retry-after-update-failure"); !errors.Is(err, ErrPersistence) {
		t.Fatalf("triggered catalog update error = %v; want ErrPersistence", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("failed selected-entity update wrote associated records: before=%+v after=%+v", before, after)
	}
	current, err := fixture.service.GetCategory(ctx, fixture.actor, category.ID.String(), ReadOptions{})
	if err != nil || current.Name != "Preservada" || current.Version != category.Version {
		t.Fatalf("entity after failed update = %+v, %v; want unchanged contents/version", current, err)
	}
	if err := fixture.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER test_reject_catalog_update`)
		return err
	}); err != nil {
		t.Fatalf("remove test-only catalog update failure trigger: %v", err)
	}
	updated, err := fixture.service.UpdateCategory(ctx, fixture.actor, category.ID.String(), category.Version, "Update aceptado", "retry-after-update-failure")
	if err != nil || updated.Name != "Update aceptado" || updated.Version != category.Version+1 {
		t.Fatalf("retry after failed selected-entity update = %+v, %v", updated, err)
	}
}

func TestCanceledCatalogMutationPropagatesCancellationWithoutWrites(t *testing.T) {
	fixture := newServiceFixture(t, fullCatalogGrants()...)
	for _, test := range []struct {
		name    string
		context func() (context.Context, context.CancelFunc)
		want    error
	}{
		{
			name: "canceled",
			context: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			want: context.Canceled,
		},
		{
			name: "deadline exceeded",
			context: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Time{})
			},
			want: context.DeadlineExceeded,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := test.context()
			defer cancel()
			before := counts(t, fixture.store)
			if _, err := fixture.service.CreateCategory(ctx, fixture.actor, "Cancelada", "canceled-command"); !errors.Is(err, test.want) {
				t.Fatalf("canceled catalog command error = %v; want %v", err, test.want)
			}
			if after := counts(t, fixture.store); after != before {
				t.Fatalf("canceled catalog command wrote records: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestCatalogRecordsAndIdempotencySurviveAuthenticatedBackupRestore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	const sentinel = "PVD-SYNTHETIC-CATALOG-BACKUP-84c91f"
	const ownerPassphrase = "synthetic catalog backup owner passphrase"
	vault, recoveryCredential, err := keycustody.Initialize(ctx, filepath.Join(root, "source"), ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize isolated encrypted source installation: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	currency := mustCurrency(t, "USD", 2)
	actor := testActor
	var service *Service
	var sourceSnapshot [][]string
	var originalCategory catalog.Category
	var archivedCategory catalog.Category
	var pricedProduct catalog.Product
	var zeroProduct catalog.Product
	var productInArchivedCategory catalog.Product
	err = vault.WithStore(func(store *storage.Store) error {
		if err := seedPersistentIdentity(t, store, actor, testRole, "backup-operator", true, fullCatalogGrants()); err != nil {
			return err
		}
		service, err = New(store, currency)
		if err != nil {
			return err
		}
		originalCategory, err = service.CreateCategory(ctx, actor, "Bebidas", "backup-active-category")
		if err != nil {
			return err
		}
		if _, err = service.UpdateCategory(ctx, actor, originalCategory.ID.String(), originalCategory.Version, "Bebidas frías", "backup-category-update"); err != nil {
			return err
		}
		archivedCategory, err = service.CreateCategory(ctx, actor, "Archivada", "backup-archived-category")
		if err != nil {
			return err
		}
		pricedProduct, err = service.CreateProduct(ctx, actor, "Agua", originalCategory.ID.String(), mustMoney(t, 1999, currency), "backup-priced-product")
		if err != nil {
			return err
		}
		pricedProduct, err = service.ModifyProductPrice(ctx, actor, pricedProduct.ID.String(), pricedProduct.Version, mustMoney(t, 2250, currency), "backup-price-change")
		if err != nil {
			return err
		}
		zeroProduct, err = service.CreateProduct(ctx, actor, "Agua gratuita", originalCategory.ID.String(), mustMoney(t, 0, currency), "backup-zero-product")
		if err != nil {
			return err
		}
		zeroProduct, err = service.ArchiveProduct(ctx, actor, zeroProduct.ID.String(), zeroProduct.Version, "backup-archive-product")
		if err != nil {
			return err
		}
		productInArchivedCategory, err = service.CreateProduct(ctx, actor, sentinel, archivedCategory.ID.String(), mustMoney(t, 7, currency), "backup-product-in-archived-category")
		if err != nil {
			return err
		}
		archivedCategory, err = service.ArchiveCategory(ctx, actor, archivedCategory.ID.String(), archivedCategory.Version, "backup-archive-category")
		if err != nil {
			return err
		}
		sourceSnapshot, err = catalogPersistenceSnapshot(ctx, store)
		return err
	})
	if err != nil {
		t.Fatalf("create synthetic catalog state in Vault: %v", err)
	}
	backupDirectory := filepath.Join(root, "authenticated-backup")
	createdAt := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	manifest, err := vault.CreateBackup(ctx, keycustody.BackupOptions{
		DestinationDir: backupDirectory, Sequence: 9, CreatedAt: createdAt,
		OwnerPassphrase: ownerPassphrase, RecoveryCredential: recoveryCredential,
	})
	if err != nil {
		t.Fatalf("create authenticated encrypted catalog backup: %v", err)
	}
	inspected, err := keycustody.InspectBackup(backupDirectory, recoveryCredential)
	if err != nil || inspected.BackupID != manifest.BackupID || inspected.Sequence != manifest.Sequence {
		t.Fatalf("inspect catalog backup: manifest=%+v err=%v", inspected, err)
	}
	restored, _, restoredManifest, err := keycustody.RestoreBackup(ctx, keycustody.RestoreBackupOptions{
		BackupDirectory: backupDirectory, BackupCredential: recoveryCredential,
		DestinationDirectory: filepath.Join(root, "restored"), NewOwnerPassphrase: "synthetic restored catalog owner passphrase",
		Confirmation: keycustody.RestoreConfirmation{Confirmed: true, BackupID: inspected.BackupID, Sequence: inspected.Sequence},
	})
	if err != nil {
		t.Fatalf("restore authenticated catalog backup into fresh installation: %v", err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	if restoredManifest.BackupID != manifest.BackupID || restoredManifest.Sequence != manifest.Sequence {
		t.Fatalf("restore returned different backup metadata: got=%+v want=%+v", restoredManifest, manifest)
	}
	var restoredService *Service
	var restoredStore *storage.Store
	var restoredSnapshot [][]string
	err = restored.WithStore(func(store *storage.Store) error {
		restoredStore = store
		restoredService, err = New(store, currency)
		if err != nil {
			return err
		}
		restoredSnapshot, err = catalogPersistenceSnapshot(ctx, store)
		return err
	})
	if err != nil {
		t.Fatalf("construct catalog service for restored Vault: %v", err)
	}
	if !reflect.DeepEqual(restoredSnapshot, sourceSnapshot) {
		t.Fatalf("restored catalog/domain history snapshot differs from source:\nrestored=%v\nsource=%v", restoredSnapshot, sourceSnapshot)
	}
	if got := counts(t, restoredStore); got != (recordCounts{categories: 2, products: 3, audits: 9, events: 9, idempotency: 9}) {
		t.Fatalf("restored durable catalog record counts = %+v", got)
	}
	categories, err := restoredService.ListCategories(ctx, actor, ReadOptions{IncludeArchived: true})
	if err != nil || len(categories) != 2 {
		t.Fatalf("restored categories = %+v, %v; want active and archived categories", categories, err)
	}
	categoryByID := make(map[catalog.ID]catalog.Category, len(categories))
	for _, category := range categories {
		categoryByID[category.ID] = category
	}
	gotOriginalCategory := categoryByID[originalCategory.ID]
	if gotOriginalCategory.ID != originalCategory.ID || gotOriginalCategory.Name != "Bebidas frías" || gotOriginalCategory.Version != 2 || !gotOriginalCategory.IsActive {
		t.Fatalf("restored category identity/name/state/version mismatch: %+v", categories)
	}
	gotArchivedCategory := categoryByID[archivedCategory.ID]
	if gotArchivedCategory.ID != archivedCategory.ID || gotArchivedCategory.Version != 2 || gotArchivedCategory.IsActive {
		t.Fatalf("restored archived category identity/state/version mismatch: %+v", gotArchivedCategory)
	}
	products, err := restoredService.ListProducts(ctx, actor, ReadOptions{IncludeArchived: true})
	if err != nil || len(products) != 3 {
		t.Fatalf("restored products = %+v, %v; want priced, zero, and archived-category products", products, err)
	}
	productByID := make(map[catalog.ID]catalog.Product, len(products))
	for _, product := range products {
		productByID[product.ID] = product
	}
	gotPriced := productByID[pricedProduct.ID]
	if gotPriced.ID != pricedProduct.ID || gotPriced.CategoryID != originalCategory.ID || gotPriced.Version != 2 || gotPriced.BasePrice.MinorUnits() != 2250 ||
		gotPriced.BasePrice.Currency().Code() != "USD" || gotPriced.BasePrice.Currency().Scale() != 2 || !gotPriced.IsActive {
		t.Fatalf("restored changed-price product mismatch: %+v", gotPriced)
	}
	gotZero := productByID[zeroProduct.ID]
	if gotZero.ID != zeroProduct.ID || gotZero.Version != 2 || gotZero.BasePrice.MinorUnits() != 0 || gotZero.IsActive {
		t.Fatalf("restored zero-price archived product mismatch: %+v", gotZero)
	}
	gotArchivedCategoryProduct := productByID[productInArchivedCategory.ID]
	if gotArchivedCategoryProduct.ID != productInArchivedCategory.ID || gotArchivedCategoryProduct.CategoryID != archivedCategory.ID || !gotArchivedCategoryProduct.IsActive {
		t.Fatalf("restored product under archived category mismatch: %+v", gotArchivedCategoryProduct)
	}
	beforeRetry := counts(t, restoredStore)
	replayed, err := restoredService.CreateCategory(ctx, actor, "Bebidas", "backup-active-category")
	if err != nil || replayed.ID != originalCategory.ID || replayed.Version != 1 || replayed.Name != "Bebidas" {
		t.Fatalf("restored authorized retry = %+v, %v; want original version-1 result", replayed, err)
	}
	current, err := restoredService.GetCategory(ctx, actor, originalCategory.ID.String(), ReadOptions{})
	if err != nil || current.Name != "Bebidas frías" || current.Version != 2 {
		t.Fatalf("restored idempotent retry changed current catalog entity: %+v, %v", current, err)
	}
	if after := counts(t, restoredStore); after != beforeRetry {
		t.Fatalf("restored idempotent retry duplicated catalog or history rows: before=%+v after=%+v", beforeRetry, after)
	}
	if err := vault.Lock(); err != nil {
		t.Fatalf("close source Vault after backup/restore: %v", err)
	}
	for _, directory := range []string{filepath.Join(root, "source"), backupDirectory, filepath.Join(root, "restored")} {
		assertNoSyntheticPlaintext(t, directory, []byte(sentinel))
	}
	if err := vault.UnlockOwner(ctx, ownerPassphrase); err != nil {
		t.Fatalf("reopen original source installation: %v", err)
	}
	if err := vault.WithStore(func(store *storage.Store) error {
		finalSnapshot, err := catalogPersistenceSnapshot(ctx, store)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(finalSnapshot, sourceSnapshot) {
			return fmt.Errorf("source installation changed during backup/restore")
		}
		return nil
	}); err != nil {
		t.Fatalf("verify source installation remains unchanged: %v", err)
	}
	if err := restored.Lock(); err != nil {
		t.Fatalf("lock restored installation before reopening it: %v", err)
	}
	reopenedRestored, err := keycustody.Open(filepath.Join(root, "restored"))
	if err != nil {
		t.Fatalf("reopen restored installation in fresh manager: %v", err)
	}
	t.Cleanup(func() { _ = reopenedRestored.Close() })
	if err := reopenedRestored.UnlockOwner(ctx, "synthetic restored catalog owner passphrase"); err != nil {
		t.Fatalf("unlock reopened restored installation: %v", err)
	}
	if err := reopenedRestored.WithStore(func(store *storage.Store) error {
		finalSnapshot, err := catalogPersistenceSnapshot(ctx, store)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(finalSnapshot, sourceSnapshot) {
			return fmt.Errorf("reopened restored snapshot differs from source")
		}
		return nil
	}); err != nil {
		t.Fatalf("verify catalog and durable history after restored Vault reopen: %v", err)
	}
}

func catalogPersistenceSnapshot(ctx context.Context, store *storage.Store) ([][]string, error) {
	var snapshot [][]string
	err := store.Transaction(ctx, func(tx *sql.Tx) error {
		for _, table := range []struct {
			name  string
			order string
		}{
			{name: "roles", order: "role_id"},
			{name: "actors", order: "actor_id"},
			{name: "role_permission_grants", order: "role_id, permission_id"},
			{name: "actor_permission_overrides", order: "actor_id, permission_id"},
			{name: "categories", order: "id"},
			{name: "products", order: "id"},
			{name: "audit_records", order: "id"},
			{name: "outbox_events", order: "id"},
			{name: "idempotency_records", order: "scope, idempotency_key"},
		} {
			rows, err := tx.QueryContext(ctx, "SELECT * FROM "+table.name+" ORDER BY "+table.order)
			if err != nil {
				return err
			}
			columns, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return err
			}
			for rows.Next() {
				values := make([]any, len(columns))
				destinations := make([]any, len(columns))
				for index := range values {
					destinations[index] = &values[index]
				}
				if err := rows.Scan(destinations...); err != nil {
					_ = rows.Close()
					return err
				}
				row := []string{table.name}
				for _, value := range values {
					switch typed := value.(type) {
					case []byte:
						row = append(row, "bytes:"+hex.EncodeToString(typed))
					case nil:
						row = append(row, "<null>")
					default:
						row = append(row, fmt.Sprintf("%T:%v", value, value))
					}
				}
				snapshot = append(snapshot, row)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
		}
		return nil
	})
	return snapshot, err
}

func assertNoSyntheticPlaintext(t *testing.T, directory string, sentinel []byte) {
	t.Helper()
	err := filepath.Walk(directory, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(contents, sentinel) {
			return fmt.Errorf("synthetic plaintext sentinel appears in %s", info.Name())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inspect isolated encrypted artifacts under %s: %v", filepath.Base(directory), err)
	}
}
