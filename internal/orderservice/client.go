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
		authenticated, err := service.sessions.Validate(ctx, tx, token)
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
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return nil, ErrInvalidService
	}
	var views []AccountView
	err := service.lease.Transaction(ctx, func(tx *sql.Tx) error {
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
		rows, err := tx.QueryContext(ctx, `SELECT id FROM order_accounts WHERE status='open' ORDER BY opened_at,id`)
		if err != nil {
			return persistenceError(ctx)
		}
		ids := make([]catalog.ID, 0)
		for rows.Next() {
			var id catalog.ID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return persistenceError(ctx)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return persistenceError(ctx)
		}
		if err := rows.Close(); err != nil {
			return persistenceError(ctx)
		}
		views = make([]AccountView, 0, len(ids))
		for _, id := range ids {
			account, err := readAccount(ctx, tx, id)
			if err != nil {
				return err
			}
			lines, err := listDraftLines(ctx, tx, id)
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
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM order_confirmations WHERE account_id=?)`, id).Scan(&confirmed); err != nil {
				return persistenceError(ctx)
			}
			views = append(views, AccountView{Account: account, Lines: lines, TotalMinor: total, Confirmed: confirmed})
		}
		return nil
	})
	return views, err
}
