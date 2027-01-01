package catalogservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
)

type SessionCatalog struct {
	Categories   []catalog.Category
	Products     []catalog.Product
	ChoiceGroups []ChoiceGroup
	Permissions  []authorization.Permission
}

type ChoiceOptionInput struct {
	Name            string `json:"name"`
	PriceDeltaMinor int64  `json:"price_delta_minor,string"`
	Default         bool   `json:"default"`
}

type ChoiceGroupInput struct {
	Name          string              `json:"name"`
	MinSelections int                 `json:"min_selections"`
	MaxSelections int                 `json:"max_selections"`
	Options       []ChoiceOptionInput `json:"options"`
}

type ChoiceOption struct {
	ID              catalog.ID `json:"id"`
	GroupID         catalog.ID `json:"group_id"`
	Name            string     `json:"name"`
	PriceDeltaMinor int64      `json:"price_delta_minor,string"`
	IsActive        bool       `json:"active"`
	IsDefault       bool       `json:"default"`
	Version         int64      `json:"version"`
}

type ChoiceGroup struct {
	ID            catalog.ID     `json:"id"`
	ProductID     catalog.ID     `json:"product_id"`
	Name          string         `json:"name"`
	MinSelections int            `json:"min_selections"`
	MaxSelections int            `json:"max_selections"`
	IsActive      bool           `json:"active"`
	Version       int64          `json:"version"`
	Options       []ChoiceOption `json:"options"`
}

type choiceChangeDetails struct {
	Previous any   `json:"previous,omitempty"`
	Result   any   `json:"result"`
	Version  int64 `json:"aggregate_version"`
}

type SessionCommand struct {
	Operation       string
	Key             string
	ID              string
	ExpectedVersion int64
	Name            string
	CategoryID      string
	PriceMinor      int64
	CurrencyCode    string
	CurrencyScale   uint8
	ChoiceGroups    []ChoiceGroupInput `json:",omitempty"`
	// PriceOmitted records missing/null/empty HTTP price input. Deliberate
	// typed zero remains valid. The historic fingerprint used the normalized
	// integer amount, so do not change persisted key compatibility.
	PriceOmitted bool `json:"-"`
}

// ReconciliationState describes only what the authoritative idempotency
// record proves. An inconclusive result may mean no record exists yet, a
// request is still in flight, or the supplied operation/key/fingerprint does
// not match. It never authorizes retry with another key.
type ReconciliationState uint8

const (
	ReconciliationInconclusive ReconciliationState = iota
	ReconciliationConfirmed
)

// ReconciliationResult is read-only evidence for the exact command supplied
// by the currently authenticated actor. Result is present only when the
// persisted request fingerprint matches exactly.
type ReconciliationResult struct {
	State  ReconciliationState
	Result json.RawMessage
}

// Mutate authorizes the live session and current permission before consulting
// actor-scoped idempotency, then commits the domain change and records together
// in the lease-owned transaction.
func (reader *SessionReader) Mutate(ctx context.Context, token authentication.SessionToken, command SessionCommand) (json.RawMessage, error) {
	if reader == nil || reader.lease == nil || reader.sessions == nil || ctx == nil {
		return nil, ErrInvalidService
	}
	if command.Operation == "" || !validIdempotencyKey(command.Key) {
		return nil, ErrInvalidCommand
	}
	hashes, err := sessionCommandHashes(command)
	if err != nil {
		return nil, ErrInvalidCommand
	}
	hash := hashes[0]
	var result json.RawMessage
	err = reader.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := reader.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, reader.lease, nil)
		if err != nil {
			return err
		}
		permissions, ok := sessionCommandPermissions(command.Operation)
		if !ok {
			return ErrInvalidCommand
		}
		for _, permission := range permissions {
			if decision := authorization.Evaluate(policy, &principal, permission); !decision.Allowed {
				return fmt.Errorf("%w: operation=%s permission=%s reason=%s", ErrForbidden, command.Operation, permission, decision.Reason)
			}
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrInvalidActor
		}
		scope := actorScope(actor)
		var previous []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash, response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, scope, command.Key).Scan(&previous, &saved)
		if err == nil {
			matched := false
			for _, candidate := range hashes {
				matched = matched || bytes.Equal(previous, candidate[:])
			}
			if !matched {
				return ErrIdempotencyConflict
			}
			result = json.RawMessage(saved)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return storageError(ctx)
		}
		// A new price-bearing command must use the same configured currency as
		// account creation. This follows the actor-scoped replay check: an exact
		// historical committed response remains readable, not a second write.
		if command.Operation == "product.create" || command.Operation == "product.price.modify" {
			if command.PriceOmitted {
				return ErrMissingPrice
			}
			if command.CurrencyCode != reader.currency.Code() || command.CurrencyScale != reader.currency.Scale() {
				return ErrCurrencyMismatch
			}
		}
		occurred := time.Now().UTC().Format(time.RFC3339Nano)
		result, err = applySessionCommand(ctx, tx, actor, command, occurred)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO idempotency_records(scope,idempotency_key,request_hash,response_json,created_at) VALUES(?,?,?,?,?)`, scope, command.Key, hash[:], string(result), occurred); err != nil {
			return storageError(ctx)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Reconcile validates the current session, actor, installation and operation
// permission before reading the existing idempotency record for this exact
// command. It does not invoke a mutation or write domain, audit, outbox, or
// idempotency state. Absence and a mismatched fingerprint intentionally have
// the same inconclusive response so a guessed key cannot reveal record
// existence. An inconclusive result is not evidence that an in-flight command
// did not commit and must never trigger a retry under a new key.
func (reader *SessionReader) Reconcile(ctx context.Context, token authentication.SessionToken, command SessionCommand) (ReconciliationResult, error) {
	if reader == nil || reader.lease == nil || reader.sessions == nil || ctx == nil {
		return ReconciliationResult{}, ErrInvalidService
	}
	if command.Operation == "" || !validIdempotencyKey(command.Key) {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	hashes, err := sessionCommandHashes(command)
	if err != nil {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	result := ReconciliationResult{State: ReconciliationInconclusive}
	err = reader.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := reader.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, reader.lease, nil)
		if err != nil {
			return err
		}
		permissions, ok := sessionCommandPermissions(command.Operation)
		if !ok {
			return ErrInvalidCommand
		}
		for _, permission := range permissions {
			if !authorization.Evaluate(policy, &principal, permission).Allowed {
				return ErrForbidden
			}
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrInvalidActor
		}
		var savedHash []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash, response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, actorScope(actor), command.Key).Scan(&savedHash, &saved)
		matched := false
		for _, candidate := range hashes {
			matched = matched || bytes.Equal(savedHash, candidate[:])
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !matched) {
			return nil
		}
		if err != nil {
			return storageError(ctx)
		}
		if !json.Valid([]byte(saved)) {
			return ErrPersistence
		}
		result = ReconciliationResult{State: ReconciliationConfirmed, Result: json.RawMessage(append([]byte(nil), saved...))}
		return nil
	})
	if err != nil {
		return ReconciliationResult{}, err
	}
	return result, nil
}

// sessionCommandHashes preserves exact historical request shapes. The first
// hash is the current canonical form; the second is the first-v8 form, whose
// final ChoiceGroups field serialized nil as null and an empty slice as [].
// All choice data remains in the candidate hash, so compatibility cannot
// collapse distinct selections.
func sessionCommandHashes(command SessionCommand) ([][32]byte, error) {
	current, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}
	previousV8, err := json.Marshal(struct {
		Operation       string
		Key             string
		ID              string
		ExpectedVersion int64
		Name            string
		CategoryID      string
		PriceMinor      int64
		CurrencyCode    string
		CurrencyScale   uint8
		ChoiceGroups    []ChoiceGroupInput
	}{command.Operation, command.Key, command.ID, command.ExpectedVersion, command.Name, command.CategoryID, command.PriceMinor, command.CurrencyCode, command.CurrencyScale, command.ChoiceGroups})
	if err != nil {
		return nil, err
	}
	return [][32]byte{sha256.Sum256(current), sha256.Sum256(previousV8)}, nil
}

func sessionCommandPermissions(operation string) ([]authorization.Permission, bool) {
	switch operation {
	case "category.create", "product.create":
		return []authorization.Permission{authorization.PermissionCatalogCreate}, true
	case "category.update", "product.update":
		return []authorization.Permission{authorization.PermissionCatalogEdit}, true
	case "product.choices.replace":
		// Every replacement can change the effective unit price, including
		// removing a group/default or changing its bounds. Require both gates
		// for every replacement before checking replay or reconciliation.
		return []authorization.Permission{authorization.PermissionCatalogEdit, authorization.PermissionCatalogPriceModify}, true
	case "product.price.modify":
		return []authorization.Permission{authorization.PermissionCatalogPriceModify}, true
	case "category.archive", "product.archive":
		return []authorization.Permission{authorization.PermissionCatalogArchive}, true
	default:
		return nil, false
	}
}

func applySessionCommand(ctx context.Context, tx *sql.Tx, actor catalog.ID, c SessionCommand, at string) (json.RawMessage, error) {
	var value any
	var err error
	switch c.Operation {
	case "category.create":
		name, e := catalog.NormalizeName(c.Name)
		if e != nil {
			return nil, e
		}
		found, e := catalog.CategoryNameExists(ctx, tx, name, "")
		if e != nil {
			return nil, e
		}
		if found {
			return nil, ErrDuplicateName
		}
		id, e := catalog.NewID()
		if e != nil {
			return nil, ErrIdentifierGeneration
		}
		item := catalog.Category{ID: id, Name: name, IsActive: true, Version: 1}
		e = catalog.InsertCategory(ctx, tx, item)
		if e != nil {
			return nil, e
		}
		err = writeMutationRecords(ctx, tx, actor, "category", id, "catalog.category.created", at, changeDetails{Result: item})
		value = sessionCategoryResult(item)
	case "category.update", "category.archive":
		id, e := parseCommandID(c.ID)
		if e != nil {
			return nil, e
		}
		current, e := catalog.CategoryByID(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if e = checkExpectedVersion(current.Version, current.IsActive, c.ExpectedVersion); e != nil {
			return nil, e
		}
		item := current
		if c.Operation == "category.update" {
			name, e := catalog.NormalizeName(c.Name)
			if e != nil {
				return nil, e
			}
			exists, e := catalog.CategoryNameExists(ctx, tx, name, id)
			if e != nil {
				return nil, e
			}
			if exists {
				return nil, ErrDuplicateName
			}
			item, e = catalog.UpdateCategory(ctx, tx, id, c.ExpectedVersion, name)
		} else {
			item, e = catalog.ArchiveCategory(ctx, tx, id, c.ExpectedVersion)
		}
		if e != nil {
			return nil, e
		}
		action := "catalog.category.updated"
		if c.Operation == "category.archive" {
			action = "catalog.category.archived"
		}
		err = writeMutationRecords(ctx, tx, actor, "category", id, action, at, changeDetails{Previous: current, Result: item})
		value = sessionCategoryResult(item)
	case "product.create":
		name, e := catalog.NormalizeName(c.Name)
		if e != nil {
			return nil, e
		}
		id, e := parseCommandID(c.CategoryID)
		if e != nil {
			return nil, e
		}
		currency, e := money.NewCurrency(c.CurrencyCode, c.CurrencyScale)
		if e != nil {
			return nil, ErrInvalidPrice
		}
		price, e := money.New(c.PriceMinor, currency)
		if e != nil || catalog.ValidateBasePrice(price) != nil {
			return nil, ErrInvalidPrice
		}
		category, e := catalog.CategoryByID(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if !category.IsActive {
			return nil, ErrInvalidState
		}
		exists, e := catalog.ProductNameExists(ctx, tx, id, name, "")
		if e != nil {
			return nil, e
		}
		if exists {
			return nil, ErrDuplicateName
		}
		productID, e := catalog.NewID()
		if e != nil {
			return nil, ErrIdentifierGeneration
		}
		item := catalog.Product{ID: productID, Name: name, CategoryID: id, BasePrice: price, IsActive: true, Version: 1}
		e = catalog.InsertProduct(ctx, tx, item)
		if e != nil {
			return nil, e
		}
		err = writeMutationRecords(ctx, tx, actor, "product", item.ID, "catalog.product.created", at, changeDetails{Result: snapshotProduct(item)})
		value = sessionProductResult(item)
	case "product.choices.replace":
		id, e := parseCommandID(c.ID)
		if e != nil {
			return nil, e
		}
		current, e := catalog.ProductByID(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if e = checkExpectedVersion(current.Version, current.IsActive, c.ExpectedVersion); e != nil {
			return nil, e
		}
		previous, e := readChoiceGroups(ctx, tx, id, true)
		if e != nil {
			return nil, e
		}
		groups, e := normalizeChoiceInputs(c.ChoiceGroups, id)
		if e != nil {
			return nil, e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE product_choice_options SET is_active=0,version=version+1 WHERE group_id IN (SELECT id FROM product_choice_groups WHERE product_id=? AND is_active=1)`, id); e != nil {
			return nil, storageError(ctx)
		}
		if _, e = tx.ExecContext(ctx, `UPDATE product_choice_groups SET is_active=0,version=version+1 WHERE product_id=? AND is_active=1`, id); e != nil {
			return nil, storageError(ctx)
		}
		changed, e := tx.ExecContext(ctx, `UPDATE products SET version=version+1 WHERE id=? AND is_active=1 AND version=?`, id, c.ExpectedVersion)
		if e != nil {
			return nil, storageError(ctx)
		}
		rows, e := changed.RowsAffected()
		if e != nil || rows != 1 {
			return nil, ErrVersionConflict
		}
		for _, group := range groups {
			if _, e = tx.ExecContext(ctx, `INSERT INTO product_choice_groups(id,product_id,name,min_selections,max_selections,is_active,version) VALUES(?,?,?,?,?,1,1)`, group.ID, id, group.Name, group.MinSelections, group.MaxSelections); e != nil {
				return nil, ErrInvalidCommand
			}
			for _, option := range group.Options {
				if _, e = tx.ExecContext(ctx, `INSERT INTO product_choice_options(id,group_id,name,price_delta_minor,is_active,is_default,version) VALUES(?,?,?,?,1,?,1)`, option.ID, group.ID, option.Name, option.PriceDeltaMinor, boolInt(option.IsDefault)); e != nil {
					return nil, ErrInvalidCommand
				}
			}
		}
		updated, e := catalog.ProductByID(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if e = writeMutationRecords(ctx, tx, actor, "product", id, "catalog.product.choices_replaced", at, choiceChangeDetails{Previous: map[string]any{"product": snapshotProduct(current), "choices": previous}, Result: map[string]any{"product": snapshotProduct(updated), "choices": groups}, Version: updated.Version}); e != nil {
			return nil, e
		}
		value = map[string]any{"product": sessionProductResult(updated), "choice_groups": groups}
	case "product.update", "product.archive", "product.price.modify":
		id, e := parseCommandID(c.ID)
		if e != nil {
			return nil, e
		}
		current, e := catalog.ProductByID(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if e = checkExpectedVersion(current.Version, current.IsActive, c.ExpectedVersion); e != nil {
			return nil, e
		}
		item := current
		action := "catalog.product.updated"
		if c.Operation == "product.update" {
			name, e := catalog.NormalizeName(c.Name)
			if e != nil {
				return nil, e
			}
			categoryID, e := parseCommandID(c.CategoryID)
			if e != nil {
				return nil, e
			}
			category, e := catalog.CategoryByID(ctx, tx, categoryID)
			if e != nil {
				return nil, e
			}
			if !category.IsActive && categoryID != current.CategoryID {
				return nil, ErrInvalidState
			}
			exists, e := catalog.ProductNameExists(ctx, tx, categoryID, name, id)
			if e != nil {
				return nil, e
			}
			if exists {
				return nil, ErrDuplicateName
			}
			item, e = catalog.UpdateProduct(ctx, tx, id, c.ExpectedVersion, name, categoryID)
		} else if c.Operation == "product.price.modify" {
			unit := current.BasePrice.Currency()
			if c.CurrencyCode != unit.Code() || c.CurrencyScale != unit.Scale() {
				return nil, ErrCurrencyMismatch
			}
			if c.Name != "" || c.CategoryID != "" {
				return nil, ErrInvalidCommand
			}
			price, err := money.New(c.PriceMinor, unit)
			if err != nil || catalog.ValidateBasePrice(price) != nil {
				return nil, ErrInvalidPrice
			}
			action = "catalog.product.price_modified"
			item, e = catalog.UpdateProductPrice(ctx, tx, id, c.ExpectedVersion, price)
		} else {
			action = "catalog.product.archived"
			item, e = catalog.ArchiveProduct(ctx, tx, id, c.ExpectedVersion)
		}
		if e != nil {
			return nil, e
		}
		err = writeMutationRecords(ctx, tx, actor, "product", id, action, at, changeDetails{Previous: snapshotProduct(current), Result: snapshotProduct(item)})
		value = sessionProductResult(item)
	}
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, ErrPersistence
	}
	return encoded, nil
}

func sessionCategoryResult(c catalog.Category) map[string]any {
	return map[string]any{"id": c.ID.String(), "name": c.Name, "active": c.IsActive, "version": strconv.FormatInt(c.Version, 10)}
}

func sessionProductResult(p catalog.Product) map[string]any {
	price, _ := formatServiceMoney(p.BasePrice)
	return map[string]any{"id": p.ID.String(), "name": p.Name, "category_id": p.CategoryID.String(), "price": price, "currency": p.BasePrice.Currency().Code(), "active": p.IsActive, "version": strconv.FormatInt(p.Version, 10)}
}

func formatServiceMoney(value money.Money) (string, error) {
	if !value.Valid() {
		return "", ErrInvalidPrice
	}
	digits := strconv.FormatInt(value.MinorUnits(), 10)
	scale := int(value.Currency().Scale())
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale+1-len(digits)) + digits
		}
		at := len(digits) - scale
		digits = digits[:at] + "." + digits[at:]
	}
	return digits, nil
}

// SessionReader owns one lease transaction for session validation, current
// permission resolution, and the authorized catalog read.
type SessionReader struct {
	lease    *keycustody.StoreLease
	sessions *authentication.Service
	currency money.Currency
}

func NewSessionReader(lease *keycustody.StoreLease, sessions *authentication.Service, currency money.Currency) (*SessionReader, error) {
	if lease == nil || sessions == nil {
		return nil, ErrInvalidService
	}
	validated, err := money.NewCurrency(currency.Code(), currency.Scale())
	if err != nil {
		return nil, ErrInvalidCurrency
	}
	return &SessionReader{lease: lease, sessions: sessions, currency: validated}, nil
}

func (reader *SessionReader) Read(ctx context.Context, token authentication.SessionToken) (SessionCatalog, error) {
	return reader.ReadWithArchived(ctx, token, false)
}

func (reader *SessionReader) ReadWithArchived(ctx context.Context, token authentication.SessionToken, includeArchived bool) (SessionCatalog, error) {
	return reader.read(ctx, token, includeArchived, false, false)
}

// Inspect returns only current permissions unless a passive catalog restore is requested.
func (reader *SessionReader) Inspect(ctx context.Context, token authentication.SessionToken, restore, includeArchived bool) (SessionCatalog, error) {
	return reader.read(ctx, token, includeArchived, true, !restore)
}

func (reader *SessionReader) read(ctx context.Context, token authentication.SessionToken, includeArchived, passive, permissionsOnly bool) (SessionCatalog, error) {
	if reader == nil || reader.lease == nil || reader.sessions == nil || ctx == nil {
		return SessionCatalog{}, ErrInvalidService
	}
	var result SessionCatalog
	err := reader.lease.Transaction(ctx, func(tx *sql.Tx) error {
		validate := reader.sessions.Validate
		if passive {
			validate = reader.sessions.Inspect
		}
		authenticated, err := validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, reader.lease, nil)
		if err != nil {
			return err
		}
		permissions := make([]authorization.Permission, 0)
		for _, permission := range []authorization.Permission{
			authorization.PermissionCatalogRead,
			authorization.PermissionCatalogCreate,
			authorization.PermissionCatalogEdit,
			authorization.PermissionCatalogPriceModify,
			authorization.PermissionCatalogArchive,
			authorization.PermissionOrdersRead,
			authorization.PermissionOrdersDraftEdit,
			authorization.PermissionOrdersTableAssign,
			authorization.PermissionOrdersTableManage,
			authorization.PermissionOrdersConfirmedLineMove,
			authorization.PermissionOrdersPreparationRead,
			authorization.PermissionOrdersPreparationWork,
		} {
			if authorization.Evaluate(policy, &principal, permission).Allowed {
				permissions = append(permissions, permission)
			}
		}
		if permissionsOnly {
			result.Permissions = permissions
			return nil
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionCatalogRead).Allowed {
			return ErrForbidden
		}
		categories, err := catalog.ListCategories(ctx, tx, includeArchived)
		if err != nil {
			return err
		}
		products, err := catalog.ListProducts(ctx, tx, includeArchived)
		if err != nil {
			return err
		}
		choices, err := readChoiceGroups(ctx, tx, "", false)
		if err != nil {
			return err
		}
		result = SessionCatalog{Categories: categories, Products: products, ChoiceGroups: choices, Permissions: permissions}
		return nil
	})
	if err != nil {
		return SessionCatalog{}, err
	}
	return result, nil
}
