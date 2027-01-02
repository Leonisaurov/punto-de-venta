//go:build browserfixture

package app

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/orderservice"
)

// RunBrowserFixture accepts only destructive test scenarios on an ephemeral
// two-identity fixture. No HTTP endpoint or controls ship in normal builds.
func (application *Application) RunBrowserFixture(ctx context.Context, ready func(SyntheticInfo) error, input io.Reader, ownerPassword string) error {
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
				currency, _ := money.NewCurrency("MXN", 2)
				orders, _ := orderservice.New(lease, sessions, currency)
				var preparationProducerToken authentication.SessionToken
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
							fixtureAck("fixture:session-expiry-advanced")
							continue
						}
						if command == "seed-preparation-workspace" {
							if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
								return seedBrowserFixturePreparation(ctx, tx, info.ActorID, info.ReadOnlyCredentialID)
							}); err != nil {
								fixtureAck("fixture:preparation-config-failed")
								return
							}
							fixtureAck("fixture:preparation-configured")
							continue
						}
						if command == "confirm-preparation-order" || command == "confirm-preparation-order-replay" || strings.HasPrefix(command, "confirm-preparation-order-extra-") {
							if preparationProducerToken == "" {
								var loginErr error
								preparationProducerToken, loginErr = sessions.Login(ctx, credential.CredentialID(info.CredentialID), ownerPassword, authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
								if loginErr != nil {
									fixtureAck("fixture:preparation-producer-login-failed")
									return
								}
							}
							token := preparationProducerToken
							account, serviceErr := orders.OpenAccount(ctx, token, "browser-preparation-open-"+command)
							if serviceErr == nil {
								var changed orderservice.MutationResult
								changed, serviceErr = orders.SetAccountModality(ctx, token, orderservice.SetAccountModalityCommand{Key: "browser-preparation-modality-" + command, AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: orderservice.ModalityTakeaway})
								if serviceErr == nil {
									var productID, groupID, optionID string
									var productVersion int64
									serviceErr = lease.Transaction(ctx, func(tx *sql.Tx) error {
										if e := tx.QueryRowContext(ctx, `SELECT id,version FROM products WHERE is_active=1 ORDER BY name,id LIMIT 1`).Scan(&productID, &productVersion); e != nil {
											return e
										}
										return tx.QueryRowContext(ctx, `SELECT g.id,o.id FROM product_choice_groups g JOIN product_choice_options o ON o.group_id=g.id WHERE g.product_id=? AND g.name='Preparación de estación' AND g.is_active=1 AND o.name='Sin cebolla' AND o.is_active=1`, productID).Scan(&groupID, &optionID)
									})
									if serviceErr == nil {
										var added orderservice.MutationResult
										added, serviceErr = orders.AddDraftLine(ctx, token, orderservice.AddDraftLineCommand{Key: "browser-preparation-line-" + command, AccountID: account.ID.String(), ExpectedAccountVersion: changed.AccountVersion, ProductID: productID, ExpectedProductVersion: productVersion, Quantity: 2, Selections: []orderservice.ChoiceSelection{{GroupID: groupID, OptionIDs: []string{optionID}}}})
										if serviceErr == nil {
											serviceErr = orders.ConfirmDraft(ctx, token, account.ID.String(), added.AccountVersion, "browser-preparation-confirm-"+command)
											if serviceErr == nil && command == "confirm-preparation-order-replay" {
												serviceErr = orders.ConfirmDraft(ctx, token, account.ID.String(), added.AccountVersion, "browser-preparation-confirm-"+command)
											}
										}
									}
								}
							}
							if serviceErr != nil {
								fixtureAck("fixture:preparation-producer-failed: " + serviceErr.Error())
								return
							}
							fixtureAck("fixture:preparation-order-confirmed")
							continue
						}
						if command == "seed-preparation-pagination" {
							var loginErr error
							preparationProducerToken, loginErr = sessions.Login(ctx, credential.CredentialID(info.CredentialID), ownerPassword, authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
							if loginErr != nil {
								fixtureAck("fixture:preparation-pagination-login-failed")
								return
							}
							var productID string
							var productVersion int64
							if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
								return tx.QueryRowContext(ctx, `SELECT id,version FROM products WHERE is_active=1 ORDER BY name,id LIMIT 1`).Scan(&productID, &productVersion)
							}); err != nil {
								fixtureAck("fixture:preparation-pagination-product-failed")
								return
							}
							for i := 0; i < 51; i++ {
								suffix := fmt.Sprintf("%02d", i)
								key := "browser-preparation-page-" + suffix
								account, err := orders.OpenAccount(ctx, preparationProducerToken, key+"-open")
								if err == nil {
									var changed orderservice.MutationResult
									changed, err = orders.SetAccountModality(ctx, preparationProducerToken, orderservice.SetAccountModalityCommand{Key: key + "-mode", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: orderservice.ModalityDineIn})
									if err == nil {
										var added orderservice.MutationResult
										added, err = orders.AddDraftLine(ctx, preparationProducerToken, orderservice.AddDraftLineCommand{Key: key + "-line", AccountID: account.ID.String(), ExpectedAccountVersion: changed.AccountVersion, ProductID: productID, ExpectedProductVersion: productVersion, Quantity: 1})
										if err == nil {
											err = orders.ConfirmDraft(ctx, preparationProducerToken, account.ID.String(), added.AccountVersion, key+"-confirm")
										}
										if err == nil {
											var taskID string
											err = lease.Transaction(ctx, func(tx *sql.Tx) error {
												return tx.QueryRowContext(ctx, `SELECT id FROM order_preparation_tasks WHERE line_id=?`, added.Line.ID).Scan(&taskID)
											})
											if err == nil {
												_, err = orders.AdvancePreparationTask(ctx, preparationProducerToken, key+"-start", taskID, 1, "in_progress")
											}
										}
									}
								}
								if err != nil {
									fixtureAck("fixture:preparation-pagination-seed-failed: " + err.Error())
									return
								}
							}
							fixtureAck("fixture:preparation-pagination-seeded")
							continue
						}
						if command == "revoke-station-only-preparation-read" {
							err := lease.Transaction(ctx, func(tx *sql.Tx) error {
								_, e := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=(SELECT a.role_id FROM actors a JOIN actor_password_credentials c ON c.actor_id=a.actor_id WHERE c.credential_id=?) AND permission_id=?`, info.ReadOnlyCredentialID, authorization.PermissionOrdersPreparationRead)
								return e
							})
							if err != nil {
								fixtureAck("fixture:preparation-revoke-failed")
								return
							}
							fixtureAck("fixture:preparation-access-revoked")
							continue
						}
						if command == "revoke-station-only-preparation-work" || command == "restore-station-only-preparation-work" {
							err := lease.Transaction(ctx, func(tx *sql.Tx) error {
								if command == "revoke-station-only-preparation-work" {
									_, e := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=(SELECT a.role_id FROM actors a JOIN actor_password_credentials c ON c.actor_id=a.actor_id WHERE c.credential_id=?) AND permission_id=?`, info.ReadOnlyCredentialID, authorization.PermissionOrdersPreparationWork)
									return e
								}
								_, e := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_permission_grants(role_id,permission_id) SELECT a.role_id,? FROM actors a JOIN actor_password_credentials c ON c.actor_id=a.actor_id WHERE c.credential_id=?`, authorization.PermissionOrdersPreparationWork, info.ReadOnlyCredentialID)
								return e
							})
							if err != nil {
								fixtureAck("fixture:preparation-work-permission-change-failed")
								return
							}
							fixtureAck("fixture:preparation-work-permission-changed")
							continue
						}
						if command == "revoke-station-only-cocina-membership" || command == "restore-station-only-cocina-membership" {
							err := lease.Transaction(ctx, func(tx *sql.Tx) error {
								active := 0
								if command == "restore-station-only-cocina-membership" {
									active = 1
								}
								_, e := tx.ExecContext(ctx, `UPDATE preparation_station_memberships SET active=?,version=version+1,updated_at=? WHERE actor_id=(SELECT a.actor_id FROM actors a JOIN actor_password_credentials c ON c.actor_id=a.actor_id WHERE c.credential_id=?) AND station_id=(SELECT id FROM preparation_stations WHERE station_code='cocina')`, active, time.Now().UTC().Format(time.RFC3339Nano), info.ReadOnlyCredentialID)
								return e
							})
							if err != nil {
								fixtureAck("fixture:preparation-membership-change-failed")
								return
							}
							fixtureAck("fixture:preparation-membership-changed")
							continue
						}
						if command == "verify-preparation-producer" {
							var tasks, assigned, audit, outbox, rounds int
							verifyErr := lease.Transaction(ctx, func(tx *sql.Tx) error {
								for _, check := range []struct {
									query  string
									target *int
								}{
									{`SELECT count(*) FROM order_preparation_tasks`, &tasks},
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_assigned'`, &assigned},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_assigned'`, &audit},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_assigned'`, &outbox},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.round_created'`, &rounds},
								} {
									if err := tx.QueryRowContext(ctx, check.query).Scan(check.target); err != nil {
										return err
									}
								}
								if tasks != 2 || assigned != 2 || audit != 2 || outbox != 2 || rounds != 2 {
									return ErrInvalidConfig
								}
								return nil
							})
							if verifyErr != nil {
								fixtureAck("fixture:preparation-producer-verification-failed")
								return
							}
							fixtureAck("fixture:preparation-producer-verified")
							continue
						}
						if command == "verify-preparation-expanded-producer" {
							var tasks, assigned, audit, outbox, rounds int
							verifyErr := lease.Transaction(ctx, func(tx *sql.Tx) error {
								checks := []struct {
									query  string
									target *int
								}{
									{`SELECT count(*) FROM order_preparation_tasks`, &tasks},
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_assigned'`, &assigned},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_assigned'`, &audit},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_assigned'`, &outbox},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.round_created'`, &rounds},
								}
								for _, check := range checks {
									if err := tx.QueryRowContext(ctx, check.query).Scan(check.target); err != nil {
										return err
									}
								}
								if tasks != 4 || assigned != 4 || audit != 4 || outbox != 4 || rounds != 4 {
									return ErrInvalidConfig
								}
								return nil
							})
							if verifyErr != nil {
								fixtureAck("fixture:preparation-expanded-producer-verification-failed")
								return
							}
							fixtureAck("fixture:preparation-expanded-producer-verified")
							continue
						}
						if command == "verify-preparation-transitions" {
							var startedEvents, preparedEvents, startedAudit, preparedAudit, startedOutbox, preparedOutbox int
							verifyErr := lease.Transaction(ctx, func(tx *sql.Tx) error {
								checks := []struct {
									query  string
									target *int
								}{
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_started'`, &startedEvents},
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_prepared'`, &preparedEvents},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_started'`, &startedAudit},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_prepared'`, &preparedAudit},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_started'`, &startedOutbox},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_prepared'`, &preparedOutbox},
								}
								for _, check := range checks {
									if err := tx.QueryRowContext(ctx, check.query).Scan(check.target); err != nil {
										return err
									}
								}
								if startedEvents != 2 || preparedEvents != 2 || startedAudit != 2 || preparedAudit != 2 || startedOutbox != 2 || preparedOutbox != 2 {
									return ErrInvalidConfig
								}
								return nil
							})
							if verifyErr != nil {
								fixtureAck("fixture:preparation-transition-verification-failed")
								return
							}
							fixtureAck("fixture:preparation-transitions-verified")
							continue
						}
						if command == "verify-preparation-final-counts" {
							var startedEvents, preparedEvents, startedAudit, preparedAudit, startedOutbox, preparedOutbox int
							verifyErr := lease.Transaction(ctx, func(tx *sql.Tx) error {
								checks := []struct {
									query  string
									target *int
								}{
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_started'`, &startedEvents},
									{`SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_prepared'`, &preparedEvents},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_started'`, &startedAudit},
									{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_prepared'`, &preparedAudit},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_started'`, &startedOutbox},
									{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_prepared'`, &preparedOutbox},
								}
								for _, check := range checks {
									if err := tx.QueryRowContext(ctx, check.query).Scan(check.target); err != nil {
										return err
									}
								}
								if startedEvents != 4 || startedAudit != 4 || startedOutbox != 4 || preparedEvents != 3 || preparedAudit != 3 || preparedOutbox != 3 {
									return ErrInvalidConfig
								}
								return nil
							})
							if verifyErr != nil {
								fixtureAck("fixture:preparation-final-counts-verification-failed")
								return
							}
							fixtureAck("fixture:preparation-final-counts-verified")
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
							_, _ = io.WriteString(os.Stderr, "synthetic browser fixture command failed\n")
							return
						}
						fixtureAck("fixture:command-complete")
					}
				}()
			},
		}
	})
}

// seedBrowserFixturePreparation creates one explicitly routed synthetic task
// and grants one fixture actor separate read/work permission plus station
// membership. It is available only in the browserfixture build.
func fixtureAck(value string) { _, _ = io.WriteString(os.Stderr, value+"\n") }

func seedBrowserFixturePreparation(ctx context.Context, tx *sql.Tx, ownerID, stationOnlyID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var ownerRole, stationRole, stationActorID, productID string
	if err := tx.QueryRowContext(ctx, `SELECT role_id FROM actors WHERE actor_id=? AND is_enabled=1`, ownerID).Scan(&ownerRole); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT a.role_id,a.actor_id FROM actors a JOIN actor_password_credentials c ON c.actor_id=a.actor_id WHERE c.credential_id=?`, stationOnlyID).Scan(&stationRole, &stationActorID); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM products WHERE is_active=1 ORDER BY name,id LIMIT 1`).Scan(&productID); err != nil {
		return err
	}
	for _, permission := range []authorization.Permission{authorization.PermissionOrdersPreparationRead, authorization.PermissionOrdersPreparationWork, authorization.PermissionOrdersDraftEdit, authorization.PermissionOrdersConfirm} {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, ownerRole, permission); err != nil {
			return err
		}
	}
	for _, permission := range []authorization.Permission{authorization.PermissionOrdersPreparationRead, authorization.PermissionOrdersPreparationWork} {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, stationRole, permission); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, stationRole, authorization.PermissionCatalogRead); err != nil {
		return err
	}
	stationIDs := make(map[string]string)
	for _, item := range []struct{ code, name string }{{"cocina", "Cocina"}, {"bar", "Bar"}, {"meseros", "Meseros"}} {
		id, err := catalog.NewID()
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO preparation_stations(id,station_code,name,status,version,created_at) VALUES(?,?,?,'active',1,?)`, id, item.code, item.name, now); err != nil {
			return err
		}
		stationIDs[item.code] = id.String()
		if _, err = tx.ExecContext(ctx, `INSERT INTO preparation_station_memberships(station_id,actor_id,active,version,created_at,updated_at) VALUES(?,?,1,1,?,?)`, id, ownerID, now, now); err != nil {
			return err
		}
	}
	for _, code := range []string{"cocina", "bar"} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO preparation_station_memberships(station_id,actor_id,active,version,created_at,updated_at) VALUES(?,?,1,1,?,?)`, stationIDs[code], stationActorID, now, now); err != nil {
			return err
		}
	}
	groupID, err := catalog.NewID()
	if err != nil {
		return err
	}
	optionID, err := catalog.NewID()
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO product_choice_groups(id,product_id,name,min_selections,max_selections,is_active,version) VALUES(?,?,?,0,1,1,1)`, groupID, productID, "Preparación de estación"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO product_choice_options(id,group_id,name,price_delta_minor,is_active,is_default,version) VALUES(?,?,?,0,1,0,1)`, optionID, groupID, "Sin cebolla"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO product_preparation_routes(product_id,station_id,step_code,work_mode,version) VALUES(?,?,'kitchen','shared',1)`, productID, stationIDs["cocina"])
	return err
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
