package catalogservice

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const testRole authorization.RoleID = "synthetic-catalog-operator"

type serviceFixture struct {
	service  *Service
	store    *storage.Store
	path     string
	key      []byte
	actor    *authorization.Principal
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
	policy, err := authorization.NewPolicy(authorization.PolicyInput{
		RoleGrants: map[authorization.RoleID][]authorization.Permission{testRole: grants},
	})
	if err != nil {
		t.Fatalf("create synthetic authorization policy: %v", err)
	}
	currency := mustCurrency(t, "USD", 2)
	service, err := New(store, policy, currency)
	if err != nil {
		t.Fatalf("construct catalog service: %v", err)
	}
	actor := mustPrincipal(t, "00000000000000000000000000000001", nil)
	return &serviceFixture{service: service, store: store, path: path, key: key, actor: actor, currency: currency}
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

func mustPrincipal(t *testing.T, userID string, overrides map[authorization.Permission]authorization.Override) *authorization.Principal {
	t.Helper()
	principal, err := authorization.NewPrincipal(authorization.PrincipalInput{
		UserID:    authorization.UserID(userID),
		RoleID:    testRole,
		State:     authorization.ActorActive,
		Overrides: overrides,
	})
	if err != nil {
		t.Fatalf("construct synthetic principal: %v", err)
	}
	return &principal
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
	disabled, err := authorization.NewPrincipal(authorization.PrincipalInput{
		UserID: "00000000000000000000000000000002",
		RoleID: testRole,
		State:  authorization.ActorDisabled,
	})
	if err != nil {
		t.Fatalf("construct disabled synthetic principal: %v", err)
	}
	invalidID := mustPrincipal(t, "synthetic-user", nil)
	for _, test := range []struct {
		name      string
		principal *authorization.Principal
		want      error
	}{
		{name: "missing principal", principal: nil, want: ErrForbidden},
		{name: "zero principal", principal: &authorization.Principal{}, want: ErrForbidden},
		{name: "disabled principal", principal: &disabled, want: ErrForbidden},
		{name: "noncanonical audit identity", principal: invalidID, want: ErrInvalidActor},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := counts(t, fixture.store)
			if _, err := fixture.service.CreateCategory(context.Background(), test.principal, "Rejected", "actor-rejection"); !errors.Is(err, test.want) {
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
	actorB := mustPrincipal(t, "00000000000000000000000000000002", nil)
	actorBResult, err := fixture.service.CreateCategory(ctx, actorB, "Actor B", "same-actor-key")
	if err != nil {
		t.Fatalf("actor B create: %v", err)
	}
	actorAResult, err := fixture.service.CreateCategory(ctx, fixture.actor, "Actor A", "same-actor-key")
	if err != nil || actorAResult.ID == actorBResult.ID {
		t.Fatalf("same key across actors = %+v, %v; actor B result=%+v", actorAResult, err, actorBResult)
	}
	deniedActor := mustPrincipal(t, string(fixture.actor.UserID()), map[authorization.Permission]authorization.Override{
		authorization.PermissionCatalogCreate: authorization.OverrideDeny,
	})
	before := counts(t, fixture.store)
	if _, err := fixture.service.CreateCategory(ctx, deniedActor, "Primera", "same-create-key"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("authorization on idempotent replay error = %v; want ErrForbidden", err)
	}
	if after := counts(t, fixture.store); after != before {
		t.Fatalf("denied replay changed records: before=%+v after=%+v", before, after)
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
	policy, err := authorization.NewPolicy(authorization.PolicyInput{
		RoleGrants: map[authorization.RoleID][]authorization.Permission{testRole: fullCatalogGrants()},
	})
	if err != nil {
		t.Fatalf("recreate synthetic authorization policy: %v", err)
	}
	service, err := New(reopened, policy, fixture.currency)
	if err != nil {
		t.Fatalf("construct service around reopened store: %v", err)
	}
	got, err := service.GetProduct(context.Background(), fixture.actor, product.ID.String(), ReadOptions{})
	if err != nil || got.ID != product.ID || got.BasePrice.MinorUnits() != 9223372036854775807 || got.BasePrice.Currency().Code() != "USD" {
		t.Fatalf("reopened product = %+v, %v", got, err)
	}
}
