package catalog

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/Leonisaurov/punto-de-venta/internal/money"
)

var (
	ErrInvalidTransaction = errors.New("catalog transaction is invalid")
	ErrInvalidName        = errors.New("catalog name is invalid")
	ErrInvalidRecord      = errors.New("catalog record is invalid")
	ErrNotFound           = errors.New("catalog record was not found")
	ErrInvalidState       = errors.New("catalog record state does not allow this operation")
	ErrVersionConflict    = errors.New("catalog record version conflicts with the expected version")
	ErrVersionExhausted   = errors.New("catalog record version cannot be incremented")
	ErrPersistence        = errors.New("catalog persistence failed")
)

type Category struct {
	ID       ID     `json:"id"`
	Name     string `json:"name"`
	IsActive bool   `json:"is_active"`
	Version  int64  `json:"version"`
}

type Product struct {
	ID         ID
	Name       string
	CategoryID ID
	BasePrice  money.Money
	IsActive   bool
	Version    int64
}

// NormalizeName applies the catalog's stored-name policy without changing the
// schema's documented SQLite NOCASE uniqueness semantics.
func NormalizeName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, '\x00') {
		return "", ErrInvalidName
	}
	return value, nil
}

func CategoryByID(ctx context.Context, tx *sql.Tx, id ID) (Category, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Category{}, err
	}
	if !id.Valid() {
		return Category{}, ErrInvalidID
	}
	var category Category
	var idValue string
	var active int64
	err := tx.QueryRowContext(ctx, `SELECT id, name, is_active, version FROM categories WHERE id = ?`, id.String()).Scan(
		&idValue, &category.Name, &active, &category.Version,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Category{}, ErrNotFound
	}
	if err != nil {
		return Category{}, persistenceError(ctx)
	}
	category.ID, err = ParseID(idValue)
	if active != 0 && active != 1 || err != nil || category.Version <= 0 {
		return Category{}, ErrInvalidRecord
	}
	category.IsActive = active == 1
	return category, nil
}

func ListCategories(ctx context.Context, tx *sql.Tx, includeArchived bool) ([]Category, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return nil, err
	}
	query := `SELECT id, name, is_active, version FROM categories`
	if !includeArchived {
		query += ` WHERE is_active = 1`
	}
	query += ` ORDER BY name COLLATE NOCASE, name, id`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	defer rows.Close()
	result := make([]Category, 0)
	for rows.Next() {
		var category Category
		var idValue string
		var active int64
		if err := rows.Scan(&idValue, &category.Name, &active, &category.Version); err != nil {
			return nil, persistenceError(ctx)
		}
		category.ID, err = ParseID(idValue)
		if active != 0 && active != 1 || err != nil || category.Version <= 0 {
			return nil, ErrInvalidRecord
		}
		category.IsActive = active == 1
		result = append(result, category)
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, persistenceError(ctx)
	}
	return result, nil
}

func CategoryNameExists(ctx context.Context, tx *sql.Tx, name string, excluding ID) (bool, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return false, err
	}
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM categories WHERE is_active = 1 AND name = ? COLLATE NOCASE AND id <> ?
	)`, name, excluding.String()).Scan(&exists)
	if err != nil {
		return false, persistenceError(ctx)
	}
	return exists == 1, nil
}

func InsertCategory(ctx context.Context, tx *sql.Tx, category Category) error {
	if err := validateTransaction(ctx, tx); err != nil {
		return err
	}
	name, err := NormalizeName(category.Name)
	if err != nil || !category.ID.Valid() || category.Version != 1 || !category.IsActive {
		return ErrInvalidRecord
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO categories (id, name, is_active, version) VALUES (?, ?, 1, 1)`, category.ID.String(), name); err != nil {
		return persistenceError(ctx)
	}
	return nil
}

func UpdateCategory(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64, name string) (Category, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Category{}, err
	}
	name, err := NormalizeName(name)
	if err != nil || !id.Valid() || expectedVersion <= 0 {
		return Category{}, ErrInvalidRecord
	}
	if expectedVersion == math.MaxInt64 {
		return Category{}, ErrVersionExhausted
	}
	result, err := tx.ExecContext(ctx, `UPDATE categories SET name = ?, version = version + 1 WHERE id = ? AND version = ? AND is_active = 1`, name, id.String(), expectedVersion)
	if err != nil {
		return Category{}, persistenceError(ctx)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return Category{}, persistenceError(ctx)
	} else if affected != 1 {
		return Category{}, categoryMutationMiss(ctx, tx, id, expectedVersion)
	}
	return CategoryByID(ctx, tx, id)
}

func ArchiveCategory(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64) (Category, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Category{}, err
	}
	if !id.Valid() || expectedVersion <= 0 {
		return Category{}, ErrInvalidRecord
	}
	if expectedVersion == math.MaxInt64 {
		return Category{}, ErrVersionExhausted
	}
	result, err := tx.ExecContext(ctx, `UPDATE categories SET is_active = 0, version = version + 1 WHERE id = ? AND version = ? AND is_active = 1`, id.String(), expectedVersion)
	if err != nil {
		return Category{}, persistenceError(ctx)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return Category{}, persistenceError(ctx)
	} else if affected != 1 {
		return Category{}, categoryMutationMiss(ctx, tx, id, expectedVersion)
	}
	return CategoryByID(ctx, tx, id)
}

func ProductByID(ctx context.Context, tx *sql.Tx, id ID) (Product, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Product{}, err
	}
	if !id.Valid() {
		return Product{}, ErrInvalidID
	}
	var product Product
	var active, scale int64
	var categoryID, productID, currencyCode string
	var minorUnits int64
	err := tx.QueryRowContext(ctx, `SELECT id, name, category_id, base_price_minor, currency_code, currency_scale, is_active, version FROM products WHERE id = ?`, id.String()).Scan(
		&productID, &product.Name, &categoryID, &minorUnits, &currencyCode, &scale, &active, &product.Version,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Product{}, ErrNotFound
	}
	if err != nil {
		return Product{}, persistenceError(ctx)
	}
	if active != 0 && active != 1 || scale < 0 || scale > 18 || product.Version <= 0 {
		return Product{}, ErrInvalidRecord
	}
	product.ID, err = ParseID(productID)
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	product.CategoryID, err = ParseID(categoryID)
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	currency, err := money.NewCurrency(currencyCode, uint8(scale))
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	product.BasePrice, err = money.New(minorUnits, currency)
	if err != nil || ValidateBasePrice(product.BasePrice) != nil {
		return Product{}, ErrInvalidRecord
	}
	product.IsActive = active == 1
	return product, nil
}

func ListProducts(ctx context.Context, tx *sql.Tx, includeArchived bool) ([]Product, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return nil, err
	}
	query := `SELECT p.id, p.name, p.category_id, p.base_price_minor, p.currency_code, p.currency_scale, p.is_active, p.version
		FROM products AS p JOIN categories AS c ON c.id = p.category_id`
	if !includeArchived {
		query += ` WHERE p.is_active = 1 AND c.is_active = 1`
	}
	query += ` ORDER BY p.name COLLATE NOCASE, p.name, p.id`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	defer rows.Close()
	result := make([]Product, 0)
	for rows.Next() {
		product, err := scanProduct(rows)
		if err != nil {
			if errors.Is(err, ErrInvalidRecord) {
				return nil, err
			}
			return nil, persistenceError(ctx)
		}
		result = append(result, product)
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, persistenceError(ctx)
	}
	return result, nil
}

func ProductNameExists(ctx context.Context, tx *sql.Tx, categoryID ID, name string, excluding ID) (bool, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return false, err
	}
	if !categoryID.Valid() {
		return false, ErrInvalidID
	}
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM products WHERE is_active = 1 AND category_id = ? AND name = ? COLLATE NOCASE AND id <> ?
	)`, categoryID.String(), name, excluding.String()).Scan(&exists)
	if err != nil {
		return false, persistenceError(ctx)
	}
	return exists == 1, nil
}

func InsertProduct(ctx context.Context, tx *sql.Tx, product Product) error {
	if err := validateTransaction(ctx, tx); err != nil {
		return err
	}
	name, err := NormalizeName(product.Name)
	if err != nil || !product.ID.Valid() || !product.CategoryID.Valid() || product.Version != 1 || !product.IsActive || ValidateBasePrice(product.BasePrice) != nil {
		return ErrInvalidRecord
	}
	currency := product.BasePrice.Currency()
	if _, err := tx.ExecContext(ctx, `INSERT INTO products (id, name, category_id, base_price_minor, currency_code, currency_scale, is_active, version) VALUES (?, ?, ?, ?, ?, ?, 1, 1)`,
		product.ID.String(), name, product.CategoryID.String(), product.BasePrice.MinorUnits(), currency.Code(), currency.Scale()); err != nil {
		return persistenceError(ctx)
	}
	return nil
}

func UpdateProduct(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64, name string, categoryID ID) (Product, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Product{}, err
	}
	name, err := NormalizeName(name)
	if err != nil || !id.Valid() || !categoryID.Valid() || expectedVersion <= 0 {
		return Product{}, ErrInvalidRecord
	}
	if expectedVersion == math.MaxInt64 {
		return Product{}, ErrVersionExhausted
	}
	result, err := tx.ExecContext(ctx, `UPDATE products SET name = ?, category_id = ?, version = version + 1 WHERE id = ? AND version = ? AND is_active = 1`, name, categoryID.String(), id.String(), expectedVersion)
	if err != nil {
		return Product{}, persistenceError(ctx)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return Product{}, persistenceError(ctx)
	} else if affected != 1 {
		return Product{}, productMutationMiss(ctx, tx, id, expectedVersion)
	}
	return ProductByID(ctx, tx, id)
}

func UpdateProductPrice(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64, price money.Money) (Product, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Product{}, err
	}
	if !id.Valid() || expectedVersion <= 0 || ValidateBasePrice(price) != nil {
		return Product{}, ErrInvalidRecord
	}
	if expectedVersion == math.MaxInt64 {
		return Product{}, ErrVersionExhausted
	}
	currency := price.Currency()
	result, err := tx.ExecContext(ctx, `UPDATE products SET base_price_minor = ?, currency_code = ?, currency_scale = ?, version = version + 1 WHERE id = ? AND version = ? AND is_active = 1`,
		price.MinorUnits(), currency.Code(), currency.Scale(), id.String(), expectedVersion)
	if err != nil {
		return Product{}, persistenceError(ctx)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return Product{}, persistenceError(ctx)
	} else if affected != 1 {
		return Product{}, productMutationMiss(ctx, tx, id, expectedVersion)
	}
	return ProductByID(ctx, tx, id)
}

func ArchiveProduct(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64) (Product, error) {
	if err := validateTransaction(ctx, tx); err != nil {
		return Product{}, err
	}
	if !id.Valid() || expectedVersion <= 0 {
		return Product{}, ErrInvalidRecord
	}
	if expectedVersion == math.MaxInt64 {
		return Product{}, ErrVersionExhausted
	}
	result, err := tx.ExecContext(ctx, `UPDATE products SET is_active = 0, version = version + 1 WHERE id = ? AND version = ? AND is_active = 1`, id.String(), expectedVersion)
	if err != nil {
		return Product{}, persistenceError(ctx)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return Product{}, persistenceError(ctx)
	} else if affected != 1 {
		return Product{}, productMutationMiss(ctx, tx, id, expectedVersion)
	}
	return ProductByID(ctx, tx, id)
}

func scanProduct(row interface{ Scan(...any) error }) (Product, error) {
	var product Product
	var active, scale int64
	var productID, categoryID, currencyCode string
	var minorUnits int64
	if err := row.Scan(&productID, &product.Name, &categoryID, &minorUnits, &currencyCode, &scale, &active, &product.Version); err != nil {
		return Product{}, err
	}
	if active != 0 && active != 1 || scale < 0 || scale > 18 || product.Version <= 0 {
		return Product{}, ErrInvalidRecord
	}
	var err error
	product.ID, err = ParseID(productID)
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	product.CategoryID, err = ParseID(categoryID)
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	currency, err := money.NewCurrency(currencyCode, uint8(scale))
	if err != nil {
		return Product{}, ErrInvalidRecord
	}
	product.BasePrice, err = money.New(minorUnits, currency)
	if err != nil || ValidateBasePrice(product.BasePrice) != nil {
		return Product{}, ErrInvalidRecord
	}
	product.IsActive = active == 1
	return product, nil
}

func categoryMutationMiss(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64) error {
	current, err := CategoryByID(ctx, tx, id)
	if err != nil {
		return err
	}
	if current.Version != expectedVersion {
		return ErrVersionConflict
	}
	if !current.IsActive {
		return ErrInvalidState
	}
	if current.Version == math.MaxInt64 {
		return ErrVersionExhausted
	}
	return ErrPersistence
}

func productMutationMiss(ctx context.Context, tx *sql.Tx, id ID, expectedVersion int64) error {
	current, err := ProductByID(ctx, tx, id)
	if err != nil {
		return err
	}
	if current.Version != expectedVersion {
		return ErrVersionConflict
	}
	if !current.IsActive {
		return ErrInvalidState
	}
	if current.Version == math.MaxInt64 {
		return ErrVersionExhausted
	}
	return ErrPersistence
}

func validateTransaction(ctx context.Context, tx *sql.Tx) error {
	if ctx == nil || tx == nil {
		return ErrInvalidTransaction
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func persistenceError(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrPersistence
}
