// Package orderservice implements the synthetic, draft-only Phase 2 account
// boundary. HTTPS wiring is restricted to the synthetic app; no kitchen or
// payment effects are exposed.
package orderservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"math/big"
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

var (
	ErrInvalidService       = errors.New("orders service is invalid")
	ErrInvalidCommand       = errors.New("order command is invalid")
	ErrForbidden            = errors.New("order operation is not authorized")
	ErrNotFound             = errors.New("order record was not found")
	ErrVersionConflict      = errors.New("order version conflicts with current state")
	ErrVersionExhausted     = errors.New("order version cannot be incremented")
	ErrInvalidQuantity      = errors.New("order quantity must be a positive integer")
	ErrAmountOverflow       = errors.New("order amount exceeds the supported integer range")
	ErrCurrencyMismatch     = errors.New("order product currency does not match account currency")
	ErrIdempotencyConflict  = errors.New("order idempotency key was used for a different command")
	ErrAlreadyConfirmed     = errors.New("account is already confirmed")
	ErrAccountJoined        = errors.New("account was joined into another account")
	ErrInsufficientStock    = errors.New("tracked product has insufficient available stock")
	ErrInventoryReserved    = errors.New("tracked inventory cannot be disabled while units are reserved")
	ErrChoiceRequired       = errors.New("a required product choice is missing")
	ErrInvalidChoice        = errors.New("product choice is invalid for the active variant rules")
	ErrIdentifierGeneration = errors.New("order identifier generation failed")
	ErrPersistence          = errors.New("order persistence failed")
)

const accountScopePrefix = "orders/v1/actor/"

// Service binds current session validation, server-resolved identity and one
// lease-owned transaction to an explicit currency configuration.
type Service struct {
	lease    *keycustody.StoreLease
	sessions *authentication.Service
	currency money.Currency
}

type Account struct {
	ID            catalog.ID  `json:"id"`
	Status        string      `json:"status"`
	Version       int64       `json:"version"`
	CurrencyCode  string      `json:"currency_code"`
	CurrencyScale uint8       `json:"currency_scale"`
	Modality      string      `json:"modality"`
	TableID       *catalog.ID `json:"table_id,omitempty"`
	OpenedBy      catalog.ID  `json:"opened_by"`
	OpenedAt      string      `json:"opened_at"`
}

// Account modalities are explicit operational intent. A table assignment is
// deliberately separate and never infers or changes this value.
const (
	ModalityUnassigned = "unassigned"
	ModalityDineIn     = "dine_in"
	ModalityTakeaway   = "takeaway"
	ModalityCounter    = "counter"
	ModalityDelivery   = "delivery"
	ModalityPreorder   = "preorder"
)

type SetAccountModalityCommand struct {
	Key                    string
	AccountID              string
	ExpectedAccountVersion int64
	Modality               string
}

type DraftLine struct {
	ID             catalog.ID              `json:"id"`
	AccountID      catalog.ID              `json:"account_id"`
	ProductID      catalog.ID              `json:"product_id"`
	ProductVersion int64                   `json:"product_version"`
	ProductName    string                  `json:"product_name"`
	Quantity       int64                   `json:"quantity"`
	UnitPriceMinor int64                   `json:"unit_price_minor,string"`
	CurrencyCode   string                  `json:"currency_code"`
	CurrencyScale  uint8                   `json:"currency_scale"`
	LineTotalMinor int64                   `json:"line_total_minor,string"`
	AppliedOptions []AppliedOptionSnapshot `json:"applied_options"`
	Version        int64                   `json:"version"`
	CreatedBy      catalog.ID              `json:"created_by"`
	UpdatedBy      catalog.ID              `json:"updated_by"`
	CreatedAt      string                  `json:"created_at"`
	UpdatedAt      string                  `json:"updated_at"`
}

type AppliedOptionSnapshot struct {
	GroupID         catalog.ID `json:"group_id"`
	GroupName       string     `json:"group_name"`
	OptionID        catalog.ID `json:"option_id"`
	OptionName      string     `json:"option_name"`
	PriceDeltaMinor int64      `json:"price_delta_minor,string"`
}

type MutationResult struct {
	TransferID       catalog.ID                `json:"transfer_id,omitempty"`
	AccountID        catalog.ID                `json:"account_id"`
	AccountVersion   int64                     `json:"account_version"`
	TotalMinor       int64                     `json:"total_minor,string"`
	CurrencyCode     string                    `json:"currency_code"`
	CurrencyScale    uint8                     `json:"currency_scale"`
	Line             *DraftLine                `json:"line,omitempty"`
	Account          *Account                  `json:"account,omitempty"`
	Inventory        *InventorySnapshot        `json:"inventory,omitempty"`
	Table            *DiningTable              `json:"table,omitempty"`
	RelatedAccounts  []Account                 `json:"related_accounts,omitempty"`
	MovedLineIDs     []catalog.ID              `json:"moved_line_ids,omitempty"`
	MovedLines       []DraftLine               `json:"moved_lines,omitempty"`
	PreparationRound *PreparationRoundSnapshot `json:"preparation_round,omitempty"`
	PreparationTask  *PreparationTask          `json:"preparation_task,omitempty"`
}

// PreparationRoundSnapshot is the immutable confirmation and explicit routing
// snapshot. Task state itself is mutable and retained in versioned task rows.
type PreparationRoundSnapshot struct {
	RoundID             catalog.ID        `json:"round_id"`
	AccountID           catalog.ID        `json:"account_id"`
	ConfirmationVersion int64             `json:"confirmation_version"`
	RoundNumber         int64             `json:"round_number"`
	Modality            string            `json:"modality"`
	TableID             *catalog.ID       `json:"table_id,omitempty"`
	Lines               []DraftLine       `json:"lines"`
	Tasks               []PreparationTask `json:"tasks,omitempty"`
}

// PreparationTask is an explicitly routed, versioned task over immutable
// confirmed-line snapshots. Delivery and inventory state are separate.
type PreparationTask struct {
	ID            catalog.ID `json:"id"`
	AccountID     catalog.ID `json:"account_id"`
	RoundID       catalog.ID `json:"round_id"`
	LineID        catalog.ID `json:"line_id"`
	StationID     catalog.ID `json:"station_id"`
	StationCode   string     `json:"station_code"`
	StepCode      string     `json:"step_code"`
	WorkMode      string     `json:"work_mode"`
	State         string     `json:"state"`
	Version       int64      `json:"version"`
	CurrencyCode  string     `json:"currency_code"`
	CurrencyScale uint8      `json:"currency_scale"`
	CreatedBy     catalog.ID `json:"created_by"`
	UpdatedBy     catalog.ID `json:"updated_by"`
	CreatedAt     string     `json:"created_at"`
	UpdatedAt     string     `json:"updated_at"`
}

type transferAccountState struct {
	Account Account     `json:"account"`
	Total   int64       `json:"total_minor,string"`
	Lines   []DraftLine `json:"lines"`
}

type transferEventPrevious struct {
	TransferID       catalog.ID           `json:"transfer_id"`
	Source           transferAccountState `json:"source"`
	Destination      transferAccountState `json:"destination"`
	SourceAfter      transferAccountState `json:"source_after"`
	DestinationAfter transferAccountState `json:"destination_after"`
	MovedLines       []DraftLine          `json:"moved_lines"`
	MovedLinesAfter  []DraftLine          `json:"moved_lines_after"`
}

type SplitAccountCommand struct {
	Key, SourceAccountID  string
	ExpectedSourceVersion int64
	LineIDs               []string
}

type JoinAccountsCommand struct {
	Key, SourceAccountID, DestinationAccountID        string
	ExpectedSourceVersion, ExpectedDestinationVersion int64
}

type ConfirmedLineMove struct {
	LineID              string
	ExpectedLineVersion int64
}

type MoveConfirmedLinesCommand struct {
	Key, SourceAccountID, DestinationAccountID        string
	ExpectedSourceVersion, ExpectedDestinationVersion int64
	Lines                                             []ConfirmedLineMove
}

// DiningTable is an independently versioned service table. Occupancy is a
// derived count of open accounts, never a source for account modality.
type DiningTable struct {
	ID           catalog.ID `json:"id"`
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	Version      int64      `json:"version"`
	OpenAccounts int        `json:"open_accounts"`
	CreatedBy    catalog.ID `json:"created_by"`
	CreatedAt    string     `json:"created_at"`
	UpdatedAt    string     `json:"updated_at"`
}

type CreateTableCommand struct{ Key, Name string }
type UpdateTableCommand struct {
	Key, TableID, Name string
	ExpectedVersion    int64
}
type ArchiveTableCommand struct {
	Key, TableID    string
	ExpectedVersion int64
}
type AssignAccountTableCommand struct {
	Key, AccountID, TableID string
	ExpectedAccountVersion  int64
}

type InventorySnapshot struct {
	Tracked       bool  `json:"tracked"`
	OnHandUnits   int64 `json:"on_hand_units,string"`
	ReservedUnits int64 `json:"reserved_units,string"`
	Version       int64 `json:"version"`
}

// AccountView is a permission-checked snapshot for internal callers. All
// monetary fields remain integer minor units under the account's explicit
// currency/scale.
type AccountView struct {
	Account    Account     `json:"account"`
	Lines      []DraftLine `json:"draft_lines"`
	TotalMinor int64       `json:"total_minor,string"`
	Confirmed  bool        `json:"confirmed"`
}

type AddDraftLineCommand struct {
	Key                    string
	AccountID              string
	ExpectedAccountVersion int64
	ProductID              string
	ExpectedProductVersion int64
	Quantity               int64
	Selections             []ChoiceSelection
}

type ChoiceSelection struct {
	GroupID   string
	OptionIDs []string
}

type UpdateDraftLineCommand struct {
	Key                    string
	AccountID              string
	ExpectedAccountVersion int64
	LineID                 string
	ExpectedLineVersion    int64
	Quantity               int64
}

func New(lease *keycustody.StoreLease, sessions *authentication.Service, currency money.Currency) (*Service, error) {
	if lease == nil || sessions == nil {
		return nil, ErrInvalidService
	}
	validated, err := money.NewCurrency(currency.Code(), currency.Scale())
	if err != nil {
		return nil, ErrInvalidService
	}
	return &Service{lease: lease, sessions: sessions, currency: validated}, nil
}

func (service *Service) ReadAccount(ctx context.Context, token authentication.SessionToken, rawAccountID string) (AccountView, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return AccountView{}, ErrInvalidService
	}
	accountID, err := parseID(rawAccountID)
	if err != nil {
		return AccountView{}, err
	}
	var view AccountView
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionOrdersRead).Allowed {
			return ErrForbidden
		}
		account, err := readAccount(ctx, tx, accountID)
		if err != nil {
			return err
		}
		lines, err := listDraftLines(ctx, tx, accountID)
		if err != nil {
			return err
		}
		var total int64
		for _, line := range lines {
			total, err = add(total, line.LineTotalMinor)
			if err != nil {
				return err
			}
		}
		var confirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM order_confirmations WHERE account_id=?)`, accountID).Scan(&confirmed); err != nil {
			return persistenceError(ctx)
		}
		view = AccountView{Account: account, Lines: lines, TotalMinor: total, Confirmed: confirmed}
		return nil
	})
	if err != nil {
		return AccountView{}, err
	}
	return view, nil
}

func (service *Service) OpenAccount(ctx context.Context, token authentication.SessionToken, key string) (Account, error) {
	if !validKey(key) {
		return Account{}, ErrInvalidCommand
	}
	request := struct {
		Key string `json:"key"`
	}{key}
	result, err := service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "account.open", key, request,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			id, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			account := Account{ID: id, Status: "open", Version: 1, CurrencyCode: service.currency.Code(), CurrencyScale: service.currency.Scale(), Modality: ModalityUnassigned, OpenedBy: actor, OpenedAt: at}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_accounts(id,status,version,currency_code,currency_scale,opened_by,opened_at) VALUES(?,?,?,?,?,?,?)`, id, account.Status, account.Version, account.CurrencyCode, account.CurrencyScale, actor, at); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			result := MutationResult{AccountID: id, AccountVersion: 1, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale, Account: &account}
			if err := writeRecords(ctx, tx, actor, id, "account", id, "orders.account.opened", 1, at, nil, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
	if err != nil {
		return Account{}, err
	}
	if result.Account == nil {
		return Account{}, ErrPersistence
	}
	return *result.Account, nil
}

// SetAccountModality records an explicit modality choice on an open account.
// It is independent of table assignment and uses account concurrency and the
// existing idempotency/audit/outbox transaction.
func (service *Service) SetAccountModality(ctx context.Context, token authentication.SessionToken, command SetAccountModalityCommand) (MutationResult, error) {
	accountID, err := parseID(command.AccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedAccountVersion <= 0 || !validAccountModality(command.Modality) || command.Modality == ModalityUnassigned {
		return MutationResult{}, ErrInvalidCommand
	}
	intent := struct {
		Key             string     `json:"key"`
		AccountID       catalog.ID `json:"account_id"`
		ExpectedVersion int64      `json:"expected_version"`
		Modality        string     `json:"modality"`
	}{command.Key, accountID, command.ExpectedAccountVersion, command.Modality}
	return service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "account.modality.set", command.Key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			account, err := readOpenAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
			if err != nil {
				return MutationResult{}, err
			}
			previous := account.Modality
			total, err := accountTotal(ctx, tx, accountID)
			if err != nil {
				return MutationResult{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET modality_code=?,version=version+1 WHERE id=? AND status='open' AND version=?`, command.Modality, accountID, command.ExpectedAccountVersion); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			account.Modality = command.Modality
			account.Version++
			result := MutationResult{AccountID: accountID, AccountVersion: account.Version, TotalMinor: total, Account: &account, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale}
			if err := writeRecords(ctx, tx, actor, accountID, "account", accountID, "orders.account.modality_set", account.Version, at, previous, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

func validAccountModality(value string) bool {
	switch value {
	case ModalityUnassigned, ModalityDineIn, ModalityTakeaway, ModalityCounter, ModalityDelivery, ModalityPreorder:
		return true
	default:
		return false
	}
}

// SplitDraftLines moves selected, unconfirmed draft lines to a new account.
// Existing line IDs and immutable price/choice snapshots are retained. The
// operation is deliberately limited to unassigned-table accounts until table
// occupancy can be changed as part of a dedicated lifecycle contract.
func (service *Service) SplitDraftLines(ctx context.Context, token authentication.SessionToken, command SplitAccountCommand) (MutationResult, error) {
	sourceID, err := parseID(command.SourceAccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedSourceVersion <= 0 || len(command.LineIDs) == 0 || len(command.LineIDs) > 100 {
		return MutationResult{}, ErrInvalidCommand
	}
	lineIDs := make([]catalog.ID, 0, len(command.LineIDs))
	seen := make(map[catalog.ID]struct{}, len(command.LineIDs))
	for _, raw := range command.LineIDs {
		id, parseErr := parseID(raw)
		if parseErr != nil {
			return MutationResult{}, ErrInvalidCommand
		}
		if _, ok := seen[id]; ok {
			return MutationResult{}, ErrInvalidCommand
		}
		seen[id] = struct{}{}
		lineIDs = append(lineIDs, id)
	}
	intent := struct {
		Key     string       `json:"key"`
		Source  catalog.ID   `json:"source_account_id"`
		Version int64        `json:"expected_source_version"`
		Lines   []catalog.ID `json:"line_ids"`
	}{command.Key, sourceID, command.ExpectedSourceVersion, lineIDs}
	return service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "account.draft.split", command.Key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			source, err := readOpenAccount(ctx, tx, sourceID, command.ExpectedSourceVersion)
			if err != nil {
				return MutationResult{}, err
			}
			sourceBefore := source
			if source.TableID != nil {
				return MutationResult{}, ErrInvalidCommand
			}
			originalTotal, err := accountTotal(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			allLines, err := listDraftLines(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			movedLines := make([]DraftLine, 0, len(lineIDs))
			for _, line := range allLines {
				if _, ok := seen[line.ID]; ok {
					movedLines = append(movedLines, line)
				}
			}
			movedBefore := append([]DraftLine(nil), movedLines...)
			for _, id := range lineIDs {
				var present int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_draft_lines WHERE id=? AND account_id=?`, id, sourceID).Scan(&present); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				if present != 1 {
					return MutationResult{}, ErrNotFound
				}
			}
			targetID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			transferID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			target := Account{ID: targetID, Status: "open", Version: 1, CurrencyCode: source.CurrencyCode, CurrencyScale: source.CurrencyScale, Modality: source.Modality, OpenedBy: actor, OpenedAt: at}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_accounts(id,status,version,currency_code,currency_scale,modality_code,opened_by,opened_at) VALUES(?,?,?,?,?,?,?,?)`, target.ID, target.Status, target.Version, target.CurrencyCode, target.CurrencyScale, target.Modality, target.OpenedBy, target.OpenedAt); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			for _, id := range lineIDs {
				res, err := tx.ExecContext(ctx, `UPDATE order_draft_lines SET account_id=? WHERE id=? AND account_id=?`, targetID, id, sourceID)
				if err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				changed, _ := res.RowsAffected()
				if changed != 1 {
					return MutationResult{}, ErrVersionConflict
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND version=?`, sourceID, source.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			source.Version++
			sourceTotal, err := accountTotal(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			targetTotal, err := accountTotal(ctx, tx, targetID)
			if err != nil {
				return MutationResult{}, err
			}
			for i := range movedLines {
				movedLines[i].AccountID = targetID
			}
			sourceAfterLines, err := listDraftLines(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			result := MutationResult{TransferID: transferID, AccountID: sourceID, AccountVersion: source.Version, TotalMinor: sourceTotal, CurrencyCode: source.CurrencyCode, CurrencyScale: source.CurrencyScale, Account: &source, RelatedAccounts: []Account{target}, MovedLineIDs: lineIDs, MovedLines: movedLines}
			previous := transferEventPrevious{
				TransferID:       transferID,
				Source:           transferAccountState{Account: sourceBefore, Total: originalTotal, Lines: allLines},
				Destination:      transferAccountState{Account: Account{ID: targetID, Status: "absent", CurrencyCode: target.CurrencyCode, CurrencyScale: target.CurrencyScale, Modality: target.Modality}, Total: 0, Lines: []DraftLine{}},
				SourceAfter:      transferAccountState{Account: source, Total: sourceTotal, Lines: sourceAfterLines},
				DestinationAfter: transferAccountState{Account: target, Total: targetTotal, Lines: movedLines},
				MovedLines:       movedBefore,
				MovedLinesAfter:  movedLines,
			}
			if err := writeAccountTransferRecords(ctx, tx, actor, at, previous,
				transferAccountState{Account: source, Total: sourceTotal, Lines: sourceAfterLines},
				transferAccountState{Account: target, Total: targetTotal, Lines: movedLines}, result,
				"orders.account.draft_split", "orders.account.draft_split_received"); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

// JoinDraftAccounts moves all unconfirmed draft lines from source into
// destination. Both account versions are checked in the same transaction;
// exact replay is served from the existing actor-scoped idempotency record.
func (service *Service) JoinDraftAccounts(ctx context.Context, token authentication.SessionToken, command JoinAccountsCommand) (MutationResult, error) {
	sourceID, err := parseID(command.SourceAccountID)
	if err != nil {
		return MutationResult{}, ErrInvalidCommand
	}
	destinationID, err := parseID(command.DestinationAccountID)
	if err != nil || sourceID == destinationID || !validKey(command.Key) || command.ExpectedSourceVersion <= 0 || command.ExpectedDestinationVersion <= 0 {
		return MutationResult{}, ErrInvalidCommand
	}
	intent := struct {
		Key                string     `json:"key"`
		Source             catalog.ID `json:"source_account_id"`
		Destination        catalog.ID `json:"destination_account_id"`
		SourceVersion      int64      `json:"expected_source_version"`
		DestinationVersion int64      `json:"expected_destination_version"`
	}{command.Key, sourceID, destinationID, command.ExpectedSourceVersion, command.ExpectedDestinationVersion}
	return service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "account.draft.join", command.Key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			source, err := readOpenAccount(ctx, tx, sourceID, command.ExpectedSourceVersion)
			if err != nil {
				return MutationResult{}, err
			}
			sourceBefore := source
			destination, err := readOpenAccount(ctx, tx, destinationID, command.ExpectedDestinationVersion)
			if err != nil {
				return MutationResult{}, err
			}
			destinationBefore := destination
			if source.TableID != nil || destination.TableID != nil || source.CurrencyCode != destination.CurrencyCode || source.CurrencyScale != destination.CurrencyScale || source.Modality != destination.Modality {
				return MutationResult{}, ErrInvalidCommand
			}
			sourceTotal, err := accountTotal(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationTotal, err := accountTotal(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationBeforeLines, err := listDraftLines(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			transferID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			movedLines, err := listDraftLines(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			movedBefore := append([]DraftLine(nil), movedLines...)
			lineIDs := make([]catalog.ID, 0, len(movedLines))
			for _, line := range movedLines {
				lineIDs = append(lineIDs, line.ID)
			}
			if len(lineIDs) == 0 {
				return MutationResult{}, ErrInvalidCommand
			}
			res, err := tx.ExecContext(ctx, `UPDATE order_draft_lines SET account_id=? WHERE account_id=?`, destinationID, sourceID)
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			changed, err := res.RowsAffected()
			if err != nil || changed != int64(len(lineIDs)) {
				return MutationResult{}, persistenceError(ctx)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND version=?`, sourceID, source.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND version=?`, destinationID, destination.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			source.Version++
			destination.Version++
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_account_closures(source_account_id,destination_account_id,closed_by,closed_at) VALUES(?,?,?,?)`, sourceID, destinationID, actor, at); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			source.Status = "joined"
			total, err := accountTotal(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			for i := range movedLines {
				movedLines[i].AccountID = destinationID
			}
			destinationAfterLines, err := listDraftLines(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			result := MutationResult{TransferID: transferID, AccountID: destinationID, AccountVersion: destination.Version, TotalMinor: total, CurrencyCode: destination.CurrencyCode, CurrencyScale: destination.CurrencyScale, Account: &destination, RelatedAccounts: []Account{source}, MovedLineIDs: lineIDs, MovedLines: movedLines}
			previous := transferEventPrevious{
				TransferID:       transferID,
				Source:           transferAccountState{Account: sourceBefore, Total: sourceTotal, Lines: movedBefore},
				Destination:      transferAccountState{Account: destinationBefore, Total: destinationTotal, Lines: destinationBeforeLines},
				SourceAfter:      transferAccountState{Account: source, Total: 0, Lines: []DraftLine{}},
				DestinationAfter: transferAccountState{Account: destination, Total: total, Lines: destinationAfterLines},
				MovedLines:       movedBefore,
				MovedLinesAfter:  movedLines,
			}
			if err := writeAccountTransferRecords(ctx, tx, actor, at, previous,
				transferAccountState{Account: source, Total: 0, Lines: []DraftLine{}},
				transferAccountState{Account: destination, Total: total, Lines: destinationAfterLines}, result,
				"orders.account.draft_joined", "orders.account.draft_join_received"); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

// MoveConfirmedLines preserves the immutable confirmation and reservation rows
// while changing the current assignment of selected confirmed lines. The
// original confirmation remains historical truth; no preparation, payment, or
// inventory movement is implied by this assignment change.
func (service *Service) MoveConfirmedLines(ctx context.Context, token authentication.SessionToken, command MoveConfirmedLinesCommand) (MutationResult, error) {
	sourceID, err := parseID(command.SourceAccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedSourceVersion <= 0 || command.ExpectedDestinationVersion <= 0 || len(command.Lines) == 0 || len(command.Lines) > 100 {
		return MutationResult{}, ErrInvalidCommand
	}
	destinationID, err := parseID(command.DestinationAccountID)
	if err != nil || destinationID == sourceID {
		return MutationResult{}, ErrInvalidCommand
	}
	type lineIntent struct {
		ID      catalog.ID `json:"line_id"`
		Version int64      `json:"expected_line_version"`
	}
	lines := make([]lineIntent, 0, len(command.Lines))
	seen := make(map[catalog.ID]struct{}, len(command.Lines))
	for _, requested := range command.Lines {
		id, parseErr := parseID(requested.LineID)
		if parseErr != nil || requested.ExpectedLineVersion <= 0 {
			return MutationResult{}, ErrInvalidCommand
		}
		if _, exists := seen[id]; exists {
			return MutationResult{}, ErrInvalidCommand
		}
		seen[id] = struct{}{}
		lines = append(lines, lineIntent{ID: id, Version: requested.ExpectedLineVersion})
	}
	intent := struct {
		Key                string       `json:"key"`
		Source             catalog.ID   `json:"source_account_id"`
		Destination        catalog.ID   `json:"destination_account_id"`
		SourceVersion      int64        `json:"expected_source_version"`
		DestinationVersion int64        `json:"expected_destination_version"`
		Lines              []lineIntent `json:"lines"`
	}{command.Key, sourceID, destinationID, command.ExpectedSourceVersion, command.ExpectedDestinationVersion, lines}
	return service.execute(ctx, token, authorization.PermissionOrdersConfirmedLineMove, "account.confirmed_lines.move", command.Key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			source, err := readConfirmedAccount(ctx, tx, sourceID, command.ExpectedSourceVersion)
			if err != nil {
				return MutationResult{}, err
			}
			destination, err := readConfirmedAccount(ctx, tx, destinationID, command.ExpectedDestinationVersion)
			if err != nil {
				return MutationResult{}, err
			}
			var sourceConfirmed, destinationConfirmed int
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM order_confirmations WHERE account_id=?)`, sourceID).Scan(&sourceConfirmed); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM order_confirmations WHERE account_id=?)`, destinationID).Scan(&destinationConfirmed); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if sourceConfirmed != 1 || destinationConfirmed != 1 {
				return MutationResult{}, ErrInvalidCommand
			}
			if source.CurrencyCode != destination.CurrencyCode || source.CurrencyScale != destination.CurrencyScale || source.Modality != destination.Modality || !sameOptionalID(source.TableID, destination.TableID) {
				return MutationResult{}, ErrInvalidCommand
			}
			sourceBefore, destinationBefore := source, destination
			sourceBeforeTotal, err := accountTotal(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationBeforeTotal, err := accountTotal(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			sourceBeforeLines, err := listDraftLines(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationBeforeLines, err := listDraftLines(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			byID := make(map[catalog.ID]DraftLine, len(sourceBeforeLines))
			for _, line := range sourceBeforeLines {
				byID[line.ID] = line
			}
			movedBefore := make([]DraftLine, 0, len(lines))
			for _, wanted := range lines {
				line, ok := byID[wanted.ID]
				if !ok {
					return MutationResult{}, ErrNotFound
				}
				if line.Version != wanted.Version {
					return MutationResult{}, ErrVersionConflict
				}
				optionsJSON, err := json.Marshal(line.AppliedOptions)
				if err != nil {
					return MutationResult{}, ErrPersistence
				}
				var snapshotCount int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_confirmation_lines WHERE line_id=? AND product_id=? AND quantity=? AND unit_price_minor=? AND line_total_minor=? AND currency_code=? AND currency_scale=? AND applied_options_json=?`, line.ID, line.ProductID, line.Quantity, line.UnitPriceMinor, line.LineTotalMinor, line.CurrencyCode, line.CurrencyScale, string(optionsJSON)).Scan(&snapshotCount); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				if snapshotCount != 1 {
					return MutationResult{}, ErrInvalidCommand
				}
				// Preparation work has its own immutable route/task history. Until
				// an explicit, versioned task-transfer policy exists, do not move a
				// confirmed line once any preparation task has been created for it.
				var preparationTasks int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks WHERE line_id=?`, line.ID).Scan(&preparationTasks); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				if preparationTasks != 0 {
					return MutationResult{}, ErrInvalidCommand
				}
				movedBefore = append(movedBefore, line)
			}
			transferID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			for _, wanted := range lines {
				res, err := tx.ExecContext(ctx, `UPDATE order_draft_lines SET account_id=?,version=version+1,updated_by=?,updated_at=? WHERE id=? AND account_id=? AND version=?`, destinationID, actor, at, wanted.ID, sourceID, wanted.Version)
				if err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				changed, err := res.RowsAffected()
				if err != nil || changed != 1 {
					return MutationResult{}, ErrVersionConflict
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND version=?`, sourceID, source.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND version=?`, destinationID, destination.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			source.Version++
			destination.Version++
			sourceAfterTotal, err := accountTotal(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationAfterTotal, err := accountTotal(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			sourceAfterLines, err := listDraftLines(ctx, tx, sourceID)
			if err != nil {
				return MutationResult{}, err
			}
			destinationAfterLines, err := listDraftLines(ctx, tx, destinationID)
			if err != nil {
				return MutationResult{}, err
			}
			movedAfter := make([]DraftLine, 0, len(lines))
			movedIDs := make([]catalog.ID, 0, len(lines))
			for _, wanted := range lines {
				for _, line := range destinationAfterLines {
					if line.ID == wanted.ID {
						movedAfter = append(movedAfter, line)
						movedIDs = append(movedIDs, line.ID)
						break
					}
				}
			}
			result := MutationResult{TransferID: transferID, AccountID: destinationID, AccountVersion: destination.Version, TotalMinor: destinationAfterTotal, CurrencyCode: destination.CurrencyCode, CurrencyScale: destination.CurrencyScale, Account: &destination, RelatedAccounts: []Account{source}, MovedLineIDs: movedIDs, MovedLines: movedAfter}
			previous := transferEventPrevious{TransferID: transferID, Source: transferAccountState{Account: sourceBefore, Total: sourceBeforeTotal, Lines: sourceBeforeLines}, Destination: transferAccountState{Account: destinationBefore, Total: destinationBeforeTotal, Lines: destinationBeforeLines}, SourceAfter: transferAccountState{Account: source, Total: sourceAfterTotal, Lines: sourceAfterLines}, DestinationAfter: transferAccountState{Account: destination, Total: destinationAfterTotal, Lines: destinationAfterLines}, MovedLines: movedBefore, MovedLinesAfter: movedAfter}
			if err := writeAccountTransferRecords(ctx, tx, actor, at, previous, transferAccountState{Account: source, Total: sourceAfterTotal, Lines: sourceAfterLines}, transferAccountState{Account: destination, Total: destinationAfterTotal, Lines: destinationAfterLines}, result, "orders.account.confirmed_lines_moved", "orders.account.confirmed_lines_received"); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

// CreateTable adds a named active table under the current actor's table
// management permission. It does not create or alter an account.
func (service *Service) CreateTable(ctx context.Context, token authentication.SessionToken, command CreateTableCommand) (DiningTable, error) {
	name := strings.TrimSpace(command.Name)
	if !validKey(command.Key) || name == "" || len([]rune(name)) > 80 {
		return DiningTable{}, ErrInvalidCommand
	}
	intent := struct{ Key, Name string }{command.Key, name}
	result, err := service.execute(ctx, token, authorization.PermissionOrdersTableManage, "table.create", command.Key, intent, func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
		id, err := catalog.NewID()
		if err != nil {
			return MutationResult{}, ErrIdentifierGeneration
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO dining_tables(id,display_name,status,version,created_by,created_at,updated_at) VALUES(?,?,'active',1,?,?,?)`, id, name, actor, at, at)
		if err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		table := DiningTable{ID: id, Name: name, Status: "active", Version: 1, CreatedBy: actor, CreatedAt: at, UpdatedAt: at}
		mutation := MutationResult{Table: &table}
		if err := writeRecords(ctx, tx, actor, id, "dining_table", id, "orders.table.created", 1, at, nil, mutation); err != nil {
			return MutationResult{}, err
		}
		return mutation, nil
	})
	if err != nil {
		return DiningTable{}, err
	}
	if result.Table == nil {
		return DiningTable{}, ErrPersistence
	}
	return *result.Table, nil
}

func (service *Service) UpdateTableName(ctx context.Context, token authentication.SessionToken, command UpdateTableCommand) (DiningTable, error) {
	id, err := parseID(command.TableID)
	name := strings.TrimSpace(command.Name)
	if err != nil || !validKey(command.Key) || command.ExpectedVersion <= 0 || name == "" || len([]rune(name)) > 80 {
		return DiningTable{}, ErrInvalidCommand
	}
	intent := struct {
		Key      string
		ID       catalog.ID
		Name     string
		Expected int64
	}{command.Key, id, name, command.ExpectedVersion}
	result, err := service.execute(ctx, token, authorization.PermissionOrdersTableManage, "table.rename", command.Key, intent, func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
		var table DiningTable
		if err := tx.QueryRowContext(ctx, `SELECT id,display_name,status,version,created_by,created_at,updated_at FROM dining_tables WHERE id=?`, id).Scan(&table.ID, &table.Name, &table.Status, &table.Version, &table.CreatedBy, &table.CreatedAt, &table.UpdatedAt); errors.Is(err, sql.ErrNoRows) {
			return MutationResult{}, ErrNotFound
		} else if err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		if table.Status != "active" {
			return MutationResult{}, ErrNotFound
		}
		if table.Version != command.ExpectedVersion {
			return MutationResult{}, ErrVersionConflict
		}
		if err := readTableOccupancy(ctx, tx, &table); err != nil {
			return MutationResult{}, err
		}
		if table.Version == math.MaxInt64 {
			return MutationResult{}, ErrVersionExhausted
		}
		previous := table
		table.Name = name
		table.Version++
		table.UpdatedAt = at
		if _, err := tx.ExecContext(ctx, `UPDATE dining_tables SET display_name=?,version=?,updated_at=? WHERE id=? AND version=? AND status='active'`, name, table.Version, at, id, command.ExpectedVersion); err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		mutation := MutationResult{Table: &table}
		if err := writeRecords(ctx, tx, actor, id, "dining_table", id, "orders.table.renamed", table.Version, at, previous, mutation); err != nil {
			return MutationResult{}, err
		}
		return mutation, nil
	})
	if err != nil {
		return DiningTable{}, err
	}
	if result.Table == nil {
		return DiningTable{}, ErrPersistence
	}
	return *result.Table, nil
}

func (service *Service) ArchiveTable(ctx context.Context, token authentication.SessionToken, command ArchiveTableCommand) (DiningTable, error) {
	id, err := parseID(command.TableID)
	if err != nil || !validKey(command.Key) || command.ExpectedVersion <= 0 {
		return DiningTable{}, ErrInvalidCommand
	}
	intent := struct {
		Key      string
		ID       catalog.ID
		Expected int64
	}{command.Key, id, command.ExpectedVersion}
	result, err := service.execute(ctx, token, authorization.PermissionOrdersTableManage, "table.archive", command.Key, intent, func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
		var table DiningTable
		var occupied int
		if err := tx.QueryRowContext(ctx, `SELECT t.id,t.display_name,t.status,t.version,t.created_by,t.created_at,t.updated_at,(SELECT count(*) FROM order_accounts a WHERE a.table_id=t.id AND a.status='open') FROM dining_tables t WHERE t.id=?`, id).Scan(&table.ID, &table.Name, &table.Status, &table.Version, &table.CreatedBy, &table.CreatedAt, &table.UpdatedAt, &occupied); errors.Is(err, sql.ErrNoRows) {
			return MutationResult{}, ErrNotFound
		} else if err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		if table.Status != "active" {
			return MutationResult{}, ErrNotFound
		}
		if table.Version != command.ExpectedVersion {
			return MutationResult{}, ErrVersionConflict
		}
		if occupied > 0 {
			return MutationResult{}, ErrVersionConflict
		}
		if table.Version == math.MaxInt64 {
			return MutationResult{}, ErrVersionExhausted
		}
		previous := table
		table.Status = "archived"
		table.Version++
		table.UpdatedAt = at
		if _, err := tx.ExecContext(ctx, `UPDATE dining_tables SET status='archived',version=?,updated_at=? WHERE id=? AND version=?`, table.Version, at, id, command.ExpectedVersion); err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		mutation := MutationResult{Table: &table}
		if err := writeRecords(ctx, tx, actor, id, "dining_table", id, "orders.table.archived", table.Version, at, previous, mutation); err != nil {
			return MutationResult{}, err
		}
		return mutation, nil
	})
	if err != nil {
		return DiningTable{}, err
	}
	if result.Table == nil {
		return DiningTable{}, ErrPersistence
	}
	return *result.Table, nil
}

// AssignAccountTable assigns or unassigns one open account. An empty TableID
// explicitly unassigns it. The account version and assignment history change;
// modality is untouched and several accounts may share one table.
func (service *Service) AssignAccountTable(ctx context.Context, token authentication.SessionToken, command AssignAccountTableCommand) (MutationResult, error) {
	accountID, err := parseID(command.AccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedAccountVersion <= 0 {
		return MutationResult{}, ErrInvalidCommand
	}
	var tableID *catalog.ID
	if command.TableID != "" {
		parsed, parseErr := parseID(command.TableID)
		if parseErr != nil {
			return MutationResult{}, ErrInvalidCommand
		}
		tableID = &parsed
	}
	intent := struct {
		Key       string
		AccountID catalog.ID
		TableID   *catalog.ID
		Expected  int64
	}{command.Key, accountID, tableID, command.ExpectedAccountVersion}
	return service.execute(ctx, token, authorization.PermissionOrdersTableAssign, "account.table.assign", command.Key, intent, func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
		account, err := readOpenAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
		if err != nil {
			return MutationResult{}, err
		}
		previous := account.TableID
		if tableID != nil {
			var status string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM dining_tables WHERE id=?`, *tableID).Scan(&status); errors.Is(err, sql.ErrNoRows) {
				return MutationResult{}, ErrNotFound
			} else if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if status != "active" {
				return MutationResult{}, ErrNotFound
			}
		}
		beforeTables := make(map[catalog.ID]DiningTable, 2)
		for _, changedID := range []*catalog.ID{previous, tableID} {
			if changedID == nil {
				continue
			}
			if _, seen := beforeTables[*changedID]; seen {
				continue
			}
			before, err := readTableForOccupancy(ctx, tx, *changedID)
			if err != nil {
				return MutationResult{}, err
			}
			beforeTables[*changedID] = before
		}
		if account.Version == math.MaxInt64 {
			return MutationResult{}, ErrVersionExhausted
		}
		var next any
		if tableID != nil {
			next = tableID.String()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE order_accounts SET table_id=?,version=version+1 WHERE id=? AND status='open' AND version=?`, next, accountID, command.ExpectedAccountVersion); err != nil {
			return MutationResult{}, persistenceError(ctx)
		}
		account.TableID = tableID
		account.Version++
		total, err := accountTotal(ctx, tx, accountID)
		if err != nil {
			return MutationResult{}, err
		}
		result := MutationResult{AccountID: accountID, AccountVersion: account.Version, Account: &account, TotalMinor: total, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale}
		if err := writeRecords(ctx, tx, actor, accountID, "account", accountID, "orders.account.table_assigned", account.Version, at, previous, result); err != nil {
			return MutationResult{}, err
		}
		// Table occupancy has its own versioned stream. A move touches both
		// aggregates; assignment and unassignment touch the one existing side.
		unique := make(map[catalog.ID]struct{}, 2)
		for _, changedID := range []*catalog.ID{previous, tableID} {
			if changedID == nil {
				continue
			}
			if _, seen := unique[*changedID]; seen {
				continue
			}
			unique[*changedID] = struct{}{}
			before := beforeTables[*changedID]
			if err := ensureTableEventBaseline(ctx, tx, actor, before, at); err != nil {
				return MutationResult{}, err
			}
			if before.Version == math.MaxInt64 {
				return MutationResult{}, ErrVersionExhausted
			}
			if _, err := tx.ExecContext(ctx, `UPDATE dining_tables SET version=version+1,updated_at=? WHERE id=? AND version=?`, at, before.ID, before.Version); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			table := before
			table.Version++
			table.UpdatedAt = at
			if err := readTableOccupancy(ctx, tx, &table); err != nil {
				return MutationResult{}, err
			}
			occupancyResult := MutationResult{Table: &table}
			if err := writeRecords(ctx, tx, actor, table.ID, "dining_table", table.ID, "orders.table.occupancy_changed", table.Version, at, before, occupancyResult); err != nil {
				return MutationResult{}, err
			}
		}
		return result, nil
	})
}

func (service *Service) ListTables(ctx context.Context, token authentication.SessionToken) ([]DiningTable, error) {
	var tables []DiningTable
	err := service.withOrdersRead(ctx, token, func(tx *sql.Tx) error {
		var err error
		tables, err = listTables(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return tables, nil
}

func listTables(ctx context.Context, tx *sql.Tx) ([]DiningTable, error) {
	tables := make([]DiningTable, 0)
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.display_name,t.status,t.version,t.created_by,t.created_at,t.updated_at,(SELECT count(*) FROM order_accounts a WHERE a.table_id=t.id AND a.status='open') FROM dining_tables t ORDER BY t.status,t.display_name COLLATE NOCASE,t.id`)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	defer rows.Close()
	for rows.Next() {
		var table DiningTable
		if err := rows.Scan(&table.ID, &table.Name, &table.Status, &table.Version, &table.CreatedBy, &table.CreatedAt, &table.UpdatedAt, &table.OpenAccounts); err != nil {
			return nil, persistenceError(ctx)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(ctx)
	}
	return tables, nil
}

func (service *Service) AddDraftLine(ctx context.Context, token authentication.SessionToken, command AddDraftLineCommand) (MutationResult, error) {
	accountID, err := parseID(command.AccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedAccountVersion <= 0 || command.ExpectedProductVersion <= 0 {
		return MutationResult{}, ErrInvalidCommand
	}
	if command.Quantity <= 0 {
		return MutationResult{}, ErrInvalidQuantity
	}
	productID, err := parseID(command.ProductID)
	if err != nil {
		return MutationResult{}, ErrInvalidCommand
	}
	request := struct {
		Key                    string            `json:"key"`
		AccountID              catalog.ID        `json:"account_id"`
		ExpectedAccountVersion int64             `json:"expected_account_version"`
		ProductID              catalog.ID        `json:"product_id"`
		ExpectedProductVersion int64             `json:"expected_product_version"`
		Quantity               int64             `json:"quantity"`
		Selections             []ChoiceSelection `json:"selections"`
	}{command.Key, accountID, command.ExpectedAccountVersion, productID, command.ExpectedProductVersion, command.Quantity, command.Selections}
	return service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "order.draft_line.add", command.Key, request,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			account, err := readOpenAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
			if err != nil {
				return MutationResult{}, err
			}
			var productName, currencyCode string
			var categoryActive, productActive int
			var productVersion, priceMinor int64
			var currencyScale uint8
			err = tx.QueryRowContext(ctx, `SELECT p.name,p.version,p.base_price_minor,p.currency_code,p.currency_scale,p.is_active,c.is_active FROM products p JOIN categories c ON c.id=p.category_id WHERE p.id=?`, string(productID)).Scan(&productName, &productVersion, &priceMinor, &currencyCode, &currencyScale, &productActive, &categoryActive)
			if errors.Is(err, sql.ErrNoRows) {
				return MutationResult{}, ErrNotFound
			}
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if productActive != 1 || categoryActive != 1 {
				return MutationResult{}, ErrNotFound
			}
			// The caller's prepared quote must still describe the live product.
			// This is deliberately before account bump, line insert, audit, outbox,
			// or idempotency writes. Exact replays are handled earlier by execute.
			if productVersion != command.ExpectedProductVersion {
				return MutationResult{}, ErrVersionConflict
			}
			if currencyCode != account.CurrencyCode || currencyScale != account.CurrencyScale {
				return MutationResult{}, ErrCurrencyMismatch
			}
			appliedOptions, unitPrice, err := resolveSelections(ctx, tx, productID, priceMinor, command.Selections)
			if err != nil {
				return MutationResult{}, err
			}
			lineTotal, err := multiply(unitPrice, command.Quantity)
			if err != nil {
				return MutationResult{}, err
			}
			total, err := sumLines(ctx, tx, accountID)
			if err != nil {
				return MutationResult{}, err
			}
			total, err = add(total, lineTotal)
			if err != nil {
				return MutationResult{}, err
			}
			nextVersion, err := bumpAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
			if err != nil {
				return MutationResult{}, err
			}
			lineID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			line := DraftLine{ID: lineID, AccountID: accountID, ProductID: productID, ProductVersion: productVersion, ProductName: productName, Quantity: command.Quantity, UnitPriceMinor: unitPrice, CurrencyCode: currencyCode, CurrencyScale: currencyScale, LineTotalMinor: lineTotal, AppliedOptions: appliedOptions, Version: 1, CreatedBy: actor, UpdatedBy: actor, CreatedAt: at, UpdatedAt: at}
			optionsJSON, err := json.Marshal(appliedOptions)
			if err != nil {
				return MutationResult{}, ErrPersistence
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_draft_lines(id,account_id,product_id,product_version,product_name_snapshot,quantity,unit_price_minor,currency_code,currency_scale,line_total_minor,version,created_by,updated_by,created_at,updated_at,applied_options_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, line.ID, line.AccountID, line.ProductID, line.ProductVersion, line.ProductName, line.Quantity, line.UnitPriceMinor, line.CurrencyCode, line.CurrencyScale, line.LineTotalMinor, line.Version, line.CreatedBy, line.UpdatedBy, line.CreatedAt, line.UpdatedAt, string(optionsJSON)); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			result := MutationResult{AccountID: accountID, AccountVersion: nextVersion, TotalMinor: total, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale, Line: &line}
			if err := writeRecords(ctx, tx, actor, accountID, "order_draft_line", lineID, "orders.draft_line.added", nextVersion, at, nil, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

func (service *Service) UpdateDraftLine(ctx context.Context, token authentication.SessionToken, command UpdateDraftLineCommand) (MutationResult, error) {
	accountID, err := parseID(command.AccountID)
	lineID, lineErr := parseID(command.LineID)
	if err != nil || lineErr != nil || !validKey(command.Key) || command.ExpectedAccountVersion <= 0 || command.ExpectedLineVersion <= 0 {
		return MutationResult{}, ErrInvalidCommand
	}
	if command.Quantity <= 0 {
		return MutationResult{}, ErrInvalidQuantity
	}
	request := struct {
		Key                    string     `json:"key"`
		AccountID              catalog.ID `json:"account_id"`
		ExpectedAccountVersion int64      `json:"expected_account_version"`
		LineID                 catalog.ID `json:"line_id"`
		ExpectedLineVersion    int64      `json:"expected_line_version"`
		Quantity               int64      `json:"quantity"`
	}{command.Key, accountID, command.ExpectedAccountVersion, lineID, command.ExpectedLineVersion, command.Quantity}
	return service.execute(ctx, token, authorization.PermissionOrdersDraftEdit, "order.draft_line.update", command.Key, request,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			account, err := readOpenAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
			if err != nil {
				return MutationResult{}, err
			}
			var previous DraftLine
			var appliedJSON string
			err = tx.QueryRowContext(ctx, `SELECT id,account_id,product_id,product_version,product_name_snapshot,quantity,unit_price_minor,currency_code,currency_scale,line_total_minor,version,created_by,updated_by,created_at,updated_at,applied_options_json FROM order_draft_lines WHERE id=? AND account_id=?`, lineID, accountID).Scan(&previous.ID, &previous.AccountID, &previous.ProductID, &previous.ProductVersion, &previous.ProductName, &previous.Quantity, &previous.UnitPriceMinor, &previous.CurrencyCode, &previous.CurrencyScale, &previous.LineTotalMinor, &previous.Version, &previous.CreatedBy, &previous.UpdatedBy, &previous.CreatedAt, &previous.UpdatedAt, &appliedJSON)
			if errors.Is(err, sql.ErrNoRows) {
				return MutationResult{}, ErrNotFound
			}
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if json.Unmarshal([]byte(appliedJSON), &previous.AppliedOptions) != nil {
				return MutationResult{}, ErrPersistence
			}
			if previous.Version != command.ExpectedLineVersion {
				return MutationResult{}, ErrVersionConflict
			}
			if previous.Version == math.MaxInt64 {
				return MutationResult{}, ErrVersionExhausted
			}
			lineTotal, err := multiply(previous.UnitPriceMinor, command.Quantity)
			if err != nil {
				return MutationResult{}, err
			}
			total, err := sumLines(ctx, tx, accountID)
			if err != nil {
				return MutationResult{}, err
			}
			total -= previous.LineTotalMinor
			total, err = add(total, lineTotal)
			if err != nil {
				return MutationResult{}, err
			}
			nextAccountVersion, err := bumpAccount(ctx, tx, accountID, command.ExpectedAccountVersion)
			if err != nil {
				return MutationResult{}, err
			}
			line := previous
			line.Quantity, line.LineTotalMinor, line.Version, line.UpdatedBy, line.UpdatedAt = command.Quantity, lineTotal, previous.Version+1, actor, at
			changed, err := tx.ExecContext(ctx, `UPDATE order_draft_lines SET quantity=?,line_total_minor=?,version=?,updated_by=?,updated_at=? WHERE id=? AND account_id=? AND version=?`, line.Quantity, line.LineTotalMinor, line.Version, line.UpdatedBy, line.UpdatedAt, line.ID, line.AccountID, previous.Version)
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			rows, err := changed.RowsAffected()
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			if rows != 1 {
				return MutationResult{}, ErrVersionConflict
			}
			result := MutationResult{AccountID: accountID, AccountVersion: nextAccountVersion, TotalMinor: total, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale, Line: &line}
			if err := writeRecords(ctx, tx, actor, accountID, "order_draft_line", lineID, "orders.draft_line.updated", nextAccountVersion, at, previous, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

// ConfirmDraft snapshots the exact draft and reserves tracked product units in
// one lease transaction. Products without an explicit inventory state remain
// untracked and create no reservation. This does not deliver or collect payment.
func (service *Service) ConfirmDraft(ctx context.Context, token authentication.SessionToken, rawAccountID string, expectedVersion int64, key string) error {
	accountID, err := parseID(rawAccountID)
	if err != nil || expectedVersion <= 0 || !validKey(key) {
		return ErrInvalidCommand
	}
	intent := struct {
		Key             string     `json:"key"`
		AccountID       catalog.ID `json:"account_id"`
		ExpectedVersion int64      `json:"expected_version"`
	}{key, accountID, expectedVersion}
	_, err = service.execute(ctx, token, authorization.PermissionOrdersConfirm, "order.draft.confirm", key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			account, err := readOpenAccount(ctx, tx, accountID, expectedVersion)
			if err != nil {
				return MutationResult{}, err
			}
			lines, err := listDraftLines(ctx, tx, accountID)
			if err != nil {
				return MutationResult{}, err
			}
			if len(lines) == 0 {
				return MutationResult{}, ErrInvalidCommand
			}
			if account.Modality == ModalityUnassigned {
				return MutationResult{}, ErrInvalidCommand
			}
			var total int64
			for _, line := range lines {
				total, err = add(total, line.LineTotalMinor)
				if err != nil {
					return MutationResult{}, err
				}
			}
			nextVersion, err := bumpAccount(ctx, tx, accountID, expectedVersion)
			if err != nil {
				return MutationResult{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_confirmations(account_id,confirmed_by,confirmed_at,account_version,total_minor,currency_code,currency_scale,modality_code) VALUES(?,?,?,?,?,?,?,?)`, accountID, actor, at, nextVersion, total, account.CurrencyCode, account.CurrencyScale, account.Modality); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			for _, line := range lines {
				optionsJSON, err := json.Marshal(line.AppliedOptions)
				if err != nil {
					return MutationResult{}, ErrPersistence
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO order_confirmation_lines(confirmation_account_id,line_id,product_id,product_name_snapshot,quantity,unit_price_minor,line_total_minor,currency_code,currency_scale,applied_options_json) VALUES(?,?,?,?,?,?,?,?,?,?)`, accountID, line.ID, line.ProductID, line.ProductName, line.Quantity, line.UnitPriceMinor, line.LineTotalMinor, line.CurrencyCode, line.CurrencyScale, string(optionsJSON)); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				var tracked int
				var onHand, reserved, inventoryVersion int64
				err = tx.QueryRowContext(ctx, `SELECT is_tracked,on_hand_units,reserved_units,version FROM product_inventory_state WHERE product_id=?`, line.ProductID).Scan(&tracked, &onHand, &reserved, &inventoryVersion)
				if errors.Is(err, sql.ErrNoRows) || (err == nil && tracked == 0) {
					continue
				}
				if err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				if line.Quantity > onHand-reserved {
					return MutationResult{}, ErrInsufficientStock
				}
				if inventoryVersion == math.MaxInt64 {
					return MutationResult{}, ErrVersionExhausted
				}
				before := InventorySnapshot{Tracked: true, OnHandUnits: onHand, ReservedUnits: reserved, Version: inventoryVersion}
				if err := ensureInventoryEventBaseline(ctx, tx, actor, line.ProductID, before, at); err != nil {
					return MutationResult{}, err
				}
				changed, err := tx.ExecContext(ctx, `UPDATE product_inventory_state SET reserved_units=reserved_units+?,version=version+1 WHERE product_id=? AND is_tracked=1 AND version=? AND on_hand_units-reserved_units>=?`, line.Quantity, line.ProductID, inventoryVersion, line.Quantity)
				if err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				rows, err := changed.RowsAffected()
				if err != nil || rows != 1 {
					return MutationResult{}, ErrVersionConflict
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_reservations(confirmation_account_id,line_id,product_id,quantity,created_at) VALUES(?,?,?,?,?)`, accountID, line.ID, line.ProductID, line.Quantity, at); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				after := InventorySnapshot{Tracked: true, OnHandUnits: onHand, ReservedUnits: reserved + line.Quantity, Version: inventoryVersion + 1}
				if err := writeInventoryReservationRecords(ctx, tx, actor, accountID, line, before, after, at); err != nil {
					return MutationResult{}, err
				}
			}
			roundID, err := catalog.NewID()
			if err != nil {
				return MutationResult{}, ErrIdentifierGeneration
			}
			var tableValue any
			if account.TableID != nil {
				tableValue = account.TableID.String()
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_preparation_rounds(id,account_id,confirmation_account_id,round_number,confirmation_version,modality_code,table_id,created_by,created_at) VALUES(?,?,?,?,?,?,?,?,?)`, roundID, accountID, accountID, 1, nextVersion, account.Modality, tableValue, actor, at); err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			for _, line := range lines {
				optionsJSON, err := json.Marshal(line.AppliedOptions)
				if err != nil {
					return MutationResult{}, ErrPersistence
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO order_preparation_line_snapshots(line_id,round_id,product_id,product_version,product_name_snapshot,quantity,unit_price_minor,line_total_minor,currency_code,currency_scale,applied_options_json,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, line.ID, roundID, line.ProductID, line.ProductVersion, line.ProductName, line.Quantity, line.UnitPriceMinor, line.LineTotalMinor, line.CurrencyCode, line.CurrencyScale, string(optionsJSON), at); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
			}
			preparationTasks := make([]PreparationTask, 0)
			for _, line := range lines {
				tasks, err := snapshotPreparationRoutesAndCreateTasks(ctx, tx, actor, at, accountID, roundID, nextVersion, total, account.CurrencyCode, account.CurrencyScale, line)
				if err != nil {
					return MutationResult{}, err
				}
				preparationTasks = append(preparationTasks, tasks...)
			}
			preparationSnapshot := &PreparationRoundSnapshot{RoundID: roundID, AccountID: accountID, ConfirmationVersion: nextVersion, RoundNumber: 1, Modality: account.Modality, TableID: account.TableID, Lines: lines, Tasks: preparationTasks}
			result := MutationResult{AccountID: accountID, AccountVersion: nextVersion, TotalMinor: total, CurrencyCode: account.CurrencyCode, CurrencyScale: account.CurrencyScale, PreparationRound: preparationSnapshot}
			if err := writeRecords(ctx, tx, actor, roundID, "preparation_round", roundID, "orders.preparation.round_created", 1, at, nil, result); err != nil {
				return MutationResult{}, err
			}
			if err := writeRecords(ctx, tx, actor, accountID, "account", accountID, "orders.draft.confirmed", nextVersion, at, nil, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
	return err
}

// ConfigureProductInventory is a narrow internal synthetic setup operation.
// No route exposes it; callers need a current inventory.manage grant.
func (service *Service) ConfigureProductInventory(ctx context.Context, token authentication.SessionToken, key, rawProductID string, expectedVersion int64, tracked bool, onHand int64) error {
	productID, err := parseID(rawProductID)
	if err != nil || !validKey(key) || expectedVersion < 0 || onHand < 0 {
		return ErrInvalidCommand
	}
	intent := struct {
		Key             string     `json:"key"`
		ProductID       catalog.ID `json:"product_id"`
		ExpectedVersion int64      `json:"expected_version"`
		Tracked         bool       `json:"tracked"`
		OnHand          int64      `json:"on_hand"`
	}{key, productID, expectedVersion, tracked, onHand}
	_, err = service.execute(ctx, token, authorization.PermissionInventoryManage, "product.inventory.configure", key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM products WHERE id=?`, productID).Scan(&exists); err != nil {
				return MutationResult{}, ErrNotFound
			}
			var version, reserved, currentOnHand int64
			var currentlyTracked int
			err := tx.QueryRowContext(ctx, `SELECT version,reserved_units,on_hand_units,is_tracked FROM product_inventory_state WHERE product_id=?`, productID).Scan(&version, &reserved, &currentOnHand, &currentlyTracked)
			var previous *InventorySnapshot
			if errors.Is(err, sql.ErrNoRows) {
				if expectedVersion != 0 {
					return MutationResult{}, ErrVersionConflict
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO product_inventory_state(product_id,is_tracked,on_hand_units,reserved_units,version,updated_by,updated_at) VALUES(?,?,?,?,1,?,?)`, productID, boolInt(tracked), onHand, 0, actor, at); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
				version = 1
			} else if err != nil {
				return MutationResult{}, persistenceError(ctx)
			} else {
				previous = &InventorySnapshot{Tracked: currentlyTracked == 1, OnHandUnits: currentOnHand, ReservedUnits: reserved, Version: version}
				if version != expectedVersion {
					return MutationResult{}, ErrVersionConflict
				}
				if err := ensureInventoryEventBaseline(ctx, tx, actor, productID, *previous, at); err != nil {
					return MutationResult{}, err
				}
				if !tracked && reserved > 0 {
					return MutationResult{}, ErrInventoryReserved
				}
				if onHand < reserved {
					return MutationResult{}, ErrInsufficientStock
				}
				if expectedVersion == math.MaxInt64 {
					return MutationResult{}, ErrVersionExhausted
				}
				version++
				if _, err := tx.ExecContext(ctx, `UPDATE product_inventory_state SET is_tracked=?,on_hand_units=?,version=?,updated_by=?,updated_at=? WHERE product_id=? AND version=?`, boolInt(tracked), onHand, version, actor, at, productID, expectedVersion); err != nil {
					return MutationResult{}, persistenceError(ctx)
				}
			}
			result := MutationResult{AccountID: productID, AccountVersion: version, Inventory: &InventorySnapshot{Tracked: tracked, OnHandUnits: onHand, ReservedUnits: reserved, Version: version}}
			if err := writeRecords(ctx, tx, actor, productID, "product_inventory", productID, "inventory.product.configured", version, at, previous, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
	return err
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (service *Service) execute(ctx context.Context, token authentication.SessionToken, permission authorization.Permission, operation, key string, intent any, apply func(context.Context, *sql.Tx, catalog.ID, string) (MutationResult, error), legacyHashes ...[32]byte) (MutationResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return MutationResult{}, ErrInvalidService
	}
	if !validKey(key) || apply == nil {
		return MutationResult{}, ErrInvalidCommand
	}
	hash, err := requestHash(operation, key, intent)
	if err != nil {
		return MutationResult{}, ErrInvalidCommand
	}
	var result MutationResult
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, permission).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		scope := accountScopePrefix + actor.String()
		var previous []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash,response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, scope, key).Scan(&previous, &saved)
		if err == nil {
			matches := bytes.Equal(previous, hash[:])
			for _, legacyHash := range legacyHashes {
				matches = matches || bytes.Equal(previous, legacyHash[:])
			}
			if !matches {
				return ErrIdempotencyConflict
			}
			if decodeMutationResult(saved, &result) != nil {
				return ErrPersistence
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return persistenceError(ctx)
		}
		at := time.Now().UTC().Format(time.RFC3339Nano)
		result, err = apply(ctx, tx, actor, at)
		if err != nil {
			return err
		}
		response, err := json.Marshal(result)
		if err != nil {
			return ErrPersistence
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records(scope,idempotency_key,request_hash,response_json,created_at) VALUES(?,?,?,?,?)`, scope, key, hash[:], string(response), at); err != nil {
			return persistenceError(ctx)
		}
		return nil
	})
	if err != nil {
		return MutationResult{}, err
	}
	return result, nil
}

// ReconciliationResult reports only a persisted exact result. Legacy hashes
// are read-compatible for v7 records, but they are never written by this code.
type ReconciliationResult struct {
	Confirmed bool            `json:"confirmed"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// Reconcile is a read-only recovery path for an exact add command. It checks
// current authentication and permission before current or v7 fingerprints.
func (service *Service) Reconcile(ctx context.Context, token authentication.SessionToken, command AddDraftLineCommand) (ReconciliationResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ReconciliationResult{}, ErrInvalidService
	}
	accountID, err := parseID(command.AccountID)
	if err != nil || !validKey(command.Key) || command.ExpectedAccountVersion <= 0 || command.ExpectedProductVersion < 0 || command.Quantity <= 0 {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	if command.ExpectedProductVersion == 0 && len(command.Selections) != 0 {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	productID, err := parseID(command.ProductID)
	if err != nil {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	intent := struct {
		Key                    string            `json:"key"`
		AccountID              catalog.ID        `json:"account_id"`
		ExpectedAccountVersion int64             `json:"expected_account_version"`
		ProductID              catalog.ID        `json:"product_id"`
		ExpectedProductVersion int64             `json:"expected_product_version"`
		Quantity               int64             `json:"quantity"`
		Selections             []ChoiceSelection `json:"selections"`
	}{command.Key, accountID, command.ExpectedAccountVersion, productID, command.ExpectedProductVersion, command.Quantity, command.Selections}
	currentHash, err := requestHash("order.draft_line.add", command.Key, intent)
	if err != nil {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	var legacyHash [32]byte
	if command.ExpectedProductVersion == 0 {
		legacyHash = legacyAddDraftLineHash(command)
	}
	result := ReconciliationResult{}
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionOrdersDraftEdit).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		var savedHash []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash,response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, accountScopePrefix+actor.String(), command.Key).Scan(&savedHash, &saved)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !bytes.Equal(savedHash, currentHash[:]) && (legacyHash == [32]byte{} || !bytes.Equal(savedHash, legacyHash[:]))) {
			return nil
		}
		if err != nil {
			return persistenceError(ctx)
		}
		if !json.Valid([]byte(saved)) {
			return ErrPersistence
		}
		result = ReconciliationResult{Confirmed: true, Result: json.RawMessage(append([]byte(nil), saved...))}
		return nil
	})
	if err != nil {
		return ReconciliationResult{}, err
	}
	return result, nil
}

func requestHash(operation, key string, intent any) ([32]byte, error) {
	encoded, err := json.Marshal(struct {
		Operation string `json:"operation"`
		Key       string `json:"key"`
		Intent    any    `json:"intent"`
	}{operation, key, intent})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func legacyAddDraftLineHash(command AddDraftLineCommand) [32]byte {
	// The v7 read-only contract explicitly has no expected product version
	// or choices. Never erase those fields from a current request hash.
	if command.ExpectedProductVersion != 0 || len(command.Selections) != 0 {
		return [32]byte{}
	}
	accountID, _ := parseID(command.AccountID)
	productID, _ := parseID(command.ProductID)
	intent := struct {
		Key                    string     `json:"key"`
		AccountID              catalog.ID `json:"account_id"`
		ExpectedAccountVersion int64      `json:"expected_account_version"`
		ProductID              catalog.ID `json:"product_id"`
		Quantity               int64      `json:"quantity"`
	}{command.Key, accountID, command.ExpectedAccountVersion, productID, command.Quantity}
	hash, _ := requestHash("order.draft_line.add", command.Key, intent)
	return hash
}

func decodeExactInt64(raw json.RawMessage) (int64, error) {
	if len(raw) == 0 {
		return 0, errors.New("missing integer")
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, err
		}
		return strconv.ParseInt(text, 10, 64)
	}
	value, ok := new(big.Int).SetString(string(raw), 10)
	if !ok || !value.IsInt64() {
		return 0, errors.New("invalid exact integer")
	}
	return value.Int64(), nil
}

func decodeLegacyDraftLine(raw json.RawMessage) (*DraftLine, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var wire struct {
		ID             catalog.ID              `json:"id"`
		AccountID      catalog.ID              `json:"account_id"`
		ProductID      catalog.ID              `json:"product_id"`
		ProductVersion int64                   `json:"product_version"`
		ProductName    string                  `json:"product_name"`
		Quantity       int64                   `json:"quantity"`
		UnitPriceMinor json.RawMessage         `json:"unit_price_minor"`
		CurrencyCode   string                  `json:"currency_code"`
		CurrencyScale  uint8                   `json:"currency_scale"`
		LineTotalMinor json.RawMessage         `json:"line_total_minor"`
		AppliedOptions []AppliedOptionSnapshot `json:"applied_options"`
		Version        int64                   `json:"version"`
		CreatedBy      catalog.ID              `json:"created_by"`
		UpdatedBy      catalog.ID              `json:"updated_by"`
		CreatedAt      string                  `json:"created_at"`
		UpdatedAt      string                  `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}
	unit, err := decodeExactInt64(wire.UnitPriceMinor)
	if err != nil {
		return nil, err
	}
	total, err := decodeExactInt64(wire.LineTotalMinor)
	if err != nil {
		return nil, err
	}
	return &DraftLine{ID: wire.ID, AccountID: wire.AccountID, ProductID: wire.ProductID, ProductVersion: wire.ProductVersion, ProductName: wire.ProductName, Quantity: wire.Quantity, UnitPriceMinor: unit, CurrencyCode: wire.CurrencyCode, CurrencyScale: wire.CurrencyScale, LineTotalMinor: total, AppliedOptions: wire.AppliedOptions, Version: wire.Version, CreatedBy: wire.CreatedBy, UpdatedBy: wire.UpdatedBy, CreatedAt: wire.CreatedAt, UpdatedAt: wire.UpdatedAt}, nil
}

func decodeMutationResult(raw string, result *MutationResult) error {
	var wire struct {
		TransferID       catalog.ID                `json:"transfer_id"`
		AccountID        catalog.ID                `json:"account_id"`
		AccountVersion   int64                     `json:"account_version"`
		TotalMinor       json.RawMessage           `json:"total_minor"`
		CurrencyCode     string                    `json:"currency_code"`
		CurrencyScale    uint8                     `json:"currency_scale"`
		Line             json.RawMessage           `json:"line"`
		Account          *Account                  `json:"account"`
		Table            *DiningTable              `json:"table"`
		RelatedAccounts  []Account                 `json:"related_accounts"`
		MovedLineIDs     []catalog.ID              `json:"moved_line_ids"`
		MovedLines       []DraftLine               `json:"moved_lines"`
		Inventory        *InventorySnapshot        `json:"inventory"`
		PreparationRound *PreparationRoundSnapshot `json:"preparation_round"`
		PreparationTask  *PreparationTask          `json:"preparation_task"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return err
	}
	total, err := decodeExactInt64(wire.TotalMinor)
	if err != nil {
		return err
	}
	line, err := decodeLegacyDraftLine(wire.Line)
	if err != nil {
		return err
	}
	if wire.Account != nil && wire.Account.Modality == "" {
		// v7/v8/v9 OpenAccount idempotency results predate the modality field.
		wire.Account.Modality = ModalityUnassigned
	}
	*result = MutationResult{TransferID: wire.TransferID, AccountID: wire.AccountID, AccountVersion: wire.AccountVersion, TotalMinor: total, CurrencyCode: wire.CurrencyCode, CurrencyScale: wire.CurrencyScale, Line: line, Account: wire.Account, Inventory: wire.Inventory, Table: wire.Table, RelatedAccounts: wire.RelatedAccounts, MovedLineIDs: wire.MovedLineIDs, MovedLines: wire.MovedLines, PreparationRound: wire.PreparationRound, PreparationTask: wire.PreparationTask}
	return nil
}

func readOpenAccount(ctx context.Context, tx *sql.Tx, id catalog.ID, expected int64) (Account, error) {
	account, err := readAccount(ctx, tx, id)
	if err != nil {
		return Account{}, err
	}
	if account.Status != "open" {
		if account.Status == "joined" {
			return Account{}, ErrAccountJoined
		}
		return Account{}, ErrAlreadyConfirmed
	}
	if expected <= 0 {
		return Account{}, ErrInvalidCommand
	}
	if account.Version != expected {
		return Account{}, ErrVersionConflict
	}
	if account.Version == math.MaxInt64 {
		return Account{}, ErrVersionExhausted
	}
	return account, nil
}

func readConfirmedAccount(ctx context.Context, tx *sql.Tx, id catalog.ID, expected int64) (Account, error) {
	account, err := readAccount(ctx, tx, id)
	if err != nil {
		return Account{}, err
	}
	if account.Status != "confirmed" {
		return Account{}, ErrInvalidCommand
	}
	if account.Version != expected {
		return Account{}, ErrVersionConflict
	}
	if account.Version == math.MaxInt64 {
		return Account{}, ErrVersionExhausted
	}
	return account, nil
}

func sameOptionalID(left, right *catalog.ID) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func readAccount(ctx context.Context, tx *sql.Tx, id catalog.ID) (Account, error) {
	var account Account
	var tableID sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT id,CASE WHEN EXISTS(SELECT 1 FROM order_account_closures j WHERE j.source_account_id=order_accounts.id) THEN 'joined' WHEN EXISTS(SELECT 1 FROM order_confirmations c WHERE c.account_id=order_accounts.id) THEN 'confirmed' ELSE status END,version,currency_code,currency_scale,modality_code,table_id,opened_by,opened_at FROM order_accounts WHERE id=?`, id).Scan(&account.ID, &account.Status, &account.Version, &account.CurrencyCode, &account.CurrencyScale, &account.Modality, &tableID, &account.OpenedBy, &account.OpenedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, persistenceError(ctx)
	}
	if tableID.Valid {
		parsed, parseErr := catalog.ParseID(tableID.String)
		if parseErr != nil {
			return Account{}, ErrPersistence
		}
		account.TableID = &parsed
	}
	return account, nil
}

func accountTotal(ctx context.Context, tx *sql.Tx, accountID catalog.ID) (int64, error) {
	lines, err := listDraftLines(ctx, tx, accountID)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, line := range lines {
		total, err = add(total, line.LineTotalMinor)
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func listDraftLines(ctx context.Context, tx *sql.Tx, accountID catalog.ID) ([]DraftLine, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,account_id,product_id,product_version,product_name_snapshot,quantity,unit_price_minor,currency_code,currency_scale,line_total_minor,version,created_by,updated_by,created_at,updated_at,applied_options_json FROM order_draft_lines WHERE account_id=? ORDER BY created_at,id`, accountID)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	defer rows.Close()
	var lines []DraftLine
	for rows.Next() {
		var line DraftLine
		var appliedJSON string
		if err := rows.Scan(&line.ID, &line.AccountID, &line.ProductID, &line.ProductVersion, &line.ProductName, &line.Quantity, &line.UnitPriceMinor, &line.CurrencyCode, &line.CurrencyScale, &line.LineTotalMinor, &line.Version, &line.CreatedBy, &line.UpdatedBy, &line.CreatedAt, &line.UpdatedAt, &appliedJSON); err != nil {
			return nil, persistenceError(ctx)
		}
		if json.Unmarshal([]byte(appliedJSON), &line.AppliedOptions) != nil {
			return nil, ErrPersistence
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(ctx)
	}
	return lines, nil
}

func bumpAccount(ctx context.Context, tx *sql.Tx, id catalog.ID, expected int64) (int64, error) {
	changed, err := tx.ExecContext(ctx, `UPDATE order_accounts SET version=version+1 WHERE id=? AND status='open' AND version=?`, id, expected)
	if err != nil {
		return 0, persistenceError(ctx)
	}
	rows, err := changed.RowsAffected()
	if err != nil {
		return 0, persistenceError(ctx)
	}
	if rows != 1 {
		return 0, ErrVersionConflict
	}
	return expected + 1, nil
}

func sumLines(ctx context.Context, tx *sql.Tx, accountID catalog.ID) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT line_total_minor FROM order_draft_lines WHERE account_id=?`, accountID)
	if err != nil {
		return 0, persistenceError(ctx)
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var amount int64
		if err := rows.Scan(&amount); err != nil {
			return 0, persistenceError(ctx)
		}
		next, e := add(total, amount)
		if e != nil {
			return 0, e
		}
		total = next
	}
	if err := rows.Err(); err != nil {
		return 0, persistenceError(ctx)
	}
	return total, nil
}

func resolveSelections(ctx context.Context, tx *sql.Tx, productID catalog.ID, basePrice int64, supplied []ChoiceSelection) ([]AppliedOptionSnapshot, int64, error) {
	if basePrice < 0 {
		return nil, 0, ErrInvalidChoice
	}
	selected := make(map[catalog.ID][]catalog.ID, len(supplied))
	for _, groupSelection := range supplied {
		groupID, err := parseID(groupSelection.GroupID)
		if err != nil {
			return nil, 0, ErrInvalidChoice
		}
		if _, exists := selected[groupID]; exists {
			return nil, 0, ErrInvalidChoice
		}
		// Preserve the distinction between an omitted group (apply defaults)
		// and an explicit empty selection (the caller intentionally chose none).
		selected[groupID] = []catalog.ID{}
		seen := map[catalog.ID]bool{}
		for _, rawID := range groupSelection.OptionIDs {
			optionID, err := parseID(rawID)
			if err != nil || seen[optionID] {
				return nil, 0, ErrInvalidChoice
			}
			seen[optionID] = true
			selected[groupID] = append(selected[groupID], optionID)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,min_selections,max_selections FROM product_choice_groups WHERE product_id=? AND is_active=1 ORDER BY id`, productID)
	if err != nil {
		return nil, 0, persistenceError(ctx)
	}
	type groupRule struct {
		id       catalog.ID
		name     string
		min, max int
	}
	groups := []groupRule{}
	activeIDs := map[catalog.ID]bool{}
	for rows.Next() {
		var group groupRule
		if err := rows.Scan(&group.id, &group.name, &group.min, &group.max); err != nil {
			rows.Close()
			return nil, 0, persistenceError(ctx)
		}
		groups = append(groups, group)
		activeIDs[group.id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, 0, persistenceError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, persistenceError(ctx)
	}
	for id := range selected {
		if !activeIDs[id] {
			return nil, 0, ErrInvalidChoice
		}
	}
	unitAdjustment := new(big.Int)
	applied := []AppliedOptionSnapshot{}
	for _, group := range groups {
		optionIDs, explicit := selected[group.id]
		if !explicit {
			defaultRows, err := tx.QueryContext(ctx, `SELECT id FROM product_choice_options WHERE group_id=? AND is_active=1 AND is_default=1 ORDER BY id`, group.id)
			if err != nil {
				return nil, 0, persistenceError(ctx)
			}
			for defaultRows.Next() {
				var id catalog.ID
				if err := defaultRows.Scan(&id); err != nil {
					defaultRows.Close()
					return nil, 0, persistenceError(ctx)
				}
				optionIDs = append(optionIDs, id)
			}
			if err := defaultRows.Err(); err != nil {
				defaultRows.Close()
				return nil, 0, persistenceError(ctx)
			}
			if err := defaultRows.Close(); err != nil {
				return nil, 0, persistenceError(ctx)
			}
		}
		if len(optionIDs) < group.min {
			return nil, 0, ErrChoiceRequired
		}
		if len(optionIDs) > group.max {
			return nil, 0, ErrInvalidChoice
		}
		for _, optionID := range optionIDs {
			var optionName string
			var delta int64
			err := tx.QueryRowContext(ctx, `SELECT name,price_delta_minor FROM product_choice_options WHERE id=? AND group_id=? AND is_active=1`, optionID, group.id).Scan(&optionName, &delta)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, 0, ErrInvalidChoice
			}
			if err != nil {
				return nil, 0, persistenceError(ctx)
			}
			unitAdjustment.Add(unitAdjustment, big.NewInt(delta))
			applied = append(applied, AppliedOptionSnapshot{GroupID: group.id, GroupName: group.name, OptionID: optionID, OptionName: optionName, PriceDeltaMinor: delta})
		}
	}
	unitPriceExact := new(big.Int).Add(big.NewInt(basePrice), unitAdjustment)
	if unitPriceExact.Sign() < 0 {
		return nil, 0, ErrInvalidChoice
	}
	if !unitPriceExact.IsInt64() {
		return nil, 0, ErrAmountOverflow
	}
	unitPrice := unitPriceExact.Int64()
	return applied, unitPrice, nil
}

func writeRecords(ctx context.Context, tx *sql.Tx, actor, accountID catalog.ID, entityType string, entityID catalog.ID, event string, version int64, at string, previous any, result MutationResult) error {
	details, err := json.Marshal(struct {
		Previous any            `json:"previous,omitempty"`
		Result   MutationResult `json:"result"`
	}{previous, result})
	if err != nil {
		return ErrPersistence
	}
	auditID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO audit_records(id,actor_id,action,entity_type,entity_id,occurred_at,details_json) VALUES(?,?,?,?,?,?,?)`, auditID, actor, event, entityType, entityID, at, string(details)); err != nil {
		return persistenceError(ctx)
	}
	outboxID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	payload, err := json.Marshal(struct {
		ActorID  catalog.ID     `json:"actor_id"`
		Previous any            `json:"previous,omitempty"`
		Result   MutationResult `json:"result"`
	}{actor, previous, result})
	if err != nil {
		return ErrPersistence
	}
	aggregateType := entityType
	if aggregateType == "order_draft_line" {
		aggregateType = "account"
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO outbox_events(id,event_type,aggregate_type,aggregate_id,aggregate_version,occurred_at,payload_json) VALUES(?,?,?,?,?,?,?)`, outboxID, event, aggregateType, accountID, version, at, string(payload)); err != nil {
		return persistenceError(ctx)
	}
	return nil
}

// writeAccountTransferRecords emits one immutable event for each account
// aggregate changed by a transfer. Both payloads carry the same operation ID,
// current aggregate's account snapshot and the counterparty, plus full
// before/after snapshots for both accounts and moved-line history. The caller's
// transaction makes the pair, audit rows and idempotency response atomic.
func writeAccountTransferRecords(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string, previous transferEventPrevious, sourceAfter, destinationAfter transferAccountState, result MutationResult, sourceEvent, destinationEvent string) error {
	for _, entry := range []struct {
		state transferAccountState
		event string
	}{
		{sourceAfter, sourceEvent},
		{destinationAfter, destinationEvent},
	} {
		account := entry.state.Account
		eventResult := result
		eventResult.AccountID = account.ID
		eventResult.AccountVersion = account.Version
		eventResult.TotalMinor = entry.state.Total
		eventResult.CurrencyCode = account.CurrencyCode
		eventResult.CurrencyScale = account.CurrencyScale
		eventResult.Account = &account
		counterparty := destinationAfter.Account
		if account.ID == destinationAfter.Account.ID {
			counterparty = sourceAfter.Account
		}
		eventResult.RelatedAccounts = []Account{counterparty}
		if err := writeRecords(ctx, tx, actor, account.ID, "account", account.ID, entry.event, account.Version, at, previous, eventResult); err != nil {
			return err
		}
	}
	return nil
}

func readTableOccupancy(ctx context.Context, tx *sql.Tx, table *DiningTable) error {
	if table == nil {
		return ErrPersistence
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_accounts a WHERE a.table_id=? AND a.status='open' AND NOT EXISTS(SELECT 1 FROM order_account_closures c WHERE c.source_account_id=a.id)`, table.ID).Scan(&table.OpenAccounts); err != nil {
		return persistenceError(ctx)
	}
	return nil
}

func readTableForOccupancy(ctx context.Context, tx *sql.Tx, id catalog.ID) (DiningTable, error) {
	var table DiningTable
	if err := tx.QueryRowContext(ctx, `SELECT id,display_name,status,version,created_by,created_at,updated_at FROM dining_tables WHERE id=?`, id).Scan(&table.ID, &table.Name, &table.Status, &table.Version, &table.CreatedBy, &table.CreatedAt, &table.UpdatedAt); errors.Is(err, sql.ErrNoRows) {
		return DiningTable{}, ErrNotFound
	} else if err != nil {
		return DiningTable{}, persistenceError(ctx)
	}
	if err := readTableOccupancy(ctx, tx, &table); err != nil {
		return DiningTable{}, err
	}
	return table, nil
}

// ensureTableEventBaseline creates a one-time starting point for v11 table
// rows, whose old table events were stored in the legacy account stream. It
// leaves every historical audit/outbox record intact and makes the new dining
// table stream version explicit before the first occupancy transition.
func ensureTableEventBaseline(ctx context.Context, tx *sql.Tx, actor catalog.ID, table DiningTable, at string) error {
	var count int64
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),MAX(aggregate_version) FROM outbox_events WHERE aggregate_type='dining_table' AND aggregate_id=?`, table.ID).Scan(&count, &last); err != nil {
		return persistenceError(ctx)
	}
	if count != 0 {
		if !last.Valid || last.Int64 != table.Version {
			return ErrPersistence
		}
		return nil
	}
	checkpoint := MutationResult{Table: &table}
	return writeRecords(ctx, tx, actor, table.ID, "dining_table", table.ID, "orders.table.stream_checkpoint", table.Version, at, nil, checkpoint)
}

// ensureInventoryEventBaseline starts the canonical product_inventory outbox
// sequence at the current v9 state when only legacy aggregate_type=product
// inventory-config events exist. Historical outbox rows are immutable and are
// intentionally not relabeled or rewritten.
func ensureInventoryEventBaseline(ctx context.Context, tx *sql.Tx, actor, productID catalog.ID, current InventorySnapshot, at string) error {
	var count int64
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),MAX(aggregate_version) FROM outbox_events WHERE aggregate_type='product_inventory' AND aggregate_id=?`, productID).Scan(&count, &last); err != nil {
		return persistenceError(ctx)
	}
	if count != 0 {
		if !last.Valid || last.Int64 != current.Version {
			return ErrPersistence
		}
		return nil
	}
	checkpoint := MutationResult{AccountID: productID, AccountVersion: current.Version, Inventory: &current}
	return writeRecords(ctx, tx, actor, productID, "product_inventory", productID, "inventory.product.stream_checkpoint", current.Version, at, nil, checkpoint)
}

type inventoryReservationEvent struct {
	ActorID   catalog.ID        `json:"actor_id"`
	AccountID catalog.ID        `json:"account_id"`
	LineID    catalog.ID        `json:"line_id"`
	ProductID catalog.ID        `json:"product_id"`
	Quantity  int64             `json:"quantity"`
	Before    InventorySnapshot `json:"before"`
	After     InventorySnapshot `json:"after"`
}

func writeInventoryReservationRecords(ctx context.Context, tx *sql.Tx, actor, accountID catalog.ID, line DraftLine, before, after InventorySnapshot, at string) error {
	record := inventoryReservationEvent{ActorID: actor, AccountID: accountID, LineID: line.ID, ProductID: line.ProductID, Quantity: line.Quantity, Before: before, After: after}
	details, err := json.Marshal(record)
	if err != nil {
		return ErrPersistence
	}
	auditID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_records(id,actor_id,action,entity_type,entity_id,occurred_at,details_json) VALUES(?,?,?,?,?,?,?)`, auditID, actor, "inventory.product.reserved", "product_inventory", line.ProductID, at, string(details)); err != nil {
		return persistenceError(ctx)
	}
	outboxID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return ErrPersistence
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox_events(id,event_type,aggregate_type,aggregate_id,aggregate_version,occurred_at,payload_json) VALUES(?,?,?,?,?,?,?)`, outboxID, "inventory.product.reserved", "product_inventory", line.ProductID, after.Version, at, string(payload)); err != nil {
		return persistenceError(ctx)
	}
	return nil
}

func multiply(unit, quantity int64) (int64, error) {
	if unit < 0 || quantity <= 0 {
		return 0, ErrInvalidQuantity
	}
	if unit != 0 && quantity > math.MaxInt64/unit {
		return 0, ErrAmountOverflow
	}
	return unit * quantity, nil
}

func add(left, right int64) (int64, error) {
	if left < 0 || right < 0 || left > math.MaxInt64-right {
		return 0, ErrAmountOverflow
	}
	return left + right, nil
}

func parseID(value string) (catalog.ID, error) {
	id, err := catalog.ParseID(value)
	if err != nil {
		return "", ErrInvalidCommand
	}
	return id, nil
}

func validKey(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsRune(value, '\x00')
}

func persistenceError(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return ErrPersistence
}
