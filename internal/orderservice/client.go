package orderservice

import (
	"context"
	"database/sql"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
)

// ClientContext is a non-authoritative partition hint for the synthetic web
// client. Every request still resolves actor and installation from the live
// session; these values never authorize a command.
type ClientContext struct {
	ActorID        string `json:"actor_id"`
	InstallationID string `json:"installation_id"`
}

func (service *Service) SessionContext(ctx context.Context, token authentication.SessionToken) (ClientContext, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ClientContext{}, ErrInvalidService
	}
	var result ClientContext
	err := service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Inspect(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, _, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		installationID, err := service.lease.InstallationID()
		if err != nil {
			return persistenceError(ctx)
		}
		result = ClientContext{ActorID: string(principal.UserID()), InstallationID: installationID}
		return nil
	})
	return result, err
}

// ListOpenAccounts returns current account and line snapshots for an operator
// with orders.read. Account and line totals are computed from exact stored
// integer snapshots and each account carries its current confirmation state.
func (service *Service) ListOpenAccounts(ctx context.Context, token authentication.SessionToken) ([]AccountView, error) {
	var views []AccountView
	err := service.withOrdersRead(ctx, token, func(tx *sql.Tx) error {
		var err error
		views, err = listOpenAccounts(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return views, nil
}

// WorkspaceSnapshot returns both views under one authorized store transaction.
// A table assignment committed by another operator cannot split the response.
type WorkspaceSnapshot struct {
	Accounts []AccountView `json:"accounts"`
	Tables   []DiningTable `json:"tables"`
}

func (service *Service) ReadWorkspace(ctx context.Context, token authentication.SessionToken) (WorkspaceSnapshot, error) {
	var result WorkspaceSnapshot
	err := service.withOrdersRead(ctx, token, func(tx *sql.Tx) error {
		var err error
		result.Accounts, err = listOpenAccounts(ctx, tx)
		if err != nil {
			return err
		}
		result.Tables, err = listTables(ctx, tx)
		return err
	})
	if err != nil {
		return WorkspaceSnapshot{}, err
	}
	return result, nil
}

func (service *Service) withOrdersRead(ctx context.Context, token authentication.SessionToken, read func(*sql.Tx) error) error {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ErrInvalidService
	}
	return service.lease.Transaction(ctx, func(tx *sql.Tx) error {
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
		return read(tx)
	})
}

func listOpenAccounts(ctx context.Context, tx *sql.Tx) ([]AccountView, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id FROM order_accounts a WHERE a.status='open' AND NOT EXISTS(SELECT 1 FROM order_account_closures c WHERE c.source_account_id=a.id) ORDER BY a.opened_at,a.id`)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	ids := make([]catalog.ID, 0)
	for rows.Next() {
		var id catalog.ID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, persistenceError(ctx)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, persistenceError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, persistenceError(ctx)
	}
	views := make([]AccountView, 0, len(ids))
	for _, id := range ids {
		account, err := readAccount(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		lines, err := listDraftLines(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		var total int64
		for _, line := range lines {
			total, err = add(total, line.LineTotalMinor)
			if err != nil {
				return nil, err
			}
		}
		var confirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM order_confirmations WHERE account_id=?)`, id).Scan(&confirmed); err != nil {
			return nil, persistenceError(ctx)
		}
		views = append(views, AccountView{Account: account, Lines: lines, TotalMinor: total, Confirmed: confirmed})
	}
	return views, nil
}
