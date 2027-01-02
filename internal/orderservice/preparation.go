package orderservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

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

// PreparationStation is a minimal server-provided station identity. A station
// is returned only while the caller has an active membership and explicit
// preparation-read permission.
type PreparationStation struct {
	ID   catalog.ID `json:"id"`
	Code string     `json:"code"`
	Name string     `json:"name"`
}

// PreparationOptionSnapshot exposes only historical labels from the
// confirmation snapshot. Price deltas and option identifiers stay private.
type PreparationOptionSnapshot struct {
	GroupName  string `json:"group_name"`
	OptionName string `json:"option_name"`
}

// PreparationQueueItem intentionally excludes account IDs, actor IDs, totals,
// prices, currency and customer data. It is a kitchen-facing projection only.
type PreparationQueueItem struct {
	TaskID      catalog.ID                  `json:"task_id"`
	StationCode string                      `json:"station_code"`
	StepCode    string                      `json:"step_code"`
	Table       string                      `json:"table,omitempty"`
	Modality    string                      `json:"modality"`
	Product     string                      `json:"product"`
	Options     []PreparationOptionSnapshot `json:"options"`
	Quantity    int64                       `json:"quantity,string"`
	State       string                      `json:"state"`
	Version     int64                       `json:"version,string"`
	CreatedAt   string                      `json:"created_at"`
}

// PreparationQueuePage is a bounded station projection. Active work and
// completed history use separate lanes so a large pending queue cannot hide
// accepted tasks and completed work cannot fill the operational lane.
type PreparationQueuePage struct {
	Tasks           []PreparationQueueItem `json:"tasks"`
	Lane            string                 `json:"lane"`
	TotalCount      int64                  `json:"total_count,string"`
	PendingCount    int64                  `json:"pending_count,string"`
	InProgressCount int64                  `json:"in_progress_count,string"`
	PreparedCount   int64                  `json:"prepared_count,string"`
	PageSize        int                    `json:"page_size"`
	HasMore         bool                   `json:"has_more"`
	NextCursor      string                 `json:"next_cursor,omitempty"`
}

const preparationQueuePageSize = 50

type preparationQueueCursor struct {
	Version   int        `json:"version"`
	StationID catalog.ID `json:"station_id"`
	Lane      string     `json:"lane"`
	Rank      int        `json:"rank"`
	CreatedAt string     `json:"created_at"`
	TaskID    catalog.ID `json:"task_id"`
}

func authorizePreparationStation(ctx context.Context, tx *sql.Tx, actor, stationID catalog.ID, permission authorization.Permission) error {
	if !authorizationKnownPreparationPermission(permission) {
		return ErrForbidden
	}
	var allowed int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM preparation_station_memberships member JOIN preparation_stations station ON station.id=member.station_id WHERE member.station_id=? AND member.actor_id=? AND member.active=1 AND station.status='active'`, stationID, actor).Scan(&allowed)
	if err != nil {
		return persistenceError(ctx)
	}
	if allowed != 1 {
		return ErrNotFound
	}
	return nil
}

func authorizationKnownPreparationPermission(permission authorization.Permission) bool {
	return permission == authorization.PermissionOrdersPreparationRead || permission == authorization.PermissionOrdersPreparationWork
}

func (service *Service) ListPreparationStations(ctx context.Context, token authentication.SessionToken) ([]PreparationStation, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return nil, ErrInvalidService
	}
	stations := make([]PreparationStation, 0)
	err := service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionOrdersPreparationRead).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		rows, err := tx.QueryContext(ctx, `SELECT station.id,station.station_code,station.name FROM preparation_station_memberships member JOIN preparation_stations station ON station.id=member.station_id WHERE member.actor_id=? AND member.active=1 AND station.status='active' ORDER BY station.station_code`, actor)
		if err != nil {
			return persistenceError(ctx)
		}
		defer rows.Close()
		for rows.Next() {
			var station PreparationStation
			if err := rows.Scan(&station.ID, &station.Code, &station.Name); err != nil {
				return persistenceError(ctx)
			}
			stations = append(stations, station)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return stations, nil
}

func (service *Service) ReadPreparationQueue(ctx context.Context, token authentication.SessionToken, rawStationID string) ([]PreparationQueueItem, error) {
	page, err := service.ReadPreparationQueuePage(ctx, token, rawStationID, "active", "")
	if err != nil {
		return nil, err
	}
	return page.Tasks, nil
}

// ReadPreparationQueuePage uses an untrusted keyset cursor only for traversal;
// every page independently revalidates session, permission and membership.
// Cursors never grant access, and are bound to the requested station and lane.
func (service *Service) ReadPreparationQueuePage(ctx context.Context, token authentication.SessionToken, rawStationID, lane, rawCursor string) (PreparationQueuePage, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return PreparationQueuePage{}, ErrInvalidService
	}
	stationID, err := parseID(rawStationID)
	if err != nil || (lane != "active" && lane != "pending" && lane != "in_progress" && lane != "prepared") {
		return PreparationQueuePage{}, ErrInvalidCommand
	}
	var cursor *preparationQueueCursor
	if rawCursor != "" {
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(rawCursor)
		if decodeErr != nil {
			return PreparationQueuePage{}, ErrInvalidCommand
		}
		var parsed preparationQueueCursor
		decoder := json.NewDecoder(bytes.NewReader(decoded))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&parsed) != nil || parsed.Version != 1 || parsed.StationID != stationID || parsed.Lane != lane || parsed.CreatedAt == "" || parsed.TaskID == "" || (lane == "active" && parsed.Rank != 0 && parsed.Rank != 1) || (lane != "active" && parsed.Rank != 0) {
			return PreparationQueuePage{}, ErrInvalidCommand
		}
		var trailing any
		if decoder.Decode(&trailing) != io.EOF {
			return PreparationQueuePage{}, ErrInvalidCommand
		}
		cursor = &parsed
	}
	page := PreparationQueuePage{Tasks: make([]PreparationQueueItem, 0, preparationQueuePageSize), Lane: lane, PageSize: preparationQueuePageSize}
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, authorization.PermissionOrdersPreparationRead).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		if err := authorizePreparationStation(ctx, tx, actor, stationID, authorization.PermissionOrdersPreparationRead); err != nil {
			return err
		}
		statePredicate := `task.state IN ('pending','in_progress')`
		switch lane {
		case "pending":
			statePredicate = `task.state='pending'`
		case "in_progress":
			statePredicate = `task.state='in_progress'`
		case "prepared":
			statePredicate = `task.state='prepared'`
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks task WHERE task.station_id=? AND `+statePredicate, stationID).Scan(&page.TotalCount); err != nil {
			return persistenceError(ctx)
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks WHERE station_id=? AND state='pending'`, stationID).Scan(&page.PendingCount); err != nil {
			return persistenceError(ctx)
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks WHERE station_id=? AND state='in_progress'`, stationID).Scan(&page.InProgressCount); err != nil {
			return persistenceError(ctx)
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_preparation_tasks WHERE station_id=? AND state='prepared'`, stationID).Scan(&page.PreparedCount); err != nil {
			return persistenceError(ctx)
		}
		if cursor != nil {
			var cursorStation catalog.ID
			if err := tx.QueryRowContext(ctx, `SELECT station_id FROM order_preparation_tasks WHERE id=?`, cursor.TaskID).Scan(&cursorStation); err != nil || cursorStation != stationID {
				return ErrInvalidCommand
			}
		}
		cursorClause := ""
		args := []any{stationID}
		if cursor != nil {
			if lane == "active" {
				cursorClause = ` AND (CASE task.state WHEN 'in_progress' THEN 0 ELSE 1 END>? OR (CASE task.state WHEN 'in_progress' THEN 0 ELSE 1 END=? AND (task.created_at>? OR (task.created_at=? AND task.id>?))))`
			} else {
				cursorClause = ` AND (task.created_at>? OR (task.created_at=? AND task.id>?))`
			}
			if lane == "active" {
				args = append(args, cursor.Rank, cursor.Rank, cursor.CreatedAt, cursor.CreatedAt, cursor.TaskID)
			} else {
				args = append(args, cursor.CreatedAt, cursor.CreatedAt, cursor.TaskID)
			}
		}
		args = append(args, preparationQueuePageSize+1)
		orderBy := `CASE task.state WHEN 'in_progress' THEN 0 ELSE 1 END,task.created_at,task.id`
		if lane != "active" {
			orderBy = `task.created_at,task.id`
		}
		rows, err := tx.QueryContext(ctx, `SELECT task.id,task.station_code,task.step_code,coalesce(table_row.display_name,''),round.modality_code,snapshot.product_name_snapshot,snapshot.applied_options_json,snapshot.quantity,task.state,task.version,task.created_at FROM order_preparation_tasks task JOIN order_preparation_line_snapshots snapshot ON snapshot.line_id=task.line_id JOIN order_preparation_rounds round ON round.id=snapshot.round_id LEFT JOIN dining_tables table_row ON table_row.id=round.table_id WHERE task.station_id=? AND `+statePredicate+cursorClause+` ORDER BY `+orderBy+` LIMIT ?`, args...)
		if err != nil {
			return persistenceError(ctx)
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Tasks) == preparationQueuePageSize {
				page.HasMore = true
				break
			}
			var item PreparationQueueItem
			var appliedJSON string
			if err := rows.Scan(&item.TaskID, &item.StationCode, &item.StepCode, &item.Table, &item.Modality, &item.Product, &appliedJSON, &item.Quantity, &item.State, &item.Version, &item.CreatedAt); err != nil {
				return persistenceError(ctx)
			}
			var snapshots []AppliedOptionSnapshot
			if err := json.Unmarshal([]byte(appliedJSON), &snapshots); err != nil {
				return ErrPersistence
			}
			item.Options = make([]PreparationOptionSnapshot, 0, len(snapshots))
			for _, option := range snapshots {
				item.Options = append(item.Options, PreparationOptionSnapshot{GroupName: option.GroupName, OptionName: option.OptionName})
			}
			page.Tasks = append(page.Tasks, item)
		}
		if err := rows.Err(); err != nil {
			return persistenceError(ctx)
		}
		if page.HasMore && len(page.Tasks) > 0 {
			last := page.Tasks[len(page.Tasks)-1]
			rank := 0
			if lane == "active" && last.State == "pending" {
				rank = 1
			}
			encoded, err := json.Marshal(preparationQueueCursor{Version: 1, StationID: stationID, Lane: lane, Rank: rank, CreatedAt: last.CreatedAt, TaskID: last.TaskID})
			if err != nil {
				return ErrPersistence
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
		}
		return nil
	})
	if err != nil {
		return PreparationQueuePage{}, err
	}
	return page, nil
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
	return service.executePreparationTask(ctx, token, taskID, authorization.PermissionOrdersPreparationWork, "orders.preparation.task.transition", key, intent,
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

// executePreparationTask checks current station membership inside the same
// lease transaction before looking up an idempotency record. Revoked members
// therefore cannot recover a previously persisted response.
func (service *Service) executePreparationTask(ctx context.Context, token authentication.SessionToken, taskID catalog.ID, permission authorization.Permission, operation, key string, intent any, apply func(context.Context, *sql.Tx, catalog.ID, string) (MutationResult, error)) (MutationResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return MutationResult{}, ErrInvalidService
	}
	if !validKey(key) || apply == nil {
		return MutationResult{}, ErrInvalidCommand
	}
	hash, err := requestHash(operation, key, intent)
	if err != nil {
		return MutationResult{}, ErrInvalidCommand
	}
	var result MutationResult
	err = service.lease.Transaction(ctx, func(tx *sql.Tx) error {
		authenticated, err := service.sessions.Validate(ctx, tx, token)
		if err != nil {
			return err
		}
		principal, policy, err := identity.ResolveForInstallation(ctx, tx, authenticated.ActorID, service.lease, nil)
		if err != nil {
			return persistenceError(ctx)
		}
		if !authorization.Evaluate(policy, &principal, permission).Allowed {
			return ErrForbidden
		}
		actor, err := catalog.ParseID(string(principal.UserID()))
		if err != nil {
			return ErrForbidden
		}
		var stationID catalog.ID
		if err := tx.QueryRowContext(ctx, `SELECT station_id FROM order_preparation_tasks WHERE id=?`, taskID).Scan(&stationID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return persistenceError(ctx)
		}
		if err := authorizePreparationStation(ctx, tx, actor, stationID, permission); err != nil {
			return err
		}
		scope := accountScopePrefix + actor.String()
		var previous []byte
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT request_hash,response_json FROM idempotency_records WHERE scope=? AND idempotency_key=?`, scope, key).Scan(&previous, &saved)
		if err == nil {
			if !bytes.Equal(previous, hash[:]) {
				return ErrIdempotencyConflict
			}
			if decodeMutationResult(saved, &result) != nil {
				return ErrPersistence
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return persistenceError(ctx)
		}
		at := time.Now().UTC().Format(time.RFC3339Nano)
		result, err = apply(ctx, tx, actor, at)
		if err != nil {
			return err
		}
		response, err := json.Marshal(result)
		if err != nil {
			return ErrPersistence
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records(scope,idempotency_key,request_hash,response_json,created_at) VALUES(?,?,?,?,?)`, scope, key, hash[:], string(response), at); err != nil {
			return persistenceError(ctx)
		}
		return nil
	})
	if err != nil {
		return MutationResult{}, err
	}
	return result, nil
}

type ReconcilePreparationTaskResult struct {
	Confirmed bool            `json:"confirmed"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// ReconcilePreparationTask is read-only and requires the current work grant and
// the exact transition intent. A missing or mismatched key remains inconclusive.
func (service *Service) ReconcilePreparationTask(ctx context.Context, token authentication.SessionToken, expectedStationID, key, rawTaskID string, expectedVersion int64, nextState string) (ReconcilePreparationTaskResult, error) {
	if service == nil || service.lease == nil || service.sessions == nil || ctx == nil {
		return ReconcilePreparationTaskResult{}, ErrInvalidService
	}
	taskID, err := parseID(rawTaskID)
	expectedStation, stationErr := parseID(expectedStationID)
	if err != nil || stationErr != nil || !validKey(key) || expectedVersion <= 0 || !validPreparationTransition(nextState) {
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
		var stationID catalog.ID
		if err := tx.QueryRowContext(ctx, `SELECT station_id FROM order_preparation_tasks WHERE id=?`, taskID).Scan(&stationID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return persistenceError(ctx)
		}
		if stationID != expectedStation {
			return ErrNotFound
		}
		if err := authorizePreparationStation(ctx, tx, actor, stationID, authorization.PermissionOrdersPreparationWork); err != nil {
			return err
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
