package orderservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func TestIndependentTransferResultAndAggregateStream(t *testing.T) {
	f := newOrderFixture(t, 4200, 0)
	f.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, s *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		source, err := s.OpenAccount(ctx, tokenA, "audit-source")
		if err != nil {
			return err
		}
		added, err := s.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "audit-line", AccountID: source.ID.String(), ExpectedAccountVersion: 1, ProductID: f.productID.String(), ExpectedProductVersion: 1, Quantity: 2})
		if err != nil {
			return err
		}
		line := added.Line.ID
		splitCommand := SplitAccountCommand{Key: "audit-split", SourceAccountID: source.ID.String(), ExpectedSourceVersion: 2, LineIDs: []string{line.String()}}
		split, err := s.SplitDraftLines(ctx, tokenA, splitCommand)
		if err != nil {
			return err
		}
		dst := split.RelatedAccounts[0].ID
		actual, err := s.ReadAccount(ctx, tokenA, dst.String())
		if err != nil {
			return err
		}
		// The result claimed to be the moved line must locate it at the same
		// account as the committed readback. Capture both before asserting.
		splitCorrect := split.MovedLines[0].AccountID == dst && actual.Lines[0].AccountID == dst && split.TransferID != "" && split.AccountID == source.ID
		splitReplay, err := s.SplitDraftLines(ctx, tokenA, splitCommand)
		if err != nil || splitReplay.TransferID != split.TransferID || len(splitReplay.MovedLines) != 1 || splitReplay.MovedLines[0].AccountID != dst {
			return fmt.Errorf("split exact replay changed identity/result: %+v err=%v", splitReplay, err)
		}
		splitReconcile, err := s.ReconcileMutation(ctx, tokenA, ReconcileCommand{Operation: "account.draft.split", Key: splitCommand.Key, SourceAccountID: splitCommand.SourceAccountID, ExpectedAccountVersion: splitCommand.ExpectedSourceVersion, LineIDs: splitCommand.LineIDs})
		var splitRecovered MutationResult
		if err != nil || !splitReconcile.Confirmed || decodeMutationResult(string(splitReconcile.Result), &splitRecovered) != nil || splitRecovered.TransferID != split.TransferID || splitRecovered.MovedLines[0].AccountID != dst {
			return fmt.Errorf("split reconcile confirmed=%v recovered=%+v err=%v", splitReconcile.Confirmed, splitRecovered, err)
		}
		listVersions := func(id catalog.ID) ([]int64, error) {
			var out []int64
			err := lease.Transaction(ctx, func(tx *sql.Tx) error {
				rows, e := tx.QueryContext(ctx, `SELECT aggregate_version FROM outbox_events WHERE aggregate_type='account' AND aggregate_id=? ORDER BY aggregate_version`, id)
				if e != nil {
					return e
				}
				defer rows.Close()
				for rows.Next() {
					var v int64
					if e := rows.Scan(&v); e != nil {
						return e
					}
					out = append(out, v)
				}
				return rows.Err()
			})
			return out, err
		}
		checkTransferEvent := func(id catalog.ID, event string, version, total, beforeSource, beforeDestination int64, lineAccountID catalog.ID, transferID catalog.ID) error {
			return lease.Transaction(ctx, func(tx *sql.Tx) error {
				var aggregateVersion int64
				var payload string
				if err := tx.QueryRowContext(ctx, `SELECT aggregate_version,payload_json FROM outbox_events WHERE aggregate_type='account' AND aggregate_id=? AND event_type=?`, id, event).Scan(&aggregateVersion, &payload); err != nil {
					return err
				}
				var wire struct {
					Previous transferEventPrevious `json:"previous"`
					Result   MutationResult        `json:"result"`
				}
				if err := json.Unmarshal([]byte(payload), &wire); err != nil {
					return err
				}
				if aggregateVersion != version || wire.Result.TransferID != transferID || wire.Result.AccountID != id || wire.Result.AccountVersion != version || wire.Result.TotalMinor != total || len(wire.Result.MovedLines) != 1 || wire.Result.MovedLines[0].AccountID != lineAccountID || wire.Previous.TransferID != transferID || wire.Previous.Source.Total != beforeSource || wire.Previous.Destination.Total != beforeDestination {
					return fmt.Errorf("event %s/%s version=%d result=%+v previous=%+v", id, event, aggregateVersion, wire.Result, wire.Previous)
				}
				return nil
			})
		}
		sv, err := listVersions(source.ID)
		if err != nil {
			return err
		}
		dv, err := listVersions(dst)
		if err != nil {
			return err
		}
		if err := checkTransferEvent(source.ID, "orders.account.draft_split", 3, 0, 8400, 0, dst, split.TransferID); err != nil {
			return err
		}
		if err := checkTransferEvent(dst, "orders.account.draft_split_received", 1, 8400, 8400, 0, dst, split.TransferID); err != nil {
			return err
		}
		t.Logf("split: result_line_at_destination=%v committed_line_at_destination=%v source_event_versions=%v destination_event_versions=%v destination_version=%d", split.MovedLines[0].AccountID == dst, actual.Lines[0].AccountID == dst, sv, dv, actual.Account.Version)
		joinCommand := JoinAccountsCommand{Key: "audit-join", SourceAccountID: dst.String(), DestinationAccountID: source.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 3}
		joined, err := s.JoinDraftAccounts(ctx, tokenB, joinCommand)
		if err != nil {
			return err
		}
		final, err := s.ReadAccount(ctx, tokenA, source.ID.String())
		if err != nil {
			return err
		}
		closed, err := s.ReadAccount(ctx, tokenA, dst.String())
		if err != nil {
			return err
		}
		sv, err = listVersions(source.ID)
		if err != nil {
			return err
		}
		dv, err = listVersions(dst)
		if err != nil {
			return err
		}
		if err := checkTransferEvent(dst, "orders.account.draft_joined", 2, 0, 8400, 0, source.ID, joined.TransferID); err != nil {
			return err
		}
		if err := checkTransferEvent(source.ID, "orders.account.draft_join_received", 4, 8400, 8400, 0, source.ID, joined.TransferID); err != nil {
			return err
		}
		t.Logf("join: result_line_at_destination=%v committed_line_at_destination=%v destination_event_versions=%v joined_source_event_versions=%v joined_source_version=%d status=%s exact_total=%d", joined.MovedLines[0].AccountID == source.ID, final.Lines[0].AccountID == source.ID, sv, dv, closed.Account.Version, closed.Account.Status, final.TotalMinor)
		joinReplay, replayErr := s.JoinDraftAccounts(ctx, tokenB, joinCommand)
		joinReconcile, reconcileErr := s.ReconcileMutation(ctx, tokenB, ReconcileCommand{Operation: "account.draft.join", Key: joinCommand.Key, SourceAccountID: joinCommand.SourceAccountID, DestinationAccountID: joinCommand.DestinationAccountID, ExpectedAccountVersion: joinCommand.ExpectedSourceVersion, ExpectedDestinationVersion: joinCommand.ExpectedDestinationVersion})
		var joinRecovered MutationResult
		if reconcileErr == nil && joinReconcile.Confirmed {
			reconcileErr = decodeMutationResult(string(joinReconcile.Result), &joinRecovered)
		}
		if !splitCorrect || joined.TransferID == "" || joined.MovedLines[0].AccountID != source.ID || replayErr != nil || joinReplay.TransferID != joined.TransferID || len(joinReplay.MovedLines) != 1 || joinReplay.MovedLines[0].AccountID != source.ID || reconcileErr != nil || !joinReconcile.Confirmed || joinRecovered.TransferID != joined.TransferID || len(dv) != 2 || dv[0] != 1 || dv[1] != 2 || len(sv) != 4 || sv[3] != 4 || closed.Account.Status != "joined" || final.TotalMinor != 8400 {
			return fmt.Errorf("transfer response or per-account event stream is inconsistent with committed state")
		}
		return nil
	})
}

func TestDraftJoinOverflowRollsBackBothAccountAggregates(t *testing.T) {
	price := int64(^uint64(0)>>1)/2 + 1
	f := newOrderFixture(t, price, 0)
	f.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, s *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		source, err := s.OpenAccount(ctx, tokenA, "overflow-source-open")
		if err != nil {
			return err
		}
		destination, err := s.OpenAccount(ctx, tokenB, "overflow-destination-open")
		if err != nil {
			return err
		}
		if _, err := s.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "overflow-source-add", AccountID: source.ID.String(), ExpectedAccountVersion: 1, ProductID: f.productID.String(), ExpectedProductVersion: 1, Quantity: 1}); err != nil {
			return err
		}
		if _, err := s.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "overflow-destination-add", AccountID: destination.ID.String(), ExpectedAccountVersion: 1, ProductID: f.productID.String(), ExpectedProductVersion: 1, Quantity: 1}); err != nil {
			return err
		}
		if _, err := s.JoinDraftAccounts(ctx, tokenA, JoinAccountsCommand{Key: "overflow-join", SourceAccountID: source.ID.String(), DestinationAccountID: destination.ID.String(), ExpectedSourceVersion: 2, ExpectedDestinationVersion: 2}); err != ErrAmountOverflow {
			return fmt.Errorf("overflowing join error=%v", err)
		}
		sourceView, err := s.ReadAccount(ctx, tokenA, source.ID.String())
		if err != nil || sourceView.Account.Version != 2 || sourceView.TotalMinor != price || len(sourceView.Lines) != 1 {
			return fmt.Errorf("overflow rollback source=%+v err=%v", sourceView, err)
		}
		destinationView, err := s.ReadAccount(ctx, tokenB, destination.ID.String())
		if err != nil || destinationView.Account.Version != 2 || destinationView.TotalMinor != price || len(destinationView.Lines) != 1 {
			return fmt.Errorf("overflow rollback destination=%+v err=%v", destinationView, err)
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var closures, joins int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_account_closures WHERE source_account_id=?`, source.ID).Scan(&closures); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE event_type IN ('orders.account.draft_joined','orders.account.draft_join_received')`).Scan(&joins); err != nil {
				return err
			}
			if closures != 0 || joins != 0 {
				return fmt.Errorf("overflow rollback closures=%d join events=%d", closures, joins)
			}
			return nil
		})
	})
}
