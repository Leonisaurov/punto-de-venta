package orderservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

func seedPreparationStation(ctx context.Context, lease *keycustody.StoreLease, stationCode string) (catalog.ID, error) {
	stationID, err := catalog.NewID()
	if err != nil {
		return "", err
	}
	err = lease.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO preparation_stations(id,station_code,name,status,version,created_at) VALUES(?,?,?,'active',1,'synthetic-fixture')`, stationID, stationCode, stationCode); err != nil {
			return err
		}
		return nil
	})
	return stationID, err
}

func seedPreparationRoute(ctx context.Context, lease *keycustody.StoreLease, productID catalog.ID, stationCode, stepCode, workMode string) (catalog.ID, error) {
	stationID, err := seedPreparationStation(ctx, lease, stationCode)
	if err != nil {
		return "", err
	}
	err = lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO product_preparation_routes(product_id,station_id,step_code,work_mode,version) VALUES(?,?,?,?,1)`, productID, stationID, stepCode, workMode)
		return err
	})
	return stationID, err
}

func seedPreparationMembership(ctx context.Context, lease *keycustody.StoreLease, stationID catalog.ID, actor string) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO preparation_station_memberships(station_id,actor_id,active,version,created_at,updated_at) VALUES(?,?,1,1,'fixture','fixture')`, stationID, actor)
		return err
	})
}

func grantPreparationWork(ctx context.Context, lease *keycustody.StoreLease, role string) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role, authorization.PermissionOrdersPreparationWork)
		return err
	})
}

func grantPreparationRead(ctx context.Context, lease *keycustody.StoreLease, role string) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role, authorization.PermissionOrdersPreparationRead)
		return err
	})
}

func TestPreparationTaskStrictAcceptanceReplayPermissionAndConcurrentCompletion(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		if err := grantPreparationWork(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		if err := grantPreparationRead(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		barStationID, err := seedPreparationStation(ctx, lease, "bar")
		if err != nil {
			return err
		}
		if _, err := seedPreparationStation(ctx, lease, "meseros"); err != nil {
			return err
		}
		if err := service.ConfigureProductInventory(ctx, tokenA, "prep-inventory", fixture.productID.String(), 0, true, 3); err != nil {
			return err
		}
		stationID, err := seedPreparationRoute(ctx, lease, fixture.productID, "kitchen", "shared", "shared")
		if err != nil {
			return err
		}
		if err := seedPreparationMembership(ctx, lease, stationID, orderTestActorA); err != nil {
			return err
		}
		account, err := service.OpenAccount(ctx, tokenA, "prep-open")
		if err != nil {
			return err
		}
		modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "prep-line", AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "prep-confirm"); err != nil {
			return err
		}
		var task PreparationTask
		var totalBefore, reservedBefore int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT id,line_id,station_id,station_code,step_code,work_mode,state,version FROM order_preparation_tasks WHERE line_id=?`, line.Line.ID).Scan(&task.ID, &task.LineID, &task.StationID, &task.StationCode, &task.StepCode, &task.WorkMode, &task.State, &task.Version); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT total_minor FROM order_confirmations WHERE account_id=?`, account.ID).Scan(&totalBefore); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reservedBefore)
		}); err != nil {
			return err
		}
		if task.StationID != stationID || task.StationCode != "kitchen" || task.WorkMode != "shared" || task.State != "pending" || task.Version != 1 {
			return fmt.Errorf("initial routed task=%+v", task)
		}
		// There is no transfer policy for an already routed preparation task.
		// Moving the confirmed line must fail without changing either aggregate.
		destination, err := service.OpenAccount(ctx, tokenA, "prep-move-destination")
		if err != nil {
			return err
		}
		destinationModality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-move-destination-modality", AccountID: destination.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		sourceState, err := service.ReadAccount(ctx, tokenA, account.ID.String())
		if err != nil {
			return err
		}
		_, moveErr := service.MoveConfirmedLines(ctx, tokenA, MoveConfirmedLinesCommand{
			Key: "prep-line-move-denied", SourceAccountID: account.ID.String(), DestinationAccountID: destination.ID.String(),
			ExpectedSourceVersion: sourceState.Account.Version, ExpectedDestinationVersion: destinationModality.AccountVersion,
			Lines: []ConfirmedLineMove{{LineID: line.Line.ID.String(), ExpectedLineVersion: line.Line.Version}},
		})
		if !errors.Is(moveErr, ErrInvalidCommand) {
			return fmt.Errorf("moving line with preparation task should be denied, got %v", moveErr)
		}
		afterSource, err := service.ReadAccount(ctx, tokenA, account.ID.String())
		if err != nil {
			return err
		}
		afterDestination, err := service.ReadAccount(ctx, tokenA, destination.ID.String())
		if err != nil {
			return err
		}
		if afterSource.Account.Version != sourceState.Account.Version || afterDestination.Account.Version != destinationModality.AccountVersion || len(afterSource.Lines) != 1 || afterSource.Lines[0].ID != line.Line.ID || len(afterDestination.Lines) != 0 {
			return fmt.Errorf("denied task-line move changed accounts: source=%+v destination=%+v", afterSource, afterDestination)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE order_preparation_tasks SET station_code='changed' WHERE id=?`, task.ID); err == nil {
				return fmt.Errorf("task routing identity was mutable")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM order_preparation_tasks WHERE id=?`, task.ID); err == nil {
				return fmt.Errorf("task history was deletable")
			}
			return nil
		}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "prep-confirm"); err != nil {
			return fmt.Errorf("exact confirmation replay: %w", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var tasks, routes, assigned int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks`).Scan(&tasks); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_route_snapshots WHERE line_id=?`, line.Line.ID).Scan(&routes); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_task_events WHERE event_type='orders.preparation.task_assigned'`).Scan(&assigned); err != nil {
				return err
			}
			if tasks != 1 || routes != 1 || assigned != 1 {
				return fmt.Errorf("confirmation replay duplicated routing/task effects: %d/%d/%d", tasks, routes, assigned)
			}
			return nil
		}); err != nil {
			return err
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenB, "prep-denied", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("ungranted station work=%v", err)
		}
		if err := grantPreparationWork(ctx, lease, orderTestRoleB); err != nil {
			return err
		}
		if err := seedPreparationMembership(ctx, lease, barStationID, orderTestActorB); err != nil {
			return err
		}
		if _, err := service.ListPreparationStations(ctx, tokenB); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("missing explicit station-read permission=%v", err)
		}
		if err := grantPreparationRead(ctx, lease, orderTestRoleB); err != nil {
			return err
		}
		if _, err := service.ReadPreparationQueue(ctx, tokenB, stationID.String()); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("cross-station guessed queue=%v", err)
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenB, "prep-guessed-task", task.ID.String(), 2, "prepared"); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("cross-station guessed task=%v", err)
		}
		if _, err := service.ReconcilePreparationTask(ctx, tokenB, stationID.String(), "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("cross-station guessed reconciliation=%v", err)
		}
		if err := seedPreparationMembership(ctx, lease, stationID, orderTestActorB); err != nil {
			return err
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "prep-illegal-skip", task.ID.String(), 1, "prepared"); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("pending skipped acceptance: %v", err)
		}
		start, err := service.AdvancePreparationTask(ctx, tokenA, "prep-start", task.ID.String(), 1, "in_progress")
		if err != nil || start.PreparationTask == nil || start.PreparationTask.Version != 2 || start.PreparationTask.State != "in_progress" {
			return fmt.Errorf("start=%+v err=%v", start, err)
		}
		replay, err := service.AdvancePreparationTask(ctx, tokenA, "prep-start", task.ID.String(), 1, "in_progress")
		if err != nil || replay.PreparationTask == nil || replay.PreparationTask.Version != 2 || replay.PreparationTask.ID != task.ID {
			return fmt.Errorf("start replay=%+v err=%v", replay, err)
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "prep-start", task.ID.String(), 1, "prepared"); !errors.Is(err, ErrIdempotencyConflict) {
			return fmt.Errorf("same key with changed transition=%v", err)
		}
		reconciled, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "prep-start", task.ID.String(), 1, "in_progress")
		if err != nil || !reconciled.Confirmed {
			return fmt.Errorf("start reconcile=%+v err=%v", reconciled, err)
		}
		if _, err := service.ReconcilePreparationTask(ctx, tokenA, barStationID.String(), "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("reconcile with a different selected station=%v", err)
		}
		stations, err := service.ListPreparationStations(ctx, tokenA)
		if err != nil || len(stations) != 1 || stations[0].ID != stationID {
			return fmt.Errorf("station list=%+v err=%v", stations, err)
		}
		queue, err := service.ReadPreparationQueue(ctx, tokenA, stationID.String())
		if err != nil || len(queue) != 1 || queue[0].TaskID != task.ID || queue[0].State != "in_progress" || queue[0].Quantity != 1 {
			return fmt.Errorf("station queue=%+v err=%v", queue, err)
		}
		queueJSON, err := json.Marshal(queue[0])
		if err != nil {
			return err
		}
		for _, forbidden := range [][]byte{[]byte("total_minor"), []byte("currency_code"), []byte("created_by"), []byte("account_id"), []byte("unit_price_minor")} {
			if bytes.Contains(queueJSON, forbidden) {
				return fmt.Errorf("kitchen projection included protected field %q", forbidden)
			}
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE preparation_station_memberships SET active=0,version=version+1,updated_at='revoked' WHERE station_id=? AND actor_id=?`, stationID, orderTestActorA)
			return err
		}); err != nil {
			return err
		}
		if _, err := service.ReadPreparationQueue(ctx, tokenA, stationID.String()); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("revoked station member queue=%v", err)
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("revoked exact replay=%v", err)
		}
		if _, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("revoked reconcile=%v", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE preparation_station_memberships SET active=1,version=version+1,updated_at='restored' WHERE station_id=? AND actor_id=?`, stationID, orderTestActorA)
			return err
		}); err != nil {
			return err
		}
		absent, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "prep-absent", task.ID.String(), 1, "in_progress")
		if err != nil || absent.Confirmed {
			return fmt.Errorf("absent reconcile=%+v err=%v", absent, err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, authorization.PermissionOrdersPreparationWork)
			return err
		}); err != nil {
			return err
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("revoked exact replay=%v", err)
		}
		if _, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "prep-start", task.ID.String(), 1, "in_progress"); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("revoked reconciliation=%v", err)
		}
		if err := grantPreparationWork(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		var wg sync.WaitGroup
		startGate := make(chan struct{})
		errs := make(chan error, 2)
		for i, token := range []authentication.SessionToken{tokenA, tokenB} {
			wg.Add(1)
			go func(i int, token authentication.SessionToken) {
				defer wg.Done()
				<-startGate
				_, err := service.AdvancePreparationTask(ctx, token, fmt.Sprintf("prep-complete-%d", i), task.ID.String(), 2, "prepared")
				errs <- err
			}(i, token)
		}
		close(startGate)
		wg.Wait()
		close(errs)
		var success, conflicts int
		for err := range errs {
			if err == nil {
				success++
			} else if errors.Is(err, ErrVersionConflict) {
				conflicts++
			} else {
				return fmt.Errorf("concurrent task result: %v", err)
			}
		}
		if success != 1 || conflicts != 1 {
			return fmt.Errorf("successful completions=%d conflicts=%d", success, conflicts)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var state string
			var version int64
			var eventCount, outboxCount, auditCount int
			if err := tx.QueryRowContext(ctx, `SELECT state,version FROM order_preparation_tasks WHERE id=?`, task.ID).Scan(&state, &version); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_task_events WHERE task_id=?`, task.ID).Scan(&eventCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_type='preparation_task' AND aggregate_id=?`, task.ID).Scan(&outboxCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM audit_records WHERE entity_type='preparation_task' AND entity_id=?`, task.ID).Scan(&auditCount); err != nil {
				return err
			}
			if state != "prepared" || version != 3 || eventCount != 3 || outboxCount != 3 || auditCount != 3 {
				return fmt.Errorf("task final state %s v%d events=%d outbox=%d audit=%d", state, version, eventCount, outboxCount, auditCount)
			}
			var totalAfter, reservedAfter int64
			if err := tx.QueryRowContext(ctx, `SELECT total_minor FROM order_confirmations WHERE account_id=?`, account.ID).Scan(&totalAfter); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reservedAfter); err != nil {
				return err
			}
			if totalAfter != totalBefore || reservedAfter != reservedBefore {
				return fmt.Errorf("task changed order/inventory total=%d/%d reserved=%d/%d", totalBefore, totalAfter, reservedBefore, reservedAfter)
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	})
}

func TestPreparationQueuePagesKeepAcceptedWorkReachable(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		if err := grantPreparationRead(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		if err := grantPreparationWork(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		stationID, err := seedPreparationRoute(ctx, lease, fixture.productID, "kitchen", "cook", "shared")
		if err != nil {
			return err
		}
		if err := seedPreparationMembership(ctx, lease, stationID, orderTestActorA); err != nil {
			return err
		}

		// Populate both operational lanes through the actual confirmed-order service.
		// This reproduces the former accepted-item starvation with >200 rows in each lane.
		const perLane = 201
		for i := 0; i < perLane*2; i++ {
			suffix := fmt.Sprintf("%03d", i)
			account, err := service.OpenAccount(ctx, tokenA, "queue-page-open-"+suffix)
			if err != nil {
				return err
			}
			modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "queue-page-modality-" + suffix, AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
			if err != nil {
				return err
			}
			line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "queue-page-line-" + suffix, AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
			if err != nil {
				return err
			}
			if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "queue-page-confirm-"+suffix); err != nil {
				return err
			}
			if i < perLane {
				var taskID catalog.ID
				if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
					return tx.QueryRowContext(ctx, `SELECT id FROM order_preparation_tasks WHERE line_id=?`, line.Line.ID).Scan(&taskID)
				}); err != nil {
					return err
				}
				if _, err := service.AdvancePreparationTask(ctx, tokenA, "queue-page-start-"+suffix, taskID.String(), 1, "in_progress"); err != nil {
					return err
				}
			}
		}

		readAll := func(lane string, expected int) (map[catalog.ID]bool, error) {
			seen := make(map[catalog.ID]bool, expected)
			cursor := ""
			for pageNo := 0; ; pageNo++ {
				page, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), lane, cursor)
				if err != nil {
					return nil, err
				}
				if page.PageSize != preparationQueuePageSize || len(page.Tasks) > preparationQueuePageSize || page.TotalCount != int64(expected) || !page.HasMore && page.NextCursor != "" || page.HasMore && page.NextCursor == "" {
					return nil, fmt.Errorf("lane %s page %d metadata=%+v", lane, pageNo, page)
				}
				for _, task := range page.Tasks {
					if task.State != lane {
						return nil, fmt.Errorf("lane %s returned state %s", lane, task.State)
					}
					if seen[task.TaskID] {
						return nil, fmt.Errorf("lane %s duplicated task %s", lane, task.TaskID)
					}
					seen[task.TaskID] = true
				}
				if !page.HasMore {
					break
				}
				cursor = page.NextCursor
			}
			if len(seen) != expected {
				return nil, fmt.Errorf("lane %s returned %d of %d tasks", lane, len(seen), expected)
			}
			return seen, nil
		}

		inProgress, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "in_progress", "")
		if err != nil || len(inProgress.Tasks) != preparationQueuePageSize || inProgress.InProgressCount != perLane || !inProgress.HasMore {
			return fmt.Errorf("accepted lane first page=%+v err=%v", inProgress, err)
		}
		pending, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "pending", "")
		if err != nil || len(pending.Tasks) != preparationQueuePageSize || pending.PendingCount != perLane || !pending.HasMore {
			return fmt.Errorf("pending lane first page=%+v err=%v", pending, err)
		}
		if _, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "in_progress", pending.NextCursor); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("cross-lane cursor error=%v", err)
		}
		// Another operator can advance a task between page reads. Its fresh state is
		// accessible through the destination lane and it cannot duplicate an effect.
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "queue-page-concurrent-start", pending.Tasks[0].TaskID.String(), 1, "in_progress"); err != nil {
			return fmt.Errorf("concurrent pending-to-active change: %w", err)
		}
		if _, err := service.AdvancePreparationTask(ctx, tokenA, "queue-page-concurrent-finish", inProgress.Tasks[0].TaskID.String(), 2, "prepared"); err != nil {
			return fmt.Errorf("concurrent active-to-history change: %w", err)
		}
		if _, err := readAll("in_progress", perLane); err != nil {
			return err
		}
		pendingIDs, err := readAll("pending", perLane-1)
		if err != nil {
			return err
		}
		prepared, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "prepared", "")
		if err != nil || prepared.PreparedCount != 1 || len(prepared.Tasks) != 1 || prepared.Tasks[0].TaskID != inProgress.Tasks[0].TaskID {
			return fmt.Errorf("prepared lane=%+v err=%v", prepared, err)
		}

		// Cursors are traversal hints, never capabilities, and cannot cross a station.
		otherStation, err := seedPreparationStation(ctx, lease, "bar")
		if err != nil {
			return err
		}
		if err := seedPreparationMembership(ctx, lease, otherStation, orderTestActorA); err != nil {
			return err
		}
		if _, err := service.ReadPreparationQueuePage(ctx, tokenA, otherStation.String(), "pending", pending.NextCursor); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("cross-station cursor error=%v", err)
		}
		if _, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "pending", "not-a-cursor"); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("malformed cursor error=%v", err)
		}
		if len(pendingIDs) != perLane-1 {
			return fmt.Errorf("pending IDs=%d", len(pendingIDs))
		}
		// Every next page rechecks membership; a previously valid cursor stops working after revocation.
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE preparation_station_memberships SET active=0,version=version+1 WHERE station_id=? AND actor_id=?`, stationID, orderTestActorA)
			return err
		}); err != nil {
			return err
		}
		if _, err := service.ReadPreparationQueuePage(ctx, tokenA, stationID.String(), "pending", pending.NextCursor); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("revoked page read error=%v", err)
		}
		return nil
	})
}

func TestPreparedTaskIsTerminalAndExactReplaySurvivesVaultReopenAndMigration(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	var taskID catalog.ID
	var stationID catalog.ID
	var savedFinishJSON []byte
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		var err error
		if err := service.ConfigureProductInventory(ctx, tokenA, "terminal-inventory", fixture.productID.String(), 0, true, 5); err != nil {
			return err
		}
		if err := grantPreparationWork(ctx, lease, orderTestRoleA); err != nil {
			return err
		}
		stationID, err = seedPreparationRoute(ctx, lease, fixture.productID, "kitchen", "shared", "shared")
		if err != nil {
			return err
		}
		if err := seedPreparationMembership(ctx, lease, stationID, orderTestActorA); err != nil {
			return err
		}
		account, err := service.OpenAccount(ctx, tokenA, "terminal-open")
		if err != nil {
			return err
		}
		modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "terminal-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "terminal-line", AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "terminal-confirm"); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT id FROM order_preparation_tasks`).Scan(&taskID)
		}); err != nil {
			return err
		}
		started, err := service.AdvancePreparationTask(ctx, tokenA, "terminal-start", taskID.String(), 1, "in_progress")
		if err != nil || started.PreparationTask == nil || started.PreparationTask.State != "in_progress" || started.PreparationTask.Version != 2 {
			return fmt.Errorf("start transition=%+v err=%v", started, err)
		}
		finished, err := service.AdvancePreparationTask(ctx, tokenA, "terminal-finish", taskID.String(), 2, "prepared")
		if err != nil || finished.PreparationTask == nil || finished.PreparationTask.State != "prepared" || finished.PreparationTask.Version != 3 {
			return fmt.Errorf("finish transition=%+v err=%v", finished, err)
		}
		savedFinishJSON, err = json.Marshal(finished)
		if err != nil {
			return err
		}
		replay, err := service.AdvancePreparationTask(ctx, tokenA, "terminal-finish", taskID.String(), 2, "prepared")
		replayJSON, marshalErr := json.Marshal(replay)
		if err != nil || marshalErr != nil || !bytes.Equal(replayJSON, savedFinishJSON) {
			return fmt.Errorf("exact completed replay=%+v err=%v", replay, err)
		}
		reconciledFinish, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "terminal-finish", taskID.String(), 2, "prepared")
		if err != nil || !reconciledFinish.Confirmed || !bytes.Equal(reconciledFinish.Result, savedFinishJSON) {
			return fmt.Errorf("exact completion reconcile=%+v err=%v", reconciledFinish, err)
		}
		for _, attempt := range []struct {
			key  string
			next string
		}{{"terminal-repeat-prepared", "prepared"}, {"terminal-reopen-progress", "in_progress"}} {
			if _, err := service.AdvancePreparationTask(ctx, tokenA, attempt.key, taskID.String(), 3, attempt.next); !errors.Is(err, ErrInvalidCommand) {
				return fmt.Errorf("fresh terminal transition %s -> %s = %v, want invalid command", "prepared", attempt.next, err)
			}
			reconciled, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), attempt.key, taskID.String(), 3, attempt.next)
			if err != nil || reconciled.Confirmed {
				return fmt.Errorf("rejected transition reconciliation %s: %+v err=%v", attempt.key, reconciled, err)
			}
		}
		if err := assertTerminalPreparationHistory(ctx, lease, taskID, fixture.productID, []string{"terminal-repeat-prepared", "terminal-reopen-progress"}); err != nil {
			return err
		}
		// Model an existing v14 encrypted vault with completed history but
		// without the new storage guard. The v14->v15 migration must be additive.
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DROP TABLE preparation_station_memberships`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER order_preparation_tasks_transition_guard`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `PRAGMA user_version=14`)
			return err
		})
	})

	if err := fixture.vault.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := keycustody.Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	fixture.vault = reopened
	if err := reopened.UnlockOwner(context.Background(), orderTestPhrase); err != nil {
		t.Fatal(err)
	}
	if err := reopened.WithStoreLease(context.Background(), func(lease *keycustody.StoreLease) error {
		return lease.Transaction(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(context.Background(), `INSERT INTO preparation_station_memberships(station_id,actor_id,active,version,created_at,updated_at) SELECT station_id,?,1,1,'fixture-reopen','fixture-reopen' FROM order_preparation_tasks WHERE id=?`, orderTestActorA, taskID)
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		replay, err := service.AdvancePreparationTask(ctx, tokenA, "terminal-finish", taskID.String(), 2, "prepared")
		replayJSON, marshalErr := json.Marshal(replay)
		if err != nil || marshalErr != nil || !bytes.Equal(replayJSON, savedFinishJSON) {
			return fmt.Errorf("exact replay after Vault reopen=%+v err=%v", replay, err)
		}
		reconciledFinish, err := service.ReconcilePreparationTask(ctx, tokenA, stationID.String(), "terminal-finish", taskID.String(), 2, "prepared")
		if err != nil || !reconciledFinish.Confirmed || !bytes.Equal(reconciledFinish.Result, savedFinishJSON) {
			return fmt.Errorf("exact completion reconcile after reopen=%+v err=%v", reconciledFinish, err)
		}
		for _, attempt := range []struct {
			key  string
			next string
		}{{"terminal-repeat-prepared", "prepared"}, {"terminal-reopen-progress", "in_progress"}} {
			if _, err := service.AdvancePreparationTask(ctx, tokenA, attempt.key, taskID.String(), 3, attempt.next); !errors.Is(err, ErrInvalidCommand) {
				return fmt.Errorf("fresh terminal transition after migration %s -> %s = %v", "prepared", attempt.next, err)
			}
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			for _, next := range []string{"prepared", "in_progress"} {
				if _, err := tx.ExecContext(ctx, `UPDATE order_preparation_tasks SET state=?,version=version+1 WHERE id=? AND state='prepared'`, next, taskID); err == nil {
					return fmt.Errorf("storage guard accepted prepared -> %s", next)
				}
			}
			var schema int
			if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&schema); err != nil || schema != 16 {
				return fmt.Errorf("guard migration schema=%d err=%v", schema, err)
			}
			return nil
		}); err != nil {
			return err
		}
		return assertTerminalPreparationHistory(ctx, lease, taskID, fixture.productID, []string{"terminal-repeat-prepared", "terminal-reopen-progress"})
	})
}

func assertTerminalPreparationHistory(ctx context.Context, lease *keycustody.StoreLease, taskID, productID catalog.ID, absentKeys []string) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		var state string
		var version int64
		var events, outbox, audit int
		var reserved int64
		if err := tx.QueryRowContext(ctx, `SELECT state,version FROM order_preparation_tasks WHERE id=?`, taskID).Scan(&state, &version); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_task_events WHERE task_id=?`, taskID).Scan(&events); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_type='preparation_task' AND aggregate_id=?`, taskID).Scan(&outbox); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM audit_records WHERE entity_type='preparation_task' AND entity_id=?`, taskID).Scan(&audit); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, productID).Scan(&reserved); err != nil {
			return err
		}
		if state != "prepared" || version != 3 || events != 3 || outbox != 3 || audit != 3 || reserved != 1 {
			return fmt.Errorf("terminal task invariant state=%s v%d task-events=%d outbox=%d audit=%d reserved=%d", state, version, events, outbox, audit, reserved)
		}
		for _, key := range absentKeys {
			var records int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency_records WHERE idempotency_key=?`, key).Scan(&records); err != nil {
				return err
			}
			if records != 0 {
				return fmt.Errorf("rejected terminal key %q persisted %d idempotency records", key, records)
			}
		}
		return nil
	})
}

func TestPreparationTaskAssignmentRollbackAndLegacyFixtureMissingRoute(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "prep-unconfigured-open")
		if err != nil {
			return err
		}
		modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-unconfigured-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "prep-unconfigured-line", AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "prep-unconfigured-confirm"); err != nil {
			return err
		}
		// This is a legacy-fixture omission only, not an assertion that any
		// operational product is exempt from preparation routing.
		var tasks int
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks`).Scan(&tasks)
		}); err != nil {
			return err
		}
		if tasks != 0 {
			return fmt.Errorf("unconfigured product generated %d task(s)", tasks)
		}
		if _, err := seedPreparationRoute(ctx, lease, fixture.productID, "bar", "pour", "independent"); err != nil {
			return err
		}
		rollbackAccount, err := service.OpenAccount(ctx, tokenA, "prep-rollback-open")
		if err != nil {
			return err
		}
		rollbackModality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-rollback-modality", AccountID: rollbackAccount.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityTakeaway})
		if err != nil {
			return err
		}
		rollbackLine, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "prep-rollback-line", AccountID: rollbackAccount.ID.String(), ExpectedAccountVersion: rollbackModality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TRIGGER fail_preparation_assignment BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.preparation.task_assigned' BEGIN SELECT RAISE(ABORT,'synthetic task outbox failure'); END`)
			return err
		}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, rollbackAccount.ID.String(), rollbackLine.AccountVersion, "prep-rollback-confirm"); !errors.Is(err, ErrPersistence) {
			return fmt.Errorf("assignment outbox failure=%v", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER fail_preparation_assignment`)
			return err
		}); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var confirmations, rounds, snapshots, tasks, history, idem, audit, outbox int
			checks := []struct {
				query string
				arg   any
				count *int
			}{
				{`SELECT count(*) FROM order_confirmations WHERE account_id=?`, rollbackAccount.ID, &confirmations},
				{`SELECT count(*) FROM order_preparation_rounds WHERE account_id=?`, rollbackAccount.ID, &rounds},
				{`SELECT count(*) FROM order_preparation_line_snapshots WHERE line_id=?`, rollbackLine.Line.ID, &snapshots},
				{`SELECT count(*) FROM order_preparation_tasks`, nil, &tasks},
				{`SELECT count(*) FROM order_preparation_task_events`, nil, &history},
				{`SELECT count(*) FROM idempotency_records WHERE idempotency_key='prep-rollback-confirm'`, nil, &idem},
				{`SELECT count(*) FROM audit_records WHERE action='orders.preparation.task_assigned'`, nil, &audit},
				{`SELECT count(*) FROM outbox_events WHERE event_type='orders.preparation.task_assigned'`, nil, &outbox},
			}
			for _, check := range checks {
				var err error
				if check.arg == nil {
					err = tx.QueryRowContext(ctx, check.query).Scan(check.count)
				} else {
					err = tx.QueryRowContext(ctx, check.query, check.arg).Scan(check.count)
				}
				if err != nil {
					return err
				}
			}
			if confirmations != 0 || rounds != 0 || snapshots != 0 || tasks != 0 || history != 0 || idem != 0 || audit != 0 || outbox != 0 {
				return fmt.Errorf("assignment rollback leaked confirmation=%d rounds=%d snapshots=%d tasks=%d events=%d idem=%d audit=%d outbox=%d", confirmations, rounds, snapshots, tasks, history, idem, audit, outbox)
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	})
}

func TestPreparationIndependentStepsRemainDistinctAndUnique(t *testing.T) {
	fixture := newOrderFixture(t, 250, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		stationID, err := seedPreparationRoute(ctx, lease, fixture.productID, "kitchen", "cook", "independent")
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO product_preparation_routes(product_id,station_id,step_code,work_mode,version) VALUES(?,?,?,'independent',1)`, fixture.productID, stationID, "plate")
			return err
		}); err != nil {
			return err
		}
		account, err := service.OpenAccount(ctx, tokenA, "prep-independent-open")
		if err != nil {
			return err
		}
		modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-independent-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "prep-independent-line", AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "prep-independent-confirm"); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var taskCount, snapshotCount, distinctSteps int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks task JOIN order_preparation_line_snapshots line ON line.line_id=task.line_id WHERE line.round_id=(SELECT id FROM order_preparation_rounds WHERE account_id=?)`, account.ID).Scan(&taskCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_route_snapshots route JOIN order_preparation_line_snapshots line ON line.line_id=route.line_id WHERE line.round_id=(SELECT id FROM order_preparation_rounds WHERE account_id=?)`, account.ID).Scan(&snapshotCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT task.step_code) FROM order_preparation_tasks task JOIN order_preparation_line_snapshots line ON line.line_id=task.line_id WHERE line.round_id=(SELECT id FROM order_preparation_rounds WHERE account_id=?)`, account.ID).Scan(&distinctSteps); err != nil {
				return err
			}
			if taskCount != 2 || snapshotCount != 2 || distinctSteps != 2 {
				return fmt.Errorf("independent routes tasks=%d snapshots=%d steps=%d", taskCount, snapshotCount, distinctSteps)
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	})
}

func TestSchemaV12MigrationDoesNotBackfillPreparationRoundsOrTasks(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "prep-v12-open")
		if err != nil {
			return err
		}
		modality, err := service.SetAccountModality(ctx, tokenA, SetAccountModalityCommand{Key: "prep-v12-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDineIn})
		if err != nil {
			return err
		}
		line, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "prep-v12-line", AccountID: account.ID.String(), ExpectedAccountVersion: modality.AccountVersion, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, tokenA, account.ID.String(), line.AccountVersion, "prep-v12-confirm"); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			for _, statement := range []string{
				`DROP TABLE preparation_station_memberships`,
				`DROP TABLE order_preparation_task_events`, `DROP TABLE order_preparation_tasks`, `DROP TABLE order_preparation_route_snapshots`,
				`DROP TABLE product_preparation_routes`, `DROP TABLE preparation_stations`, `DROP TABLE order_preparation_line_snapshots`, `DROP TABLE order_preparation_rounds`,
				`PRAGMA user_version=12`,
			} {
				if _, err := tx.ExecContext(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	})
	if err := fixture.vault.Close(); err != nil {
		t.Fatal(err)
	}
	vault, err := keycustody.Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	fixture.vault = vault
	if err := vault.UnlockOwner(context.Background(), orderTestPhrase); err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStoreLease(context.Background(), func(lease *keycustody.StoreLease) error {
		return lease.Transaction(context.Background(), func(tx *sql.Tx) error {
			var schema, confirmations, rounds, tasks, events int
			if err := tx.QueryRowContext(context.Background(), `PRAGMA user_version`).Scan(&schema); err != nil {
				return err
			}
			if err := tx.QueryRowContext(context.Background(), `SELECT count(*) FROM order_confirmations`).Scan(&confirmations); err != nil {
				return err
			}
			if err := tx.QueryRowContext(context.Background(), `SELECT count(*) FROM order_preparation_rounds`).Scan(&rounds); err != nil {
				return err
			}
			if err := tx.QueryRowContext(context.Background(), `SELECT count(*) FROM order_preparation_tasks`).Scan(&tasks); err != nil {
				return err
			}
			if err := tx.QueryRowContext(context.Background(), `SELECT count(*) FROM order_preparation_task_events`).Scan(&events); err != nil {
				return err
			}
			if schema != 16 || confirmations != 1 || rounds != 0 || tasks != 0 || events != 0 {
				return fmt.Errorf("v12 history migration schema=%d confirmations=%d rounds=%d tasks=%d task-events=%d", schema, confirmations, rounds, tasks, events)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
}
