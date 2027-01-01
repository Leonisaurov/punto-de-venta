package orderservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func TestMoveConfirmedLineKeepsConfirmationAndReservationAndIsAtomic(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		runSQL := func(fn func(*sql.Tx) error) error { return lease.Transaction(ctx, fn) }
		if err := service.ConfigureProductInventory(ctx, tokenA, "move-stock", fixture.productID.String(), 0, true, 4); err != nil {
			return err
		}
		openAndConfirm := func(token authentication.SessionToken, openKey, lineKey, modalityKey, confirmKey string, quantity int64) (Account, DraftLine, error) {
			account, err := service.OpenAccount(ctx, token, openKey)
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			added, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: lineKey, AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: quantity})
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			version := added.AccountVersion
			if openKey == "move-source" {
				second, addErr := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "move-source-line-two", AccountID: account.ID.String(), ExpectedAccountVersion: version, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
				if addErr != nil {
					return Account{}, DraftLine{}, addErr
				}
				version = second.AccountVersion
			}
			modality, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: modalityKey, AccountID: account.ID.String(), ExpectedAccountVersion: version, Modality: ModalityTakeaway})
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			if err := service.ConfirmDraft(ctx, token, account.ID.String(), modality.AccountVersion, confirmKey); err != nil {
				return Account{}, DraftLine{}, err
			}
			return account, *added.Line, nil
		}
		source, line, err := openAndConfirm(tokenA, "move-source", "move-source-line", "move-source-modality", "move-source-confirm", 2)
		if err != nil {
			return err
		}
		destination, _, err := openAndConfirm(tokenB, "move-destination", "move-destination-line", "move-destination-modality", "move-destination-confirm", 1)
		if err != nil {
			return err
		}
		command := MoveConfirmedLinesCommand{Key: "confirmed-move", SourceAccountID: source.ID.String(), DestinationAccountID: destination.ID.String(), ExpectedSourceVersion: 5, ExpectedDestinationVersion: 4, Lines: []ConfirmedLineMove{{LineID: line.ID.String(), ExpectedLineVersion: 1}}}
		for _, failureEvent := range []string{"orders.account.confirmed_lines_moved", "orders.account.confirmed_lines_received"} {
			trigger := "fail_" + failureEvent[len("orders.account."):]
			if err := runSQL(func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `CREATE TRIGGER `+trigger+` BEFORE INSERT ON outbox_events WHEN NEW.event_type='`+failureEvent+`' BEGIN SELECT RAISE(ABORT,'synthetic transfer event failure'); END`)
				return err
			}); err != nil {
				return err
			}
			if _, err := service.MoveConfirmedLines(ctx, tokenA, command); err == nil {
				return fmt.Errorf("expected %s rollback", failureEvent)
			}
			if err := runSQL(func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, `DROP TRIGGER `+trigger); return err }); err != nil {
				return err
			}
			var sourceVersion, destinationVersion int64
			var owner string
			if err := runSQL(func(tx *sql.Tx) error {
				if err := tx.QueryRowContext(ctx, `SELECT version FROM order_accounts WHERE id=?`, source.ID).Scan(&sourceVersion); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT version FROM order_accounts WHERE id=?`, destination.ID).Scan(&destinationVersion); err != nil {
					return err
				}
				return tx.QueryRowContext(ctx, `SELECT account_id FROM order_draft_lines WHERE id=?`, line.ID).Scan(&owner)
			}); err != nil {
				return err
			}
			if sourceVersion != 5 || destinationVersion != 4 || owner != source.ID.String() {
				return fmt.Errorf("failed two-sided move leaked state: versions %d/%d owner %s", sourceVersion, destinationVersion, owner)
			}
			var records int
			if err := runSQL(func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency_records WHERE idempotency_key=?`, command.Key).Scan(&records)
			}); err != nil {
				return err
			}
			if records != 0 {
				return fmt.Errorf("failed move left idempotency record")
			}
		}
		if _, err := service.MoveConfirmedLines(ctx, tokenA, MoveConfirmedLinesCommand{Key: "stale-line", SourceAccountID: source.ID.String(), DestinationAccountID: destination.ID.String(), ExpectedSourceVersion: 5, ExpectedDestinationVersion: 4, Lines: []ConfirmedLineMove{{LineID: line.ID.String(), ExpectedLineVersion: 2}}}); !errors.Is(err, ErrVersionConflict) {
			return fmt.Errorf("stale line version result %v", err)
		}
		moved, err := service.MoveConfirmedLines(ctx, tokenA, command)
		if err != nil {
			return err
		}
		if moved.TotalMinor != 375 || moved.AccountID != destination.ID || len(moved.MovedLines) != 1 || moved.MovedLines[0].AccountID != destination.ID || moved.MovedLines[0].Version != 2 {
			return fmt.Errorf("move result=%+v", moved)
		}
		replayed, err := service.MoveConfirmedLines(ctx, tokenA, command)
		if err != nil || replayed.TransferID != moved.TransferID {
			return fmt.Errorf("exact replay=%+v, %v", replayed, err)
		}
		readSource, err := service.ReadAccount(ctx, tokenA, source.ID.String())
		if err != nil {
			return err
		}
		readDestination, err := service.ReadAccount(ctx, tokenB, destination.ID.String())
		if err != nil {
			return err
		}
		if readSource.TotalMinor != 125 || len(readSource.Lines) != 1 || readDestination.TotalMinor != 375 || len(readDestination.Lines) != 2 {
			return fmt.Errorf("account snapshots after move source=%+v destination=%+v", readSource, readDestination)
		}
		var originalSnapshot, reservationSource, preparationAccount string
		var reserved int64
		var eventCount int
		if err := runSQL(func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT confirmation_account_id FROM order_confirmation_lines WHERE line_id=?`, line.ID).Scan(&originalSnapshot); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT confirmation_account_id,quantity FROM inventory_reservations WHERE line_id=?`, line.ID).Scan(&reservationSource, &reserved); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT r.account_id FROM order_preparation_line_snapshots p JOIN order_preparation_rounds r ON r.id=p.round_id WHERE p.line_id=?`, line.ID).Scan(&preparationAccount)
		}); err != nil {
			return err
		}
		if originalSnapshot != source.ID.String() || reservationSource != source.ID.String() || reserved != 2 || preparationAccount != source.ID.String() {
			return fmt.Errorf("immutable confirmation/reservation/preparation moved: snapshot=%s reservation=%s qty=%d preparation=%s", originalSnapshot, reservationSource, reserved, preparationAccount)
		}
		var reservedTotal int64
		if err := runSQL(func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reservedTotal)
		}); err != nil {
			return err
		}
		if reservedTotal != 4 {
			return fmt.Errorf("inventory changed during assignment move: reserved=%d", reservedTotal)
		}
		if err := runSQL(func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE event_type IN ('orders.account.confirmed_lines_moved','orders.account.confirmed_lines_received')`).Scan(&eventCount)
		}); err != nil {
			return err
		}
		if eventCount != 2 {
			return fmt.Errorf("transfer events=%d", eventCount)
		}
		if err := runSQL(func(tx *sql.Tx) error {
			for _, item := range []struct {
				event                    string
				current, other           string
				currentTotal, otherTotal int64
			}{
				{"orders.account.confirmed_lines_moved", source.ID.String(), destination.ID.String(), 125, 375},
				{"orders.account.confirmed_lines_received", destination.ID.String(), source.ID.String(), 375, 125},
			} {
				var raw string
				if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM outbox_events WHERE event_type=? AND aggregate_id=?`, item.event, item.current).Scan(&raw); err != nil {
					return err
				}
				var payload struct {
					Previous transferEventPrevious `json:"previous"`
					Result   MutationResult        `json:"result"`
				}
				if err := json.Unmarshal([]byte(raw), &payload); err != nil {
					return err
				}
				if payload.Result.AccountID.String() != item.current || len(payload.Result.RelatedAccounts) != 1 || payload.Result.RelatedAccounts[0].ID.String() != item.other || payload.Result.TotalMinor != item.currentTotal || payload.Previous.SourceAfter.Total != 125 || payload.Previous.DestinationAfter.Total != 375 || len(payload.Previous.SourceAfter.Lines) != 1 || len(payload.Previous.DestinationAfter.Lines) != 2 || payload.Previous.TransferID != moved.TransferID {
					return fmt.Errorf("confirmed transfer event snapshot/counterparty mismatch for %s", item.event)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if _, err := service.MoveConfirmedLines(ctx, tokenA, MoveConfirmedLinesCommand{Key: "stale-destination", SourceAccountID: source.ID.String(), DestinationAccountID: destination.ID.String(), ExpectedSourceVersion: 6, ExpectedDestinationVersion: 4, Lines: []ConfirmedLineMove{{LineID: line.ID.String(), ExpectedLineVersion: 2}}}); !errors.Is(err, ErrVersionConflict) {
			return fmt.Errorf("stale destination version result %v", err)
		}
		reconciled, err := service.ReconcileMutation(ctx, tokenA, ReconcileCommand{Operation: "account.confirmed_lines.move", Key: command.Key, SourceAccountID: command.SourceAccountID, DestinationAccountID: command.DestinationAccountID, ExpectedAccountVersion: command.ExpectedSourceVersion, ExpectedDestinationVersion: command.ExpectedDestinationVersion, Lines: command.Lines})
		if err != nil || !reconciled.Confirmed {
			return fmt.Errorf("move reconcile=%+v, %v", reconciled, err)
		}
		if err := runSQL(func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, "orders.confirmed_line.move")
			return err
		}); err != nil {
			return err
		}
		if _, err := service.MoveConfirmedLines(ctx, tokenA, command); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("permission-revoked exact replay result %v", err)
		}
		if _, err := service.ReconcileMutation(ctx, tokenA, ReconcileCommand{Operation: "account.confirmed_lines.move", Key: command.Key, SourceAccountID: command.SourceAccountID, DestinationAccountID: command.DestinationAccountID, ExpectedAccountVersion: command.ExpectedSourceVersion, ExpectedDestinationVersion: command.ExpectedDestinationVersion, Lines: command.Lines}); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("permission-revoked reconcile result %v", err)
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var confirmations, reservations int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_confirmations`).Scan(&confirmations); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM inventory_reservations`).Scan(&reservations); err != nil {
				return err
			}
			if confirmations != 2 || reservations != 3 {
				return fmt.Errorf("historical rows changed: confirmations=%d reservations=%d", confirmations, reservations)
			}
			return nil
		})
	})
}

func TestMoveConfirmedLineCanReturnToOriginalAccount(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, _ *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		openConfirmed := func(token authentication.SessionToken, prefix string) (Account, DraftLine, error) {
			account, err := service.OpenAccount(ctx, token, prefix+"-open")
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			added, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: prefix + "-line", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			modality, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: prefix + "-modality", AccountID: account.ID.String(), ExpectedAccountVersion: added.AccountVersion, Modality: ModalityTakeaway})
			if err != nil {
				return Account{}, DraftLine{}, err
			}
			if err := service.ConfirmDraft(ctx, token, account.ID.String(), modality.AccountVersion, prefix+"-confirm"); err != nil {
				return Account{}, DraftLine{}, err
			}
			return account, *added.Line, nil
		}
		source, line, err := openConfirmed(tokenA, "roundtrip-source")
		if err != nil {
			return err
		}
		destination, _, err := openConfirmed(tokenB, "roundtrip-destination")
		if err != nil {
			return err
		}
		sourceState, err := service.ReadAccount(ctx, tokenA, source.ID.String())
		if err != nil {
			return err
		}
		destinationState, err := service.ReadAccount(ctx, tokenB, destination.ID.String())
		if err != nil {
			return err
		}
		first, err := service.MoveConfirmedLines(ctx, tokenA, MoveConfirmedLinesCommand{Key: "roundtrip-out", SourceAccountID: source.ID.String(), DestinationAccountID: destination.ID.String(), ExpectedSourceVersion: sourceState.Account.Version, ExpectedDestinationVersion: destinationState.Account.Version, Lines: []ConfirmedLineMove{{LineID: line.ID.String(), ExpectedLineVersion: 1}}})
		if err != nil {
			return fmt.Errorf("move out: %w", err)
		}
		if len(first.MovedLines) != 1 || first.MovedLines[0].AccountID != destination.ID {
			return fmt.Errorf("first move result=%+v", first)
		}
		destinationState, err = service.ReadAccount(ctx, tokenB, destination.ID.String())
		if err != nil {
			return err
		}
		sourceState, err = service.ReadAccount(ctx, tokenA, source.ID.String())
		if err != nil {
			return err
		}
		second, err := service.MoveConfirmedLines(ctx, tokenA, MoveConfirmedLinesCommand{Key: "roundtrip-back", SourceAccountID: destination.ID.String(), DestinationAccountID: source.ID.String(), ExpectedSourceVersion: destinationState.Account.Version, ExpectedDestinationVersion: sourceState.Account.Version, Lines: []ConfirmedLineMove{{LineID: line.ID.String(), ExpectedLineVersion: first.MovedLines[0].Version}}})
		if err != nil {
			return fmt.Errorf("move back: %w", err)
		}
		if second.AccountID != source.ID || len(second.MovedLines) != 1 || second.MovedLines[0].AccountID != source.ID {
			return fmt.Errorf("reverse move result=%+v", second)
		}
		return nil
	})
}
