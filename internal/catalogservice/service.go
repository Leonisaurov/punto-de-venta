package catalogservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

var (
	ErrInvalidService       = errors.New("catalog service is invalid")
	ErrInvalidCurrency      = errors.New("catalog currency configuration is invalid")
	ErrCurrencyMismatch     = errors.New("catalog amount does not match the configured currency and scale")
	ErrInvalidActor         = errors.New("catalog actor identifier is invalid for durable audit records")
	ErrForbidden            = errors.New("catalog operation is not authorized")
	ErrInvalidCommand       = errors.New("catalog command is invalid")
	ErrDuplicateName        = errors.New("an active catalog record already uses this name")
	ErrIdempotencyConflict  = errors.New("idempotency key was already used for a different request")
	ErrIdentifierGeneration = errors.New("catalog identifier generation failed")
	ErrInvalidName          = catalog.ErrInvalidName
	ErrInvalidPrice         = catalog.ErrInvalidBasePrice
	ErrMissingPrice         = errors.New("catalog price must be supplied explicitly")
	ErrNotFound             = catalog.ErrNotFound
	ErrInvalidState         = catalog.ErrInvalidState
	ErrVersionConflict      = catalog.ErrVersionConflict
	ErrVersionExhausted     = catalog.ErrVersionExhausted
	ErrPersistence          = catalog.ErrPersistence
)

type ReadOptions struct {
	IncludeArchived bool
}

// Service coordinates catalog authorization, transactions, idempotency, and
// durable mutation records. The caller retains ownership of the Store lifecycle.
type Service struct {
	store         *storage.Store
	ownerReserved []authorization.Permission
	currency      money.Currency
}

func New(store *storage.Store, currency money.Currency, ownerReserved ...authorization.Permission) (*Service, error) {
	if store == nil {
		return nil, ErrInvalidService
	}
	validatedCurrency, err := money.NewCurrency(currency.Code(), currency.Scale())
	if err != nil {
		return nil, ErrInvalidCurrency
	}
	if _, err := authorization.NewPolicy(authorization.PolicyInput{OwnerReserved: ownerReserved}); err != nil {
		return nil, ErrInvalidService
	}
	return &Service{store: store, ownerReserved: append([]authorization.Permission(nil), ownerReserved...), currency: validatedCurrency}, nil
}

func (service *Service) CreateCategory(ctx context.Context, actorRef identity.ActorID, name, idempotencyKey string) (catalog.Category, error) {
	canonicalName := strings.TrimSpace(name)
	request := struct {
		Name string `json:"name"`
	}{Name: canonicalName}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogCreate, "category.create", idempotencyKey, request, marshalCategory, unmarshalCategory,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Category, error) {
			name, err := catalog.NormalizeName(name)
			if err != nil {
				return catalog.Category{}, err
			}
			exists, err := catalog.CategoryNameExists(ctx, tx, name, "")
			if err != nil {
				return catalog.Category{}, err
			}
			if exists {
				return catalog.Category{}, ErrDuplicateName
			}
			id, err := catalog.NewID()
			if err != nil {
				return catalog.Category{}, ErrIdentifierGeneration
			}
			category := catalog.Category{ID: id, Name: name, IsActive: true, Version: 1}
			if err := catalog.InsertCategory(ctx, tx, category); err != nil {
				return catalog.Category{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "category", category.ID, "catalog.category.created", occurredAt, changeDetails{Result: category}); err != nil {
				return catalog.Category{}, err
			}
			return category, nil
		})
}

func (service *Service) GetCategory(ctx context.Context, actorRef identity.ActorID, id string, options ReadOptions) (catalog.Category, error) {
	return read(service, ctx, actorRef, authorization.PermissionCatalogRead, func(ctx context.Context, tx *sql.Tx) (catalog.Category, error) {
		categoryID, err := parseCommandID(id)
		if err != nil {
			return catalog.Category{}, err
		}
		category, err := catalog.CategoryByID(ctx, tx, categoryID)
		if err != nil {
			return catalog.Category{}, err
		}
		if !options.IncludeArchived && !category.IsActive {
			return catalog.Category{}, ErrNotFound
		}
		return category, nil
	})
}

func (service *Service) ListCategories(ctx context.Context, actorRef identity.ActorID, options ReadOptions) ([]catalog.Category, error) {
	return read(service, ctx, actorRef, authorization.PermissionCatalogRead, func(ctx context.Context, tx *sql.Tx) ([]catalog.Category, error) {
		return catalog.ListCategories(ctx, tx, options.IncludeArchived)
	})
}

func (service *Service) UpdateCategory(ctx context.Context, actorRef identity.ActorID, id string, expectedVersion int64, name, idempotencyKey string) (catalog.Category, error) {
	canonicalName := strings.TrimSpace(name)
	request := struct {
		ID              string `json:"id"`
		ExpectedVersion int64  `json:"expected_version"`
		Name            string `json:"name"`
	}{ID: id, ExpectedVersion: expectedVersion, Name: canonicalName}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogEdit, "category.update", idempotencyKey, request, marshalCategory, unmarshalCategory,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Category, error) {
			categoryID, err := parseCommandID(id)
			if err != nil {
				return catalog.Category{}, err
			}
			current, err := catalog.CategoryByID(ctx, tx, categoryID)
			if err != nil {
				return catalog.Category{}, err
			}
			if err := checkExpectedVersion(current.Version, current.IsActive, expectedVersion); err != nil {
				return catalog.Category{}, err
			}
			name, err := catalog.NormalizeName(name)
			if err != nil {
				return catalog.Category{}, err
			}
			exists, err := catalog.CategoryNameExists(ctx, tx, name, categoryID)
			if err != nil {
				return catalog.Category{}, err
			}
			if exists {
				return catalog.Category{}, ErrDuplicateName
			}
			updated, err := catalog.UpdateCategory(ctx, tx, categoryID, expectedVersion, name)
			if err != nil {
				return catalog.Category{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "category", updated.ID, "catalog.category.updated", occurredAt, changeDetails{Previous: current, Result: updated}); err != nil {
				return catalog.Category{}, err
			}
			return updated, nil
		})
}

func (service *Service) ArchiveCategory(ctx context.Context, actorRef identity.ActorID, id string, expectedVersion int64, idempotencyKey string) (catalog.Category, error) {
	request := struct {
		ID              string `json:"id"`
		ExpectedVersion int64  `json:"expected_version"`
	}{ID: id, ExpectedVersion: expectedVersion}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogArchive, "category.archive", idempotencyKey, request, marshalCategory, unmarshalCategory,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Category, error) {
			categoryID, err := parseCommandID(id)
			if err != nil {
				return catalog.Category{}, err
			}
			current, err := catalog.CategoryByID(ctx, tx, categoryID)
			if err != nil {
				return catalog.Category{}, err
			}
			if err := checkExpectedVersion(current.Version, current.IsActive, expectedVersion); err != nil {
				return catalog.Category{}, err
			}
			archived, err := catalog.ArchiveCategory(ctx, tx, categoryID, expectedVersion)
			if err != nil {
				return catalog.Category{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "category", archived.ID, "catalog.category.archived", occurredAt, changeDetails{Previous: current, Result: archived}); err != nil {
				return catalog.Category{}, err
			}
			return archived, nil
		})
}

func (service *Service) CreateProduct(ctx context.Context, actorRef identity.ActorID, name, categoryID string, price money.Money, idempotencyKey string) (catalog.Product, error) {
	canonicalName := strings.TrimSpace(name)
	request := struct {
		Name          string `json:"name"`
		CategoryID    string `json:"category_id"`
		PriceMinor    int64  `json:"price_minor"`
		CurrencyCode  string `json:"currency_code"`
		CurrencyScale uint8  `json:"currency_scale"`
	}{Name: canonicalName, CategoryID: categoryID, PriceMinor: price.MinorUnits(), CurrencyCode: price.Currency().Code(), CurrencyScale: price.Currency().Scale()}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogCreate, "product.create", idempotencyKey, request, marshalProduct, unmarshalProduct,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Product, error) {
			name, err := catalog.NormalizeName(name)
			if err != nil {
				return catalog.Product{}, err
			}
			parsedCategoryID, err := parseCommandID(categoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := service.validateConfiguredPrice(price); err != nil {
				return catalog.Product{}, err
			}
			category, err := catalog.CategoryByID(ctx, tx, parsedCategoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			if !category.IsActive {
				return catalog.Product{}, ErrInvalidState
			}
			exists, err := catalog.ProductNameExists(ctx, tx, parsedCategoryID, name, "")
			if err != nil {
				return catalog.Product{}, err
			}
			if exists {
				return catalog.Product{}, ErrDuplicateName
			}
			id, err := catalog.NewID()
			if err != nil {
				return catalog.Product{}, ErrIdentifierGeneration
			}
			product := catalog.Product{ID: id, Name: name, CategoryID: parsedCategoryID, BasePrice: price, IsActive: true, Version: 1}
			if err := catalog.InsertProduct(ctx, tx, product); err != nil {
				return catalog.Product{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "product", product.ID, "catalog.product.created", occurredAt, changeDetails{Result: snapshotProduct(product)}); err != nil {
				return catalog.Product{}, err
			}
			return product, nil
		})
}

func (service *Service) GetProduct(ctx context.Context, actorRef identity.ActorID, id string, options ReadOptions) (catalog.Product, error) {
	return read(service, ctx, actorRef, authorization.PermissionCatalogRead, func(ctx context.Context, tx *sql.Tx) (catalog.Product, error) {
		productID, err := parseCommandID(id)
		if err != nil {
			return catalog.Product{}, err
		}
		product, err := catalog.ProductByID(ctx, tx, productID)
		if err != nil {
			return catalog.Product{}, err
		}
		if !options.IncludeArchived {
			if !product.IsActive {
				return catalog.Product{}, ErrNotFound
			}
			category, err := catalog.CategoryByID(ctx, tx, product.CategoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			if !category.IsActive {
				return catalog.Product{}, ErrNotFound
			}
		}
		return product, nil
	})
}

func (service *Service) ListProducts(ctx context.Context, actorRef identity.ActorID, options ReadOptions) ([]catalog.Product, error) {
	return read(service, ctx, actorRef, authorization.PermissionCatalogRead, func(ctx context.Context, tx *sql.Tx) ([]catalog.Product, error) {
		return catalog.ListProducts(ctx, tx, options.IncludeArchived)
	})
}

func (service *Service) UpdateProduct(ctx context.Context, actorRef identity.ActorID, id string, expectedVersion int64, name, categoryID, idempotencyKey string) (catalog.Product, error) {
	canonicalName := strings.TrimSpace(name)
	request := struct {
		ID              string `json:"id"`
		ExpectedVersion int64  `json:"expected_version"`
		Name            string `json:"name"`
		CategoryID      string `json:"category_id"`
	}{ID: id, ExpectedVersion: expectedVersion, Name: canonicalName, CategoryID: categoryID}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogEdit, "product.update", idempotencyKey, request, marshalProduct, unmarshalProduct,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Product, error) {
			productID, err := parseCommandID(id)
			if err != nil {
				return catalog.Product{}, err
			}
			current, err := catalog.ProductByID(ctx, tx, productID)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := checkExpectedVersion(current.Version, current.IsActive, expectedVersion); err != nil {
				return catalog.Product{}, err
			}
			name, err := catalog.NormalizeName(name)
			if err != nil {
				return catalog.Product{}, err
			}
			parsedCategoryID, err := parseCommandID(categoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			category, err := catalog.CategoryByID(ctx, tx, parsedCategoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			if !category.IsActive && parsedCategoryID != current.CategoryID {
				return catalog.Product{}, ErrInvalidState
			}
			exists, err := catalog.ProductNameExists(ctx, tx, parsedCategoryID, name, productID)
			if err != nil {
				return catalog.Product{}, err
			}
			if exists {
				return catalog.Product{}, ErrDuplicateName
			}
			updated, err := catalog.UpdateProduct(ctx, tx, productID, expectedVersion, name, parsedCategoryID)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "product", updated.ID, "catalog.product.updated", occurredAt, changeDetails{Previous: snapshotProduct(current), Result: snapshotProduct(updated)}); err != nil {
				return catalog.Product{}, err
			}
			return updated, nil
		})
}

func (service *Service) ModifyProductPrice(ctx context.Context, actorRef identity.ActorID, id string, expectedVersion int64, price money.Money, idempotencyKey string) (catalog.Product, error) {
	request := struct {
		ID              string `json:"id"`
		ExpectedVersion int64  `json:"expected_version"`
		PriceMinor      int64  `json:"price_minor"`
		CurrencyCode    string `json:"currency_code"`
		CurrencyScale   uint8  `json:"currency_scale"`
	}{ID: id, ExpectedVersion: expectedVersion, PriceMinor: price.MinorUnits(), CurrencyCode: price.Currency().Code(), CurrencyScale: price.Currency().Scale()}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogPriceModify, "product.price.modify", idempotencyKey, request, marshalProduct, unmarshalProduct,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Product, error) {
			productID, err := parseCommandID(id)
			if err != nil {
				return catalog.Product{}, err
			}
			current, err := catalog.ProductByID(ctx, tx, productID)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := checkExpectedVersion(current.Version, current.IsActive, expectedVersion); err != nil {
				return catalog.Product{}, err
			}
			if err := service.validateConfiguredPrice(price); err != nil {
				return catalog.Product{}, err
			}
			updated, err := catalog.UpdateProductPrice(ctx, tx, productID, expectedVersion, price)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "product", updated.ID, "catalog.product.price_modified", occurredAt, changeDetails{Previous: snapshotProduct(current), Result: snapshotProduct(updated)}); err != nil {
				return catalog.Product{}, err
			}
			return updated, nil
		})
}

func (service *Service) ArchiveProduct(ctx context.Context, actorRef identity.ActorID, id string, expectedVersion int64, idempotencyKey string) (catalog.Product, error) {
	request := struct {
		ID              string `json:"id"`
		ExpectedVersion int64  `json:"expected_version"`
	}{ID: id, ExpectedVersion: expectedVersion}
	return mutate(service, ctx, actorRef, authorization.PermissionCatalogArchive, "product.archive", idempotencyKey, request, marshalProduct, unmarshalProduct,
		func(ctx context.Context, tx *sql.Tx, actorID catalog.ID, occurredAt string) (catalog.Product, error) {
			productID, err := parseCommandID(id)
			if err != nil {
				return catalog.Product{}, err
			}
			current, err := catalog.ProductByID(ctx, tx, productID)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := checkExpectedVersion(current.Version, current.IsActive, expectedVersion); err != nil {
				return catalog.Product{}, err
			}
			archived, err := catalog.ArchiveProduct(ctx, tx, productID, expectedVersion)
			if err != nil {
				return catalog.Product{}, err
			}
			if err := writeMutationRecords(ctx, tx, actorID, "product", archived.ID, "catalog.product.archived", occurredAt, changeDetails{Previous: snapshotProduct(current), Result: snapshotProduct(archived)}); err != nil {
				return catalog.Product{}, err
			}
			return archived, nil
		})
}

func read[T any](service *Service, ctx context.Context, actorRef identity.ActorID, permission authorization.Permission, query func(context.Context, *sql.Tx) (T, error)) (T, error) {
	var zero T
	if service == nil || service.store == nil || query == nil {
		return zero, ErrInvalidService
	}
	var result T
	err := service.store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := authorizedActor(ctx, tx, service.ownerReserved, actorRef, permission); err != nil {
			return err
		}
		var err error
		result, err = query(ctx, tx)
		return err
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

func mutate[T any](service *Service, ctx context.Context, actorRef identity.ActorID, permission authorization.Permission, operation, idempotencyKey string, request any, marshal func(T) ([]byte, error), unmarshal func([]byte) (T, error), apply func(context.Context, *sql.Tx, catalog.ID, string) (T, error)) (T, error) {
	var zero T
	if service == nil || service.store == nil || marshal == nil || unmarshal == nil || apply == nil || operation == "" {
		return zero, ErrInvalidService
	}
	requestBytes, err := json.Marshal(struct {
		Operation string `json:"operation"`
		Request   any    `json:"request"`
	}{Operation: operation, Request: request})
	if err != nil {
		return zero, ErrInvalidCommand
	}
	requestHash := sha256.Sum256(requestBytes)
	var result T
	err = service.store.Transaction(ctx, func(tx *sql.Tx) error {
		actorID, err := authorizedActor(ctx, tx, service.ownerReserved, actorRef, permission)
		if err != nil {
			return err
		}
		if !validIdempotencyKey(idempotencyKey) {
			return ErrInvalidCommand
		}
		scope := actorScope(actorID)
		var savedHash []byte
		var savedResponse string
		err = tx.QueryRowContext(ctx, `SELECT request_hash, response_json FROM idempotency_records WHERE scope = ? AND idempotency_key = ?`, scope, idempotencyKey).Scan(&savedHash, &savedResponse)
		if err == nil {
			if !bytes.Equal(savedHash, requestHash[:]) {
				return ErrIdempotencyConflict
			}
			result, err = unmarshal([]byte(savedResponse))
			if err != nil {
				return ErrPersistence
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return storageError(ctx)
		}
		occurredAt := time.Now().UTC().Format(time.RFC3339Nano)
		result, err = apply(ctx, tx, actorID, occurredAt)
		if err != nil {
			return err
		}
		response, err := marshal(result)
		if err != nil {
			return ErrPersistence
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES (?, ?, ?, ?, ?)`, scope, idempotencyKey, requestHash[:], string(response), occurredAt); err != nil {
			return storageError(ctx)
		}
		return nil
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

func authorizedActor(ctx context.Context, tx *sql.Tx, ownerReserved []authorization.Permission, actorRef identity.ActorID, permission authorization.Permission) (catalog.ID, error) {
	principal, policy, err := identity.Resolve(ctx, tx, actorRef, ownerReserved)
	if err != nil {
		if errors.Is(err, identity.ErrInvalidActorID) {
			return "", ErrInvalidActor
		}
		if errors.Is(err, identity.ErrActorNotFound) || errors.Is(err, identity.ErrRoleNotFound) || errors.Is(err, identity.ErrRoleDisabled) ||
			errors.Is(err, identity.ErrInvalidActorState) || errors.Is(err, identity.ErrInvalidRoleState) || errors.Is(err, identity.ErrInvalidPermissionSet) {
			return "", ErrForbidden
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", storageError(ctx)
	}
	decision := authorization.Evaluate(policy, &principal, permission)
	if !decision.Allowed {
		return "", ErrForbidden
	}
	actorID, err := catalog.ParseID(string(principal.UserID()))
	if err != nil {
		return "", ErrInvalidActor
	}
	return actorID, nil
}

// Actor scope is installation-local because idempotency records live only in
// that installation's encrypted database; the opaque actor ID prevents callers
// from selecting another principal's result.
func actorScope(actorID catalog.ID) string {
	return "catalog/v1/actor/" + actorID.String()
}

func validIdempotencyKey(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsRune(value, '\x00')
}

func checkExpectedVersion(current int64, active bool, expected int64) error {
	if expected <= 0 {
		return ErrInvalidCommand
	}
	if current != expected {
		return ErrVersionConflict
	}
	if !active {
		return ErrInvalidState
	}
	if current == math.MaxInt64 {
		return ErrVersionExhausted
	}
	return nil
}

func parseCommandID(value string) (catalog.ID, error) {
	id, err := catalog.ParseID(value)
	if err != nil {
		return "", ErrInvalidCommand
	}
	return id, nil
}

func (service *Service) validateConfiguredPrice(price money.Money) error {
	if err := catalog.ValidateBasePrice(price); err != nil {
		return ErrInvalidPrice
	}
	priceCurrency := price.Currency()
	if priceCurrency.Code() != service.currency.Code() || priceCurrency.Scale() != service.currency.Scale() {
		return ErrCurrencyMismatch
	}
	return nil
}

type changeDetails struct {
	Previous any `json:"previous"`
	Result   any `json:"result"`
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

func snapshotProduct(product catalog.Product) productSnapshot {
	currency := product.BasePrice.Currency()
	return productSnapshot{
		ID:             product.ID,
		Name:           product.Name,
		CategoryID:     product.CategoryID,
		BasePriceMinor: product.BasePrice.MinorUnits(),
		CurrencyCode:   currency.Code(),
		CurrencyScale:  currency.Scale(),
		IsActive:       product.IsActive,
		Version:        product.Version,
	}
}

func writeMutationRecords(ctx context.Context, tx *sql.Tx, actorID catalog.ID, entityType string, entityID catalog.ID, action, occurredAt string, details any) error {
	detailsJSON, err := json.Marshal(details)
	if err != nil {
		return ErrPersistence
	}
	auditID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	eventID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	var version int64
	switch result := details.(type) {
	case changeDetails:
		switch entity := result.Result.(type) {
		case catalog.Category:
			version = entity.Version
		case productSnapshot:
			version = entity.Version
		case syntheticCatalogSeedSnapshot:
			version = entity.Version
		}
	case choiceChangeDetails:
		version = result.Version
	}
	if version <= 0 {
		return ErrPersistence
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		auditID.String(), actorID.String(), action, entityType, entityID.String(), occurredAt, string(detailsJSON)); err != nil {
		return storageError(ctx)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox_events (id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		eventID.String(), action, entityType, entityID.String(), version, occurredAt, string(detailsJSON)); err != nil {
		return storageError(ctx)
	}
	return nil
}

func marshalCategory(category catalog.Category) ([]byte, error) {
	return json.Marshal(category)
}

func unmarshalCategory(data []byte) (catalog.Category, error) {
	var category catalog.Category
	if err := json.Unmarshal(data, &category); err != nil {
		return catalog.Category{}, ErrPersistence
	}
	name, err := catalog.NormalizeName(category.Name)
	if err != nil || name != category.Name || !category.ID.Valid() || category.Version <= 0 {
		return catalog.Category{}, ErrPersistence
	}
	return category, nil
}

func marshalProduct(product catalog.Product) ([]byte, error) {
	return json.Marshal(snapshotProduct(product))
}

func unmarshalProduct(data []byte) (catalog.Product, error) {
	var snapshot productSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return catalog.Product{}, ErrPersistence
	}
	name, err := catalog.NormalizeName(snapshot.Name)
	if err != nil || name != snapshot.Name || !snapshot.ID.Valid() || !snapshot.CategoryID.Valid() || snapshot.Version <= 0 {
		return catalog.Product{}, ErrPersistence
	}
	currency, err := money.NewCurrency(snapshot.CurrencyCode, snapshot.CurrencyScale)
	if err != nil {
		return catalog.Product{}, ErrPersistence
	}
	price, err := money.New(snapshot.BasePriceMinor, currency)
	if err != nil || catalog.ValidateBasePrice(price) != nil {
		return catalog.Product{}, ErrPersistence
	}
	return catalog.Product{
		ID:         snapshot.ID,
		Name:       snapshot.Name,
		CategoryID: snapshot.CategoryID,
		BasePrice:  price,
		IsActive:   snapshot.IsActive,
		Version:    snapshot.Version,
	}, nil
}

func storageError(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrPersistence
}
