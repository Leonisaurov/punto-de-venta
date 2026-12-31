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
							var result sql.Result
							var err error
							switch command {
							case "catalog.price.modify", "catalog.read":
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
