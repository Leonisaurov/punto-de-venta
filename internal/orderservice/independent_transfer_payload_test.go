package orderservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func TestIndependentTransferPayloadCounterparty(t *testing.T) {
	f := newOrderFixture(t, 4200, 0)
	f.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, s *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		source, err := s.OpenAccount(ctx, tokenA, "payload-open")
		if err != nil {
			return err
		}
		first, err := s.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "payload-line-one", AccountID: source.ID.String(), ExpectedAccountVersion: 1, ProductID: f.productID.String(), ExpectedProductVersion: 1, Quantity: 2})
		if err != nil {
			return err
		}
		second, err := s.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "payload-line-two", AccountID: source.ID.String(), ExpectedAccountVersion: 2, ProductID: f.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		lineIDs := []string{first.Line.ID.String(), second.Line.ID.String()}
		oldRows, err := accountEventPayloads(ctx, lease, source.ID)
		if err != nil {
			return err
		}

		splitCommand := SplitAccountCommand{Key: "payload-split", SourceAccountID: source.ID.String(), ExpectedSourceVersion: 3, LineIDs: lineIDs}
		split, err := s.SplitDraftLines(ctx, tokenA, splitCommand)
		if err != nil {
			return err
		}
		destination := split.RelatedAccounts[0].ID
		if err := assertTransferPayload(ctx, lease, "orders.account.draft_split", source.ID, destination, split.TransferID, 0, 12_600, 2); err != nil {
			return err
		}
		if err := assertTransferPayload(ctx, lease, "orders.account.draft_split_received", destination, source.ID, split.TransferID, 12_600, 0, 2); err != nil {
			return err
		}

		reconcile, err := s.ReconcileMutation(ctx, tokenA, ReconcileCommand{Operation: "account.draft.split", Key: splitCommand.Key, SourceAccountID: splitCommand.SourceAccountID, ExpectedAccountVersion: splitCommand.ExpectedSourceVersion, LineIDs: splitCommand.LineIDs})
		if err != nil || !reconcile.Confirmed {
			return fmt.Errorf("split exact reconcile = %+v, %v", reconcile, err)
		}
		replay, err := s.SplitDraftLines(ctx, tokenA, splitCommand)
		if err != nil || replay.TransferID != split.TransferID || len(replay.MovedLines) != 2 || replay.MovedLines[0].AccountID != destination || replay.MovedLines[1].AccountID != destination {
			return fmt.Errorf("split replay changed transfer result: %+v, %v", replay, err)
		}
		if err := assertTransferEventCounts(ctx, lease, 1, 0); err != nil {
			return err
		}

		joinCommand := JoinAccountsCommand{Key: "payload-join", SourceAccountID: destination.String(), DestinationAccountID: source.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 4}
		joined, err := s.JoinDraftAccounts(ctx, tokenB, joinCommand)
		if err != nil {
			return err
		}
		if err := assertTransferPayload(ctx, lease, "orders.account.draft_joined", destination, source.ID, joined.TransferID, 0, 12_600, 2); err != nil {
			return err
		}
		if err := assertTransferPayload(ctx, lease, "orders.account.draft_join_received", source.ID, destination, joined.TransferID, 12_600, 0, 2); err != nil {
			return err
		}

		joinReconcile, err := s.ReconcileMutation(ctx, tokenB, ReconcileCommand{Operation: "account.draft.join", Key: joinCommand.Key, SourceAccountID: joinCommand.SourceAccountID, DestinationAccountID: joinCommand.DestinationAccountID, ExpectedAccountVersion: joinCommand.ExpectedSourceVersion, ExpectedDestinationVersion: joinCommand.ExpectedDestinationVersion})
		if err != nil || !joinReconcile.Confirmed {
			return fmt.Errorf("join exact reconcile = %+v, %v", joinReconcile, err)
		}
		joinReplay, err := s.JoinDraftAccounts(ctx, tokenB, joinCommand)
		if err != nil || joinReplay.TransferID != joined.TransferID || len(joinReplay.MovedLines) != 2 || joinReplay.MovedLines[0].AccountID != source.ID || joinReplay.MovedLines[1].AccountID != source.ID {
			return fmt.Errorf("join replay changed transfer result: %+v, %v", joinReplay, err)
		}
		if err := assertTransferEventCounts(ctx, lease, 1, 1); err != nil {
			return err
		}
		return assertHistoricalEventPayloadsUnchanged(ctx, lease, oldRows)
	})
}

type savedOutboxPayload struct {
	ID      string
	Payload string
}

func accountEventPayloads(ctx context.Context, lease *keycustody.StoreLease, accountID catalog.ID) ([]savedOutboxPayload, error) {
	var saved []savedOutboxPayload
	err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,payload_json FROM outbox_events WHERE aggregate_type='account' AND aggregate_id=? ORDER BY aggregate_version`, accountID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row savedOutboxPayload
			if err := rows.Scan(&row.ID, &row.Payload); err != nil {
				return err
			}
			saved = append(saved, row)
		}
		return rows.Err()
	})
	return saved, err
}

func assertTransferPayload(ctx context.Context, lease *keycustody.StoreLease, event string, currentID, counterpartyID, transferID catalog.ID, currentTotal, counterpartyTotal int64, lines int) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		var raw, auditRaw string
		var aggregateVersion int64
		if err := tx.QueryRowContext(ctx, `SELECT o.aggregate_version,o.payload_json,a.details_json FROM outbox_events o JOIN audit_records a ON a.action=o.event_type AND a.entity_type=o.aggregate_type AND a.entity_id=o.aggregate_id AND a.occurred_at=o.occurred_at WHERE o.event_type=? AND o.aggregate_id=?`, event, currentID).Scan(&aggregateVersion, &raw, &auditRaw); err != nil {
			return err
		}
		var payload struct {
			Previous transferEventPrevious `json:"previous"`
			Result   MutationResult        `json:"result"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return err
		}
		var audit struct {
			Previous transferEventPrevious `json:"previous"`
			Result   MutationResult        `json:"result"`
		}
		if err := json.Unmarshal([]byte(auditRaw), &audit); err != nil {
			return err
		}
		if !reflect.DeepEqual(payload.Previous, audit.Previous) || !reflect.DeepEqual(payload.Result, audit.Result) {
			return fmt.Errorf("%s audit and outbox snapshots differ", event)
		}
		if payload.Result.TransferID != transferID || payload.Previous.TransferID != transferID {
			return fmt.Errorf("%s has inconsistent transfer correlation", event)
		}
		if aggregateVersion != payload.Result.AccountVersion || payload.Result.AccountID != currentID || payload.Result.Account == nil || payload.Result.Account.ID != currentID || len(payload.Result.RelatedAccounts) != 1 || payload.Result.RelatedAccounts[0].ID != counterpartyID {
			return fmt.Errorf("%s result current/counterparty identities are inconsistent", event)
		}
		if len(payload.Result.MovedLines) != lines || len(payload.Previous.MovedLines) != lines || len(payload.Previous.MovedLinesAfter) != lines {
			return fmt.Errorf("%s moved line snapshots have wrong cardinality", event)
		}
		for i := 0; i < lines; i++ {
			if payload.Result.MovedLines[i].AccountID != payload.Previous.DestinationAfter.Account.ID || payload.Previous.MovedLinesAfter[i].AccountID != payload.Previous.DestinationAfter.Account.ID {
				return fmt.Errorf("%s resulting line %d has wrong account", event, i)
			}
		}
		if payload.Previous.Source.Account.ID == currentID {
			if payload.Previous.SourceAfter.Account.ID != currentID || payload.Previous.DestinationAfter.Account.ID != counterpartyID {
				return fmt.Errorf("%s source/destination after snapshot IDs disagree", event)
			}
			if len(payload.Previous.Source.Lines)+len(payload.Previous.Destination.Lines) != lines {
				return fmt.Errorf("%s source/destination before line snapshots are incomplete", event)
			}
			if payload.Previous.SourceAfter.Total != currentTotal || payload.Previous.DestinationAfter.Total != counterpartyTotal {
				return fmt.Errorf("%s source/destination after totals disagree", event)
			}
			if len(payload.Previous.SourceAfter.Lines)+len(payload.Previous.DestinationAfter.Lines) != lines {
				return fmt.Errorf("%s source/destination after line snapshots are incomplete", event)
			}
		} else if payload.Previous.Destination.Account.ID == currentID {
			if payload.Previous.DestinationAfter.Account.ID != currentID || payload.Previous.SourceAfter.Account.ID != counterpartyID {
				return fmt.Errorf("%s destination/source after snapshot IDs disagree", event)
			}
			if len(payload.Previous.Source.Lines)+len(payload.Previous.Destination.Lines) != lines {
				return fmt.Errorf("%s source/destination before line snapshots are incomplete", event)
			}
			if payload.Previous.DestinationAfter.Total != currentTotal || payload.Previous.SourceAfter.Total != counterpartyTotal {
				return fmt.Errorf("%s destination/source after totals disagree", event)
			}
			if len(payload.Previous.DestinationAfter.Lines)+len(payload.Previous.SourceAfter.Lines) != lines {
				return fmt.Errorf("%s destination/source after line snapshots are incomplete", event)
			}
		} else {
			return fmt.Errorf("%s current aggregate is missing from before snapshot", event)
		}
		return nil
	})
}

func assertTransferEventCounts(ctx context.Context, lease *keycustody.StoreLease, splits, joins int64) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		var gotSplits, gotJoins int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE event_type IN ('orders.account.draft_split','orders.account.draft_split_received')`).Scan(&gotSplits); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE event_type IN ('orders.account.draft_joined','orders.account.draft_join_received')`).Scan(&gotJoins); err != nil {
			return err
		}
		if gotSplits != splits*2 || gotJoins != joins*2 {
			return fmt.Errorf("transfer replay duplicated events: split=%d join=%d", gotSplits, gotJoins)
		}
		return nil
	})
}

func assertHistoricalEventPayloadsUnchanged(ctx context.Context, lease *keycustody.StoreLease, expected []savedOutboxPayload) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		for _, old := range expected {
			var got string
			if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM outbox_events WHERE id=?`, old.ID).Scan(&got); err != nil {
				return fmt.Errorf("historical outbox event %s missing: %w", old.ID, err)
			}
			if got != old.Payload {
				return fmt.Errorf("historical outbox event %s was rewritten", old.ID)
			}
		}
		return nil
	})
}
