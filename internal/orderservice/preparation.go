package orderservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
)

type preparationRoute struct {
	stationID   catalog.ID
	stationCode string
	stepCode    string
	workMode    string
	version     int64
}

// snapshotPreparationRoutesAndCreateTasks uses only explicit, active fixture
// routes. It does not infer a station from a role, category name, or modality.
func snapshotPreparationRoutesAndCreateTasks(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string, accountID, roundID catalog.ID, accountVersion, total int64, currency string, scale uint8, line DraftLine) ([]PreparationTask, error) {
	rows, err := tx.QueryContext(ctx, `SELECT route.station_id,station.station_code,route.step_code,route.work_mode,route.version,station.status FROM product_preparation_routes route JOIN preparation_stations station ON station.id=route.station_id WHERE route.product_id=? ORDER BY station.station_code,route.step_code`, line.ProductID)
	if err != nil {
		return nil, persistenceError(ctx)
	}
	defer rows.Close()
	routes := make([]preparationRoute, 0)
	for rows.Next() {
		var route preparationRoute
		var status string
		if err := rows.Scan(&route.stationID, &route.stationCode, &route.stepCode, &route.workMode, &route.version, &status); err != nil {
			return nil, persistenceError(ctx)
		}
		if status != "active" {
			return nil, ErrInvalidCommand
		}
		routes = append(routes, route)
	}
	if err := rows.Err(); err != nil {
		return nil, persistenceError(ctx)
	}
	if err := rows.Close(); err != nil {
		return nil, persistenceError(ctx)
	}
	tasks := make([]PreparationTask, 0, len(routes))
	for _, route := range routes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_preparation_route_snapshots(line_id,round_id,station_id,station_code,step_code,work_mode,route_version,created_at) VALUES(?,?,?,?,?,?,?,?)`, line.ID, roundID, route.stationID, route.stationCode, route.stepCode, route.workMode, route.version, at); err != nil {
			return nil, persistenceError(ctx)
		}
		taskID, err := catalog.NewID()
		if err != nil {
			return nil, ErrIdentifierGeneration
		}
		task := PreparationTask{ID: taskID, AccountID: accountID, RoundID: roundID, LineID: line.ID, StationID: route.stationID, StationCode: route.stationCode, StepCode: route.stepCode, WorkMode: route.workMode, State: "pending", Version: 1, CurrencyCode: currency, CurrencyScale: scale, CreatedBy: actor, UpdatedBy: actor, CreatedAt: at, UpdatedAt: at}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_preparation_tasks(id,line_id,station_id,station_code,step_code,work_mode,state,version,created_by,updated_by,created_at,updated_at) VALUES(?,?,?,?,?,?,'pending',1,?,?,?,?)`, task.ID, task.LineID, task.StationID, task.StationCode, task.StepCode, task.WorkMode, actor, actor, at, at); err != nil {
			return nil, persistenceError(ctx)
		}
		if err := writePreparationTaskEvent(ctx, tx, actor, at, task, "orders.preparation.task_assigned"); err != nil {
			return nil, err
		}
		result := MutationResult{AccountID: accountID, AccountVersion: accountVersion, TotalMinor: total, CurrencyCode: currency, CurrencyScale: scale, PreparationTask: &task}
		if err := writeRecords(ctx, tx, actor, task.ID, "preparation_task", task.ID, "orders.preparation.task_assigned", task.Version, at, nil, result); err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// AdvancePreparationTask enforces strict acceptance: pending can only become
// in_progress, and only in_progress can become prepared. Prepared is terminal.
func (service *Service) AdvancePreparationTask(ctx context.Context, token authentication.SessionToken, key, rawTaskID string, expectedVersion int64, nextState string) (MutationResult, error) {
	taskID, err := parseID(rawTaskID)
	if err != nil || expectedVersion <= 0 || !validPreparationTransition(nextState) {
		return MutationResult{}, ErrInvalidCommand
	}
	intent := struct {
		Key             string     `json:"key"`
		TaskID          catalog.ID `json:"task_id"`
		ExpectedVersion int64      `json:"expected_version"`
		NextState       string     `json:"next_state"`
	}{key, taskID, expectedVersion, nextState}
	return service.execute(ctx, token, authorization.PermissionOrdersPreparationWork, "orders.preparation.task.transition", key, intent,
		func(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string) (MutationResult, error) {
			task, accountVersion, total, currency, scale, err := readPreparationTask(ctx, tx, taskID)
			if err != nil {
				return MutationResult{}, err
			}
			if task.Version != expectedVersion {
				return MutationResult{}, ErrVersionConflict
			}
			if task.Version == math.MaxInt64 {
				return MutationResult{}, ErrVersionExhausted
			}
			if !allowedPreparationTransition(task.State, nextState) {
				return MutationResult{}, ErrInvalidCommand
			}
			previous := task
			task.State = nextState
			task.Version++
			task.UpdatedBy = actor
			task.UpdatedAt = at
			changed, err := tx.ExecContext(ctx, `UPDATE order_preparation_tasks SET state=?,version=?,updated_by=?,updated_at=? WHERE id=? AND version=?`, task.State, task.Version, actor, at, task.ID, expectedVersion)
			if err != nil {
				return MutationResult{}, persistenceError(ctx)
			}
			count, err := changed.RowsAffected()
			if err != nil || count != 1 {
				return MutationResult{}, ErrVersionConflict
			}
			eventType := "orders.preparation.task_started"
			if nextState == "prepared" {
				eventType = "orders.preparation.task_prepared"
			}
			if err := writePreparationTaskEvent(ctx, tx, actor, at, task, eventType); err != nil {
				return MutationResult{}, err
			}
			result := MutationResult{AccountID: task.AccountID, AccountVersion: accountVersion, TotalMinor: total, CurrencyCode: currency, CurrencyScale: scale, PreparationTask: &task}
			if err := writeRecords(ctx, tx, actor, task.ID, "preparation_task", task.ID, eventType, task.Version, at, previous, result); err != nil {
				return MutationResult{}, err
			}
			return result, nil
		})
}

type ReconcilePreparationTaskResult struct {
	Confirmed bool            `json:"confirmed"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// ReconcilePreparationTask is read-only and requires the current work grant and
// the exact transition intent. A missing or mismatched key remains inconclusive.
func (service *Service) ReconcilePreparationTask(ctx context.Context, token authentication.SessionToken, key, rawTaskID string, expectedVersion int64, nextState string) (ReconcilePreparationTaskResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ReconcilePreparationTaskResult{}, ErrInvalidService
	}
	taskID, err := parseID(rawTaskID)
	if err != nil || !validKey(key) || expectedVersion <= 0 || !validPreparationTransition(nextState) {
		return ReconcilePreparationTaskResult{}, ErrInvalidCommand
	}
	intent := struct {
		Key             string     `json:"key"`
		TaskID          catalog.ID `json:"task_id"`
		ExpectedVersion int64      `json:"expected_version"`
		NextState       string     `json:"next_state"`
	}{key, taskID, expectedVersion, nextState}
	hash, err := requestHash("orders.preparation.task.transition", key, intent)
	if err != nil {
		return ReconcilePreparationTaskResult{}, ErrInvalidCommand
	}
	result := ReconcilePreparationTaskResult{}
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionOrdersPreparationWork).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		var savedHash []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash,response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, accountScopePrefix+actor.String(), key).Scan(&savedHash, &saved)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return persistenceError(ctx)
		}
		if !bytes.Equal(savedHash, hash[:]) {
			return nil
		}
		if !json.Valid([]byte(saved)) {
			return ErrPersistence
		}
		result = ReconcilePreparationTaskResult{Confirmed: true, Result: json.RawMessage(append([]byte(nil), saved...))}
		return nil
	})
	if err != nil {
		return ReconcilePreparationTaskResult{}, err
	}
	return result, nil
}

func readPreparationTask(ctx context.Context, tx *sql.Tx, taskID catalog.ID) (PreparationTask, int64, int64, string, uint8, error) {
	var task PreparationTask
	var accountVersion int64
	var total int64
	var scale int64
	err := tx.QueryRowContext(ctx, `SELECT task.id,round.account_id,round.id,task.line_id,task.station_id,task.station_code,task.step_code,task.work_mode,task.state,task.version,task.created_by,task.updated_by,task.created_at,task.updated_at,account.version,confirmation.total_minor,confirmation.currency_code,confirmation.currency_scale FROM order_preparation_tasks task JOIN order_preparation_rounds round ON round.id=(SELECT snapshot.round_id FROM order_preparation_line_snapshots snapshot WHERE snapshot.line_id=task.line_id) JOIN order_accounts account ON account.id=round.account_id JOIN order_confirmations confirmation ON confirmation.account_id=round.confirmation_account_id WHERE task.id=?`, taskID).Scan(&task.ID, &task.AccountID, &task.RoundID, &task.LineID, &task.StationID, &task.StationCode, &task.StepCode, &task.WorkMode, &task.State, &task.Version, &task.CreatedBy, &task.UpdatedBy, &task.CreatedAt, &task.UpdatedAt, &accountVersion, &total, &task.CurrencyCode, &scale)
	if errors.Is(err, sql.ErrNoRows) {
		return PreparationTask{}, 0, 0, "", 0, ErrNotFound
	}
	if err != nil {
		return PreparationTask{}, 0, 0, "", 0, persistenceError(ctx)
	}
	task.CurrencyScale = uint8(scale)
	return task, accountVersion, total, task.CurrencyCode, uint8(scale), nil
}

func validPreparationTransition(state string) bool {
	return state == "in_progress" || state == "prepared"
}

func allowedPreparationTransition(current, next string) bool {
	switch {
	case current == "pending" && next == "in_progress":
		return true
	case current == "in_progress" && next == "prepared":
		return true
	default:
		return false
	}
}

func writePreparationTaskEvent(ctx context.Context, tx *sql.Tx, actor catalog.ID, at string, task PreparationTask, eventType string) error {
	eventID, err := catalog.NewID()
	if err != nil {
		return ErrIdentifierGeneration
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return ErrPersistence
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO order_preparation_task_events(id,task_id,task_version,event_type,station_id,actor_id,occurred_at,payload_json) VALUES(?,?,?,?,?,?,?,?)`, eventID, task.ID, task.Version, eventType, task.StationID, actor, at, string(payload)); err != nil {
		return persistenceError(ctx)
	}
	return nil
}
