//go:build browserfixture

package app

import (
	"bufio"
	"context"
	"database/sql"
	"io"
	"sync/atomic"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

// RunBrowserFixture accepts only destructive test scenarios on an ephemeral
// two-identity fixture. No HTTP endpoint or controls ship in normal builds.
func (application *Application) RunBrowserFixture(ctx context.Context, ready func(SyntheticInfo) error, input io.Reader) error {
	return application.serveSynthetic(ctx, ready, func(lease *keycustody.StoreLease, config *authentication.Config, info SyntheticInfo) syntheticFixtureHooks {
		if info.ReadOnlyCredentialID == "" {
			return syntheticFixtureHooks{}
		}
		var elapsed atomic.Int64
		config.Now = func() time.Time { return time.Now().Add(time.Duration(elapsed.Load())) }
		idle := config.MaxInactivityLifetime
		return syntheticFixtureHooks{
			shiftScopes: map[credential.CredentialID]string{
				credential.CredentialID(info.CredentialID):         "fixture-shift-a",
				credential.CredentialID(info.ReadOnlyCredentialID): "fixture-shift-b",
			},
			start: func(sessions *authentication.Service) {
				go func() {
					scanner := bufio.NewScanner(input)
					for scanner.Scan() {
						command := scanner.Text()
						if command == "end-shift-a" {
							sessions.RevokeShiftSessions("fixture-shift-a")
							continue
						}
						if command == "advance-five-minutes" {
							elapsed.Add(int64(5 * time.Minute))
							continue
						}
						if command == "expire" {
							elapsed.Add(int64(idle))
							continue
						}
						err := lease.Transaction(ctx, func(tx *sql.Tx) error {
							if command == "seed-paid-default" {
								return seedBrowserFixtureChoices(ctx, tx)
							}
							if command == "seed-confirmed-line-move" {
								return seedBrowserFixtureConfirmedLineMove(ctx, tx, info.ActorID)
							}
							if command == "seed-confirmed-line-target-review" {
								return seedBrowserFixtureConfirmedLineTargetReview(ctx, tx, info.ActorID)
							}
							if command == "seed-confirmed-line-target-conflict" {
								return seedBrowserFixtureConfirmedLineTargetConflict(ctx, tx, info.ActorID)
							}
							var result sql.Result
							var err error
							switch command {
							case "catalog.price.modify", "catalog.read", "orders.table.manage", "orders.table.assign", "orders.draft.edit", "orders.confirmed_line.move":
								result, err = tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=(SELECT role_id FROM actors WHERE actor_id=?) AND permission_id=?`, info.ActorID, command)
							case "revoke":
								result, err = tx.ExecContext(ctx, `UPDATE actor_password_credentials SET state='revoked', revoked_at=?, generation=generation+1 WHERE credential_id=?`, time.Now().UTC().Format(time.RFC3339Nano), info.CredentialID)
							default:
								return ErrInvalidConfig
							}
							if err != nil {
								return err
							}
							if n, err := result.RowsAffected(); err != nil || n != 1 {
								return ErrInvalidConfig
							}
							return nil
						})
						if err != nil {
							return
						}
					}
				}()
			},
		}
	})
}

// seedBrowserFixtureConfirmedLineMove creates two confirmed synthetic accounts
// for the trusted Firefox flow. It is available only in the browserfixture
// build and does not ship as an HTTP operation or production setup path.
func seedBrowserFixtureConfirmedLineMove(ctx context.Context, tx *sql.Tx, actorID string) error {
	return seedBrowserFixtureConfirmedLineAccounts(ctx, tx, actorID, "Movimiento confirmado sintético", 2)
}

func seedBrowserFixtureConfirmedLineTargetReview(ctx context.Context, tx *sql.Tx, actorID string) error {
	return seedBrowserFixtureConfirmedLineAccounts(ctx, tx, actorID, "Revisión destino sintética", 3)
}

func seedBrowserFixtureConfirmedLineTargetConflict(ctx context.Context, tx *sql.Tx, actorID string) error {
	return seedBrowserFixtureConfirmedLineAccounts(ctx, tx, actorID, "Conflicto destino sintético", 3)
}

func seedBrowserFixtureConfirmedLineAccounts(ctx context.Context, tx *sql.Tx, actorID, productName string, count int) error {
	var productID catalog.ID
	var catalogProductName, currency string
	var productVersion int64
	var scale int
	if err := tx.QueryRowContext(ctx, `SELECT id,name,version,currency_code,currency_scale FROM products WHERE is_active=1 ORDER BY name,id LIMIT 1`).Scan(&productID, &catalogProductName, &productVersion, &currency, &scale); err != nil {
		return err
	}
	var roleID string
	if err := tx.QueryRowContext(ctx, `SELECT role_id FROM actors WHERE actor_id=? AND is_enabled=1`, actorID).Scan(&roleID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, roleID, "orders.confirmed_line.move"); err != nil {
		return err
	}
	confirmedAt := time.Now().UTC().Format(time.RFC3339Nano)
	for i := 0; i < count; i++ {
		accountID, err := catalog.NewID()
		if err != nil {
			return err
		}
		lineID, err := catalog.NewID()
		if err != nil {
			return err
		}
		quantity := int64(1 + i)
		lineTotal := quantity * 125
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_accounts(id,status,version,currency_code,currency_scale,opened_by,opened_at,modality_code,table_id) VALUES(?,'open',2,?,?,?,?,?,NULL)`, accountID, currency, scale, actorID, confirmedAt, "takeaway"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_draft_lines(id,account_id,product_id,product_version,product_name_snapshot,quantity,unit_price_minor,currency_code,currency_scale,line_total_minor,version,created_by,updated_by,created_at,updated_at,applied_options_json) VALUES(?,?,?,?,?,?,?,?,?,?,1,?,?,?,?,?)`, lineID, accountID, productID, productVersion, productName, quantity, 125, currency, scale, lineTotal, actorID, actorID, confirmedAt, confirmedAt, "[]"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_confirmations(account_id,confirmed_by,confirmed_at,account_version,total_minor,currency_code,currency_scale,modality_code) VALUES(?,?,?,2,?,?,?,?)`, accountID, actorID, confirmedAt, lineTotal, currency, scale, "takeaway"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_confirmation_lines(confirmation_account_id,line_id,product_id,product_name_snapshot,quantity,unit_price_minor,line_total_minor,currency_code,currency_scale,applied_options_json) VALUES(?,?,?,?,?,?,?,?,?,?)`, accountID, lineID, productID, productName, quantity, 125, lineTotal, currency, scale, "[]"); err != nil {
			return err
		}
	}
	return nil
}

// Browser fixture only: establish exact paid-default and optional choice
// state without exposing a control or test credential to normal builds.
func seedBrowserFixtureChoices(ctx context.Context, tx *sql.Tx) error {
	var productID catalog.ID
	if err := tx.QueryRowContext(ctx, `SELECT id FROM products WHERE name='Café de olla' AND is_active=1`).Scan(&productID); err != nil {
		return err
	}
	groupID, err := catalog.NewID()
	if err != nil {
		return err
	}
	optionID, err := catalog.NewID()
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO product_choice_groups(id,product_id,name,min_selections,max_selections,is_active,version) VALUES(?,?,?,0,1,1,1)`, groupID, productID, "Extra ficticio"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO product_choice_options(id,group_id,name,price_delta_minor,is_active,is_default,version) VALUES(?,?,?,?,1,1,1)`, optionID, groupID, "Leche", 500); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE products SET version=version+1 WHERE id=?`, productID)
	return err
}
