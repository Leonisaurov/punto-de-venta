package orderservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
)

type ReconcileCommand struct {
	Operation                  string
	Key                        string
	AccountID                  string
	TableID                    string
	Modality                   string
	Name                       string
	ExpectedAccountVersion     int64
	ProductID                  string
	ExpectedProductVersion     int64
	Quantity                   int64
	Selections                 []ChoiceSelection
	LineID                     string
	ExpectedLineVersion        int64
	ExpectedDestinationVersion int64
	SourceAccountID            string
	DestinationAccountID       string
	LineIDs                    []string
	Lines                      []ConfirmedLineMove
}

// ReconcileMutation performs read-only, exact-fingerprint recovery for the
// account mutations exposed by the synthetic HTTPS route. The same service
// validators and operation fingerprint shapes as the write path are used.
func (service *Service) ReconcileMutation(ctx context.Context, token authentication.SessionToken, command ReconcileCommand) (ReconciliationResult, error) {
	if !validKey(command.Key) {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	var permission authorization.Permission
	var intent any
	var accountID, lineID catalog.ID
	var err error
	switch command.Operation {
	case "table.create":
		command.Name = strings.TrimSpace(command.Name)
		if command.Name == "" || len([]rune(command.Name)) > 80 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersTableManage
		intent = struct{ Key, Name string }{command.Key, command.Name}
	case "table.rename":
		command.Name = strings.TrimSpace(command.Name)
		accountID, err = parseID(command.TableID)
		if err != nil || command.ExpectedAccountVersion <= 0 || command.Name == "" || len([]rune(command.Name)) > 80 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersTableManage
		intent = struct {
			Key      string
			ID       catalog.ID
			Name     string
			Expected int64
		}{command.Key, accountID, command.Name, command.ExpectedAccountVersion}
	case "table.archive":
		accountID, err = parseID(command.TableID)
		if err != nil || command.ExpectedAccountVersion <= 0 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersTableManage
		intent = struct {
			Key      string
			ID       catalog.ID
			Expected int64
		}{command.Key, accountID, command.ExpectedAccountVersion}
	case "account.open":
		permission = authorization.PermissionOrdersDraftEdit
		intent = struct {
			Key string `json:"key"`
		}{command.Key}
	case "account.modality.set":
		accountID, err = parseID(command.AccountID)
		if err != nil || command.ExpectedAccountVersion <= 0 || !validAccountModality(command.Modality) || command.Modality == ModalityUnassigned {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersDraftEdit
		intent = struct {
			Key             string     `json:"key"`
			AccountID       catalog.ID `json:"account_id"`
			ExpectedVersion int64      `json:"expected_version"`
			Modality        string     `json:"modality"`
		}{command.Key, accountID, command.ExpectedAccountVersion, command.Modality}
	case "account.table.assign":
		accountID, err = parseID(command.AccountID)
		if err != nil || command.ExpectedAccountVersion <= 0 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		var tableID *catalog.ID
		if command.TableID != "" {
			parsed, parseErr := parseID(command.TableID)
			if parseErr != nil {
				return ReconciliationResult{}, ErrInvalidCommand
			}
			tableID = &parsed
		}
		permission = authorization.PermissionOrdersTableAssign
		intent = struct {
			Key       string
			AccountID catalog.ID
			TableID   *catalog.ID
			Expected  int64
		}{command.Key, accountID, tableID, command.ExpectedAccountVersion}
	case "order.draft_line.add":
		return service.Reconcile(ctx, token, AddDraftLineCommand{
			Key: command.Key, AccountID: command.AccountID,
			ExpectedAccountVersion: command.ExpectedAccountVersion,
			ProductID:              command.ProductID, ExpectedProductVersion: command.ExpectedProductVersion,
			Quantity: command.Quantity, Selections: command.Selections,
		})
	case "order.draft_line.update":
		accountID, err = parseID(command.AccountID)
		if err != nil {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		lineID, err = parseID(command.LineID)
		if err != nil || command.ExpectedAccountVersion <= 0 || command.ExpectedLineVersion <= 0 || command.Quantity <= 0 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersDraftEdit
		intent = struct {
			Key                    string     `json:"key"`
			AccountID              catalog.ID `json:"account_id"`
			ExpectedAccountVersion int64      `json:"expected_account_version"`
			LineID                 catalog.ID `json:"line_id"`
			ExpectedLineVersion    int64      `json:"expected_line_version"`
			Quantity               int64      `json:"quantity"`
		}{command.Key, accountID, command.ExpectedAccountVersion, lineID, command.ExpectedLineVersion, command.Quantity}
	case "account.draft.split":
		accountID, err = parseID(command.SourceAccountID)
		if err != nil || command.ExpectedAccountVersion <= 0 || len(command.LineIDs) == 0 || len(command.LineIDs) > 100 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		lineIDs := make([]catalog.ID, 0, len(command.LineIDs))
		seen := make(map[catalog.ID]struct{}, len(command.LineIDs))
		for _, raw := range command.LineIDs {
			id, parseErr := parseID(raw)
			if parseErr != nil {
				return ReconciliationResult{}, ErrInvalidCommand
			}
			if _, ok := seen[id]; ok {
				return ReconciliationResult{}, ErrInvalidCommand
			}
			seen[id] = struct{}{}
			lineIDs = append(lineIDs, id)
		}
		permission = authorization.PermissionOrdersDraftEdit
		intent = struct {
			Key     string       `json:"key"`
			Source  catalog.ID   `json:"source_account_id"`
			Version int64        `json:"expected_source_version"`
			Lines   []catalog.ID `json:"line_ids"`
		}{command.Key, accountID, command.ExpectedAccountVersion, lineIDs}
	case "account.draft.join":
		accountID, err = parseID(command.SourceAccountID)
		if err != nil {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		destinationID, parseErr := parseID(command.DestinationAccountID)
		if parseErr != nil || accountID == destinationID || command.ExpectedAccountVersion <= 0 || command.ExpectedDestinationVersion <= 0 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		permission = authorization.PermissionOrdersDraftEdit
		intent = struct {
			Key                string     `json:"key"`
			Source             catalog.ID `json:"source_account_id"`
			Destination        catalog.ID `json:"destination_account_id"`
			SourceVersion      int64      `json:"expected_source_version"`
			DestinationVersion int64      `json:"expected_destination_version"`
		}{command.Key, accountID, destinationID, command.ExpectedAccountVersion, command.ExpectedDestinationVersion}
	case "account.confirmed_lines.move":
		accountID, err = parseID(command.SourceAccountID)
		if err != nil {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		destinationID, parseErr := parseID(command.DestinationAccountID)
		if parseErr != nil || accountID == destinationID || command.ExpectedAccountVersion <= 0 || command.ExpectedDestinationVersion <= 0 || len(command.Lines) == 0 || len(command.Lines) > 100 {
			return ReconciliationResult{}, ErrInvalidCommand
		}
		type lineIntent struct {
			ID      catalog.ID `json:"line_id"`
			Version int64      `json:"expected_line_version"`
		}
		lineIDs := make([]lineIntent, 0, len(command.Lines))
		seen := make(map[catalog.ID]struct{}, len(command.Lines))
		for _, requested := range command.Lines {
			id, parseErr := parseID(requested.LineID)
			if parseErr != nil || requested.ExpectedLineVersion <= 0 {
				return ReconciliationResult{}, ErrInvalidCommand
			}
			if _, ok := seen[id]; ok {
				return ReconciliationResult{}, ErrInvalidCommand
			}
			seen[id] = struct{}{}
			lineIDs = append(lineIDs, lineIntent{ID: id, Version: requested.ExpectedLineVersion})
		}
		permission = authorization.PermissionOrdersConfirmedLineMove
		intent = struct {
			Key                string       `json:"key"`
			Source             catalog.ID   `json:"source_account_id"`
			Destination        catalog.ID   `json:"destination_account_id"`
			SourceVersion      int64        `json:"expected_source_version"`
			DestinationVersion int64        `json:"expected_destination_version"`
			Lines              []lineIntent `json:"lines"`
		}{command.Key, accountID, destinationID, command.ExpectedAccountVersion, command.ExpectedDestinationVersion, lineIDs}
	default:
		return ReconciliationResult{}, ErrInvalidCommand
	}
	hash, err := requestHash(command.Operation, command.Key, intent)
	if err != nil {
		return ReconciliationResult{}, ErrInvalidCommand
	}
	return service.reconcileExact(ctx, token, permission, command.Key, hash)
}

func (service *Service) reconcileExact(ctx context.Context, token authentication.SessionToken, permission authorization.Permission, key string, hash [32]byte) (ReconciliationResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ReconciliationResult{}, ErrInvalidService
	}
	result := ReconciliationResult{}
	err := service.lease.Transaction(ctx, func(tx *sql.Tx) error {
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
		var savedHash []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash,response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, accountScopePrefix+actor.String(), key).Scan(&savedHash, &saved)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !bytes.Equal(savedHash, hash[:])) {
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
	return result, err
}
