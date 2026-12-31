package orderservice

import (
	"context"
	"fmt"
	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"testing"
)

// Reuse the existing encrypted fixture to respect the intentional
// process-wide limit of tracked installation scopes (16).
func verifyIndependentOrdersWorkspace(t *testing.T, ctx context.Context, s *Service, a, b authentication.SessionToken, table DiningTable, acct Account) error {
	// Verify both committed arrangements, then overlap reads and mutations.
	checks := 0
	verify := func() error {
		snap, err := s.ReadWorkspace(ctx, a)
		if err != nil {
			return err
		}
		counts := make(map[catalog.ID]int)
		for _, view := range snap.Accounts {
			if view.Account.TableID != nil {
				counts[*view.Account.TableID]++
			}
		}
		for _, row := range snap.Tables {
			if row.OpenAccounts != counts[row.ID] {
				return fmt.Errorf("incoherent snapshot assigned=%d occupancy=%d", counts[row.ID], row.OpenAccounts)
			}
			delete(counts, row.ID)
		}
		if len(counts) != 0 {
			return fmt.Errorf("assigned account refers to absent table")
		}

		checks++
		return nil
	}
	if err := verify(); err != nil {
		return err
	}
	_, err := s.AssignAccountTable(ctx, b, AssignAccountTableCommand{Key: "audit-assign-first", AccountID: acct.ID.String(), ExpectedAccountVersion: 1, TableID: table.ID.String()})
	if err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-started
		for i := 0; i < 12; i++ {
			id := ""
			if i%2 == 1 {
				id = table.ID.String()
			}
			_, err := s.AssignAccountTable(ctx, b, AssignAccountTableCommand{Key: fmt.Sprintf("audit-assign-%d", i), AccountID: acct.ID.String(), ExpectedAccountVersion: int64(2 + i), TableID: id})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	close(started)
	var readErr error
	for i := 0; i < 24; i++ {
		if err := verify(); err != nil {
			readErr = err
			break
		}
	}
	if err := <-done; err != nil {
		return err
	}
	if readErr != nil {
		return readErr
	}
	if err := verify(); err != nil {
		return err
	}
	t.Logf("coherent workspace snapshots=%d, concurrent operator changes=12", checks)
	return nil
}
