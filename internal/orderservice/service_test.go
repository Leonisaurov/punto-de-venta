package orderservice

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalog"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	orderTestActorA = "00000000000000000000000000000101"
	orderTestActorB = "00000000000000000000000000000102"
	orderTestRoleA  = "00000000000000000000000000000111"
	orderTestRoleB  = "00000000000000000000000000000112"
	orderTestPhrase = "synthetic order fixture unlock phrase"
)

type orderFixture struct {
	vault       *keycustody.Vault
	path        string
	categoryID  catalog.ID
	productID   catalog.ID
	freeID      catalog.ID
	actorA      identity.ActorID
	actorB      identity.ActorID
	credentialA credential.CredentialID
	credentialB credential.CredentialID
}

func newOrderFixture(t *testing.T, price, freePrice int64) *orderFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orders-synthetic-installation")
	vault, _, err := keycustody.Initialize(ctx, path, orderTestPhrase)
	if err != nil {
		t.Fatalf("initialize encrypted order fixture: %v", err)
	}
	actorA, _ := identity.ParseActorID(orderTestActorA)
	actorB, _ := identity.ParseActorID(orderTestActorB)
	categoryID, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	productID, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	freeID, err := catalog.NewID()
	if err != nil {
		t.Fatal(err)
	}
	currency, err := money.NewCurrency("MXN", 2)
	if err != nil {
		t.Fatal(err)
	}
	productPrice, err := money.New(price, currency)
	if err != nil {
		t.Fatal(err)
	}
	freeProductPrice, err := money.New(freePrice, currency)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			for _, role := range []struct {
				id, name string
				actor    identity.ActorID
			}{{orderTestRoleA, "fixture-a", actorA}, {orderTestRoleB, "fixture-b", actorB}} {
				if _, err := tx.ExecContext(ctx, `INSERT INTO roles(role_id,name,is_enabled) VALUES(?,?,1)`, role.id, role.name); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO actors(actor_id,role_id,is_enabled) VALUES(?,?,1)`, role.actor, role.id); err != nil {
					return err
				}
				for _, permission := range []authorization.Permission{authorization.PermissionOrdersDraftEdit, authorization.PermissionOrdersRead, authorization.PermissionOrdersConfirm, authorization.PermissionOrdersTableManage, authorization.PermissionOrdersTableAssign, authorization.PermissionOrdersConfirmedLineMove, authorization.PermissionInventoryManage, authorization.PermissionCatalogRead, authorization.PermissionCatalogEdit, authorization.PermissionCatalogPriceModify, authorization.PermissionCatalogArchive} {
					if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, role.id, string(permission)); err != nil {
						return err
					}
				}
			}
			if err := catalog.InsertCategory(ctx, tx, catalog.Category{ID: categoryID, Name: "Synthetic order category", IsActive: true, Version: 1}); err != nil {
				return err
			}
			if err := catalog.InsertProduct(ctx, tx, catalog.Product{ID: productID, Name: "Synthetic product", CategoryID: categoryID, BasePrice: productPrice, IsActive: true, Version: 1}); err != nil {
				return err
			}
			return catalog.InsertProduct(ctx, tx, catalog.Product{ID: freeID, Name: "Synthetic free item", CategoryID: categoryID, BasePrice: freeProductPrice, IsActive: true, Version: 1})
		})
	}); err != nil {
		t.Fatalf("seed fictitious actors, permissions and products: %v", err)
	}
	fixture := &orderFixture{vault: vault, path: path, categoryID: categoryID, productID: productID, freeID: freeID, actorA: actorA, actorB: actorB}
	t.Cleanup(func() { _ = fixture.vault.Close() })
	return fixture
}

func (fixture *orderFixture) withServices(t *testing.T, fn func(context.Context, *keycustody.StoreLease, *Service, *catalogservice.SessionReader, authentication.SessionToken, authentication.SessionToken) error) {
	t.Helper()
	ctx := context.Background()
	err := fixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return fmt.Errorf("create fixture verifier: %w", err)
		}
		if fixture.credentialA == "" {
			fixture.credentialA, err = verifier.CreatePasswordCredential(ctx, fixture.actorA, "synthetic operator alpha password")
			if err != nil {
				return err
			}
		}
		if fixture.credentialB == "" {
			fixture.credentialB, err = verifier.CreatePasswordCredential(ctx, fixture.actorB, "synthetic operator beta password")
			if err != nil {
				return err
			}
		}
		config := authentication.SyntheticConfig()
		// Order fixtures have a fresh vault and Session service each time, but
		// share this process-local limiter key so the authentication registry's
		// deliberately small 16-installation test bound is not consumed by
		// sequential tests. Cross-installation identity behavior is covered by
		// authentication's dedicated tests.
		config.InstallationScope = "orderservice-synthetic-test"
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return fmt.Errorf("create fixture auth service: %w", err)
		}
		defer sessions.Close()
		tokenA, err := sessions.Login(ctx, fixture.credentialA, "synthetic operator alpha password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return fmt.Errorf("login fixture actor A: %w", err)
		}
		tokenB, err := sessions.Login(ctx, fixture.credentialB, "synthetic operator beta password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return fmt.Errorf("login fixture actor B: %w", err)
		}
		currency, err := money.NewCurrency("MXN", 2)
		if err != nil {
			return err
		}
		service, err := New(lease, sessions, currency)
		if err != nil {
			return err
		}
		catalogReader, err := catalogservice.NewSessionReader(lease, sessions, currency)
		if err != nil {
			return err
		}
		return fn(ctx, lease, service, catalogReader, tokenA, tokenB)
	})
	if err != nil {
		t.Fatalf("order fixture setup failed: %v", err)
	}
}

func TestDraftAccountsKeepVersionsPriceSnapshotsAndConcurrentOperatorChanges(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	var savedAccount Account
	var savedAdd MutationResult
	var originalLine DraftLine
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "open-alpha")
		if err != nil {
			return err
		}
		savedAccount = account
		if account.Status != "open" || account.Version != 1 || account.OpenedBy.String() != orderTestActorA || account.CurrencyCode != "MXN" || account.Modality != ModalityUnassigned {
			return fmt.Errorf("account opening snapshot = %+v", account)
		}
		view, err := service.ReadAccount(ctx, tokenB, account.ID.String())
		if err != nil || view.Account.ID != account.ID || len(view.Lines) != 0 || view.TotalMinor != 0 {
			return fmt.Errorf("other authorized operator could not read shared open account: view=%+v err=%v", view, err)
		}
		first, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-first", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2})
		if err != nil {
			return err
		}
		originalLine = *first.Line
		if first.TotalMinor != 250 || first.AccountVersion != 2 || first.Line.UnitPriceMinor != 125 || first.Line.ProductVersion != 1 {
			return fmt.Errorf("first draft line snapshot = %+v", first)
		}
		if _, err := catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.price.modify", Key: "price-change", ID: fixture.productID.String(), ExpectedVersion: 1, PriceMinor: 550, CurrencyCode: "MXN", CurrencyScale: 2}); err != nil {
			return fmt.Errorf("authorized synthetic price change: %w", err)
		}
		second, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-after-price", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1})
		if err != nil {
			return err
		}
		if second.TotalMinor != 800 || second.Line.UnitPriceMinor != 550 || second.Line.ProductVersion != 2 || originalLine.UnitPriceMinor != 125 {
			return fmt.Errorf("price history changed across lines: first=%+v second=%+v", originalLine, second)
		}
		// A free item is represented as a line and contributes exact zero.
		free, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-free", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 4})
		if err != nil {
			return err
		}
		if free.TotalMinor != 800 || free.Line.LineTotalMinor != 0 {
			return fmt.Errorf("free draft line was not preserved exactly: %+v", free)
		}
		start := make(chan struct{})
		type outcome struct {
			result    MutationResult
			err       error
			operation string
		}
		results := make(chan outcome, 2)
		go func() {
			<-start
			r, e := service.UpdateDraftLine(ctx, tokenA, UpdateDraftLineCommand{Key: "simultaneous-edit", AccountID: account.ID.String(), ExpectedAccountVersion: 4, LineID: originalLine.ID.String(), ExpectedLineVersion: 1, Quantity: 3})
			results <- outcome{r, e, "edit"}
		}()
		go func() {
			<-start
			r, e := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "simultaneous-add", AccountID: account.ID.String(), ExpectedAccountVersion: 4, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1})
			results <- outcome{r, e, "add"}
		}()
		close(start)
		a, b := <-results, <-results
		if (a.err == nil) == (b.err == nil) {
			return fmt.Errorf("concurrent draft operations must have one version winner: %v / %v", a.err, b.err)
		}
		winner, loser := a, b
		if winner.err != nil {
			winner, loser = b, a
		}
		if !errors.Is(loser.err, ErrVersionConflict) {
			return fmt.Errorf("stale concurrent operation error = %v", loser.err)
		}
		if winner.operation == "edit" {
			loser.result, loser.err = service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "retry-add-after-refresh", AccountID: account.ID.String(), ExpectedAccountVersion: 5, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1})
		} else {
			loser.result, loser.err = service.UpdateDraftLine(ctx, tokenA, UpdateDraftLineCommand{Key: "retry-edit-after-refresh", AccountID: account.ID.String(), ExpectedAccountVersion: 5, LineID: originalLine.ID.String(), ExpectedLineVersion: 1, Quantity: 3})
		}
		if loser.err != nil {
			return fmt.Errorf("refreshed second operator intent: %w", loser.err)
		}
		// Final current draft total is 3*125 + 550 + 0 + 550.
		if loser.result.TotalMinor != 1475 || loser.result.AccountVersion != 6 {
			return fmt.Errorf("collaborative draft total/version = %d/%d", loser.result.TotalMinor, loser.result.AccountVersion)
		}
		// Concurrent replay from the same actor/key/intent produces one line/effect.
		command := AddDraftLineCommand{Key: "concurrent-replay", AccountID: account.ID.String(), ExpectedAccountVersion: 6, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 2}
		start = make(chan struct{})
		results = make(chan outcome, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				r, e := service.AddDraftLine(ctx, tokenB, command)
				results <- outcome{r, e, "replay"}
			}()
		}
		close(start)
		replayA, replayB := <-results, <-results
		if replayA.err != nil || replayB.err != nil || replayA.result.Line == nil || replayB.result.Line == nil || !reflect.DeepEqual(*replayA.result.Line, *replayB.result.Line) {
			return fmt.Errorf("same-key replay mismatch: %v %v", replayA.err, replayB.err)
		}
		if replayA.result.AccountVersion != 7 || replayA.result.TotalMinor != 1475 {
			return fmt.Errorf("concurrent replay changed account: %+v", replayA.result)
		}
		if _, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: command.Key, AccountID: command.AccountID, ExpectedAccountVersion: command.ExpectedAccountVersion, ProductID: command.ProductID, ExpectedProductVersion: command.ExpectedProductVersion, Quantity: command.Quantity + 1}); !errors.Is(err, ErrIdempotencyConflict) {
			return fmt.Errorf("changed command with same actor/key error = %v", err)
		}
		// A stale account version is explicit and never silently overwrites.
		if _, err := service.UpdateDraftLine(ctx, tokenA, UpdateDraftLineCommand{Key: "stale-edit", AccountID: account.ID.String(), ExpectedAccountVersion: 6, LineID: originalLine.ID.String(), ExpectedLineVersion: 2, Quantity: 4}); !errors.Is(err, ErrVersionConflict) {
			return fmt.Errorf("stale account version error = %v", err)
		}
		var lineCount int
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_draft_lines WHERE account_id=?`, account.ID).Scan(&lineCount)
		}); err != nil {
			return err
		}
		if lineCount != 5 {
			return fmt.Errorf("draft line count after collaboration/replay = %d; want 5", lineCount)
		}
		view, err = service.ReadAccount(ctx, tokenB, account.ID.String())
		if err != nil || view.Account.Version != 7 || view.TotalMinor != 1475 || len(view.Lines) != 5 {
			return fmt.Errorf("collaborative read snapshot = %+v err=%v", view, err)
		}
		var savedQuantity, savedPrice, savedProductVersion, savedLineVersion int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT quantity,unit_price_minor,product_version,version FROM order_draft_lines WHERE id=?`, originalLine.ID).Scan(&savedQuantity, &savedPrice, &savedProductVersion, &savedLineVersion)
		}); err != nil {
			return err
		}
		if savedQuantity != 3 || savedPrice != 125 || savedProductVersion != 1 || savedLineVersion != 2 {
			return fmt.Errorf("edited line lost captured catalog/history snapshot: quantity=%d price=%d product-version=%d line-version=%d", savedQuantity, savedPrice, savedProductVersion, savedLineVersion)
		}
		var auditDetails string
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT details_json FROM audit_records WHERE entity_type='order_draft_line' AND entity_id=? AND action='orders.draft_line.updated'`, originalLine.ID).Scan(&auditDetails)
		}); err != nil {
			return err
		}
		if !strings.Contains(auditDetails, `"quantity":2`) || !strings.Contains(auditDetails, `"quantity":3`) {
			return fmt.Errorf("line edit audit lacks before/after history: %s", auditDetails)
		}
		savedAdd = replayA.result
		return nil
	})
	// Reopening the encrypted vault and authenticating again preserves the same
	// idempotent response and historical snapshots; sessions themselves are not persisted.
	if err := fixture.vault.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := keycustody.Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.UnlockOwner(context.Background(), orderTestPhrase); err != nil {
		t.Fatal(err)
	}
	fixture.vault = reopened
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "open-alpha")
		if err != nil {
			return err
		}
		if account.ID != savedAccount.ID {
			return errors.New("account replay after reopen returned another account")
		}
		replay, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "concurrent-replay", AccountID: account.ID.String(), ExpectedAccountVersion: 6, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 2})
		if err != nil {
			return err
		}
		if replay.Line == nil || savedAdd.Line == nil || !reflect.DeepEqual(*replay.Line, *savedAdd.Line) || replay.TotalMinor != 1475 {
			return errors.New("same-key result did not survive encrypted vault reopen")
		}
		return nil
	})
}

func TestAddDraftLineRequiresPreparedProductVersionAndReplaysExactQuote(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "quote-account")
		if err != nil {
			return err
		}
		prepared := AddDraftLineCommand{Key: "prepared-product-v1", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2}

		// A second operator changes the quote after A prepared it. A's delayed
		// command must conflict before any account/line/audit/outbox/idempotency write.
		if _, err := catalogReader.Mutate(ctx, tokenB, catalogservice.SessionCommand{Operation: "product.price.modify", Key: "quote-v2", ID: fixture.productID.String(), ExpectedVersion: 1, PriceMinor: 550, CurrencyCode: "MXN", CurrencyScale: 2}); err != nil {
			return fmt.Errorf("operator B price update: %w", err)
		}
		before := map[string]int64{}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			for _, table := range []string{"order_accounts", "order_draft_lines", "audit_records", "outbox_events", "idempotency_records"} {
				var count int64
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
					return err
				}
				before[table] = count
			}
			return nil
		}); err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, tokenA, prepared); !errors.Is(err, ErrVersionConflict) {
			return fmt.Errorf("stale prepared product quote error = %v", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			for table, expected := range before {
				var actual int64
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&actual); err != nil {
					return err
				}
				if actual != expected {
					return fmt.Errorf("stale quote wrote %s: %d -> %d", table, expected, actual)
				}
			}
			var version int64
			if err := tx.QueryRowContext(ctx, `SELECT version FROM order_accounts WHERE id=?`, account.ID).Scan(&version); err != nil {
				return err
			}
			if version != 1 {
				return fmt.Errorf("stale quote changed account version to %d", version)
			}
			return nil
		}); err != nil {
			return err
		}

		// A refreshed, explicitly reviewed quote may now be submitted. The exact
		// committed command remains replayable after another catalog change.
		prepared.ExpectedProductVersion = 2
		committed, err := service.AddDraftLine(ctx, tokenA, prepared)
		if err != nil {
			return fmt.Errorf("fresh quote add: %w", err)
		}
		if committed.Line.UnitPriceMinor != 550 || committed.TotalMinor != 1100 || committed.Line.ProductVersion != 2 {
			return fmt.Errorf("fresh quote snapshot = %+v", committed)
		}
		if _, err := catalogReader.Mutate(ctx, tokenB, catalogservice.SessionCommand{Operation: "product.price.modify", Key: "quote-v3", ID: fixture.productID.String(), ExpectedVersion: 2, PriceMinor: 900, CurrencyCode: "MXN", CurrencyScale: 2}); err != nil {
			return fmt.Errorf("operator B second price update: %w", err)
		}
		replay, err := service.AddDraftLine(ctx, tokenA, prepared)
		if err != nil || replay.Line == nil || replay.Line.ID != committed.Line.ID || replay.Line.UnitPriceMinor != 550 || replay.TotalMinor != 1100 {
			return fmt.Errorf("exact replay did not recover prior quote result: result=%+v err=%v", replay, err)
		}
		changed := prepared
		changed.ExpectedProductVersion = 3
		if _, err := service.AddDraftLine(ctx, tokenA, changed); !errors.Is(err, ErrIdempotencyConflict) {
			return fmt.Errorf("same key with changed quote version error = %v", err)
		}
		return nil
	})
}

func TestAddDraftLineRejectsArchivedProductWithoutDomainEffects(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "archived-quote-account")
		if err != nil {
			return err
		}
		if _, err := catalogReader.Mutate(ctx, tokenB, catalogservice.SessionCommand{Operation: "product.archive", Key: "archive-quote-product", ID: fixture.productID.String(), ExpectedVersion: 1}); err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "archived-quote-attempt", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1}); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("archived product error = %v", err)
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var lines int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_draft_lines`).Scan(&lines); err != nil {
				return err
			}
			if lines != 0 {
				return fmt.Errorf("archived quote created %d lines", lines)
			}
			var version int64
			if err := tx.QueryRowContext(ctx, `SELECT version FROM order_accounts WHERE id=?`, account.ID).Scan(&version); err != nil {
				return err
			}
			if version != 1 {
				return fmt.Errorf("archived quote changed account version to %d", version)
			}
			var records int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency_records WHERE idempotency_key='archived-quote-attempt'`).Scan(&records); err != nil {
				return err
			}
			if records != 0 {
				return fmt.Errorf("archived quote stored %d idempotency records", records)
			}
			return nil
		})
	})
}

func TestProductChoicesDefaultsSnapshotsAndExactMoneySerialization(t *testing.T) {
	fixture := newOrderFixture(t, 9007199254740993, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "choices-account")
		if err != nil {
			return err
		}
		initialCatalog, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		if !slices.Contains(initialCatalog.Permissions, authorization.PermissionCatalogEdit) {
			return fmt.Errorf("fixture lacks catalog.edit permission: %+v", initialCatalog.Permissions)
		}
		configured, err := catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choices-v1", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{
			{Name: "Tamaño", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Regular", Default: true}, {Name: "Grande", PriceDeltaMinor: 200}}},
			{Name: "Extras", MinSelections: 0, MaxSelections: 2, Options: []catalogservice.ChoiceOptionInput{{Name: "Queso", PriceDeltaMinor: 50}, {Name: "Salsa", PriceDeltaMinor: -25}}},
		}})
		if err != nil {
			return fmt.Errorf("configure product choices: %w", err)
		}
		var update struct {
			Product struct {
				Version string `json:"version"`
			} `json:"product"`
		}
		if err := json.Unmarshal(configured, &update); err != nil || update.Product.Version != "2" {
			return fmt.Errorf("choice replacement product version = %s, err=%v", update.Product.Version, err)
		}
		catalogState, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		var size, extras catalogservice.ChoiceGroup
		for _, group := range catalogState.ChoiceGroups {
			if group.ProductID == fixture.productID {
				if group.Name == "Tamaño" {
					size = group
				}
				if group.Name == "Extras" {
					extras = group
				}
			}
		}
		if size.ID == "" || extras.ID == "" {
			return fmt.Errorf("active configured groups missing: %+v", catalogState.ChoiceGroups)
		}
		var regular catalogservice.ChoiceOption
		var large, salsa catalogservice.ChoiceOption
		for _, option := range size.Options {
			if option.Name == "Regular" {
				regular = option
			}
			if option.Name == "Grande" {
				large = option
			}
		}
		for _, option := range extras.Options {
			if option.Name == "Salsa" {
				salsa = option
			}
		}
		if regular.ID == "" || large.ID == "" || salsa.ID == "" || !regular.IsDefault {
			return errors.New("choice defaults or options were not read back")
		}
		first, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-default", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1})
		if err != nil {
			return fmt.Errorf("add with valid default: %w", err)
		}
		if first.Line.UnitPriceMinor != 9007199254740993 || first.Line.ProductVersion != 2 || len(first.Line.AppliedOptions) != 1 || first.Line.AppliedOptions[0].OptionName != "Regular" {
			return fmt.Errorf("default snapshot = %+v", first.Line)
		}
		encoded, err := json.Marshal(first)
		if err != nil {
			return err
		}
		if !strings.Contains(string(encoded), `"unit_price_minor":"9007199254740993"`) || !strings.Contains(string(encoded), `"total_minor":"9007199254740993"`) {
			return fmt.Errorf("exact money was not serialized as decimal strings: %s", encoded)
		}
		second, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "choice-custom", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 2, Selections: []ChoiceSelection{{GroupID: size.ID.String(), OptionIDs: []string{large.ID.String()}}, {GroupID: extras.ID.String(), OptionIDs: []string{salsa.ID.String()}}}})
		if err != nil {
			return fmt.Errorf("add explicit choices: %w", err)
		}
		if second.Line.UnitPriceMinor != 9007199254741168 || second.Line.LineTotalMinor != 18014398509482336 || len(second.Line.AppliedOptions) != 2 {
			return fmt.Errorf("selected modifiers exact price = %+v", second.Line)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-duplicate-option", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: size.ID.String(), OptionIDs: []string{regular.ID.String(), regular.ID.String()}}}}); !errors.Is(err, ErrInvalidChoice) {
			return fmt.Errorf("duplicate option selection error = %v", err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-wrong-group", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: extras.ID.String(), OptionIDs: []string{large.ID.String()}}}}); !errors.Is(err, ErrInvalidChoice) {
			return fmt.Errorf("cross-group option error = %v", err)
		}
		if _, err := catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choices-no-default", ID: fixture.productID.String(), ExpectedVersion: 2, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Preparación", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Plancha"}, {Name: "Horno"}}}}}); err != nil {
			return fmt.Errorf("replace choice rules: %w", err)
		}
		updated, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		var prep catalogservice.ChoiceGroup
		for _, group := range updated.ChoiceGroups {
			if group.ProductID == fixture.productID && group.Name == "Preparación" {
				prep = group
			}
		}
		if prep.ID == "" {
			return errors.New("replacement choice rule missing")
		}
		// Missing mandatory selection fails closed; an explicit valid choice
		// succeeds only with the new product version and preserves old snapshots.
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-required", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.productID.String(), ExpectedProductVersion: 3, Quantity: 1}); !errors.Is(err, ErrChoiceRequired) {
			return fmt.Errorf("missing required selection error = %v", err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-inactive-old-option", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.productID.String(), ExpectedProductVersion: 3, Quantity: 1, Selections: []ChoiceSelection{{GroupID: size.ID.String(), OptionIDs: []string{regular.ID.String()}}}}); !errors.Is(err, ErrInvalidChoice) {
			return fmt.Errorf("inactive previous option error = %v", err)
		}
		var plancha catalogservice.ChoiceOption
		for _, option := range prep.Options {
			if option.Name == "Plancha" {
				plancha = option
			}
		}
		last, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-required-explicit", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.productID.String(), ExpectedProductVersion: 3, Quantity: 1, Selections: []ChoiceSelection{{GroupID: prep.ID.String(), OptionIDs: []string{plancha.ID.String()}}}})
		if err != nil {
			return fmt.Errorf("explicit mandatory selection: %w", err)
		}
		view, err := service.ReadAccount(ctx, tokenB, account.ID.String())
		if err != nil {
			return err
		}
		if len(view.Lines) != 3 || view.Lines[0].AppliedOptions[0].OptionName != "Regular" || !hasAppliedOption(view.Lines[1], "Grande") || !hasAppliedOption(view.Lines[1], "Salsa") || last.Line.ProductVersion != 3 {
			return fmt.Errorf("historical choice snapshot changed: %+v", view.Lines)
		}
		return nil
	})
}

func hasAppliedOption(line DraftLine, name string) bool {
	for _, option := range line.AppliedOptions {
		if option.OptionName == name {
			return true
		}
	}
	return false
}

func TestExplicitEmptyChoiceDoesNotReapplyDefault(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, _ *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "explicit-empty-account")
		if err != nil {
			return err
		}
		_, err = catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "explicit-empty-rules", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Extra opcional", MinSelections: 0, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Extra", PriceDeltaMinor: 200, Default: true}}}, {Name: "Obligatorio", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Uno", Default: true}}}}})
		if err != nil {
			return err
		}
		state, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		var optional, required catalogservice.ChoiceGroup
		for _, group := range state.ChoiceGroups {
			if group.ProductID == fixture.productID {
				if group.Name == "Extra opcional" {
					optional = group
				}
				if group.Name == "Obligatorio" {
					required = group
				}
			}
		}
		if optional.ID == "" || required.ID == "" {
			return errors.New("choice fixture groups missing")
		}
		// Omitted optional group applies its default, while an explicitly
		// empty selection means the operator chose none and must suppress it.
		defaulted, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "explicit-empty-default", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: required.ID.String(), OptionIDs: []string{required.Options[0].ID.String()}}}})
		if err != nil || defaulted.Line.UnitPriceMinor != 325 || len(defaulted.Line.AppliedOptions) != 2 {
			return fmt.Errorf("omitted optional group should apply default: result=%+v err=%v", defaulted, err)
		}
		// Duplicate explicit-empty group entries remain invalid.
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "explicit-empty-duplicate", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: optional.ID.String()}, {GroupID: optional.ID.String()}}}); !errors.Is(err, ErrInvalidChoice) {
			return fmt.Errorf("duplicate empty group error=%v", err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "explicit-empty-required", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: required.ID.String()}}}); !errors.Is(err, ErrChoiceRequired) {
			return fmt.Errorf("explicitly empty required group error=%v", err)
		}
		withoutExtra, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "explicit-empty-no-default", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: optional.ID.String(), OptionIDs: []string{}}, {GroupID: required.ID.String(), OptionIDs: []string{required.Options[0].ID.String()}}}})
		if err != nil || withoutExtra.Line.UnitPriceMinor != 125 || len(withoutExtra.Line.AppliedOptions) != 1 {
			return fmt.Errorf("explicit empty optional group reapplied its default: result=%+v err=%v", withoutExtra, err)
		}
		return nil
	})
}

func TestChoiceReplacementRequiresCurrentCatalogAndPricePermissions(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, _ *Service, catalogReader *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		command := catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choice-dual-permission", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Default con precio", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Más", PriceDeltaMinor: 200, Default: true}}}}}
		if _, err := catalogReader.Mutate(ctx, tokenA, command); err != nil {
			return fmt.Errorf("both permissions should authorize rule replacement: %w", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, string(authorization.PermissionCatalogPriceModify))
			return err
		}); err != nil {
			return err
		}
		command.ExpectedVersion = 2
		command.Key = "choice-denied-fresh"
		if _, err := catalogReader.Mutate(ctx, tokenA, command); !errors.Is(err, catalogservice.ErrForbidden) {
			return fmt.Errorf("choice replacement bypassed price permission after revocation: %v", err)
		}
		if result, err := catalogReader.Reconcile(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choice-dual-permission", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Default con precio", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Más", PriceDeltaMinor: 200, Default: true}}}}}); !errors.Is(err, catalogservice.ErrForbidden) || result.State != catalogservice.ReconciliationInconclusive {
			return fmt.Errorf("replay reconciliation bypassed current price permission: state=%v err=%v", result.State, err)
		}
		committed := catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choice-dual-permission", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Default con precio", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Más", PriceDeltaMinor: 200, Default: true}}}}}
		if _, err := catalogReader.Mutate(ctx, tokenA, committed); !errors.Is(err, catalogservice.ErrForbidden) {
			return fmt.Errorf("exact replay bypassed current price permission: %v", err)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants(role_id,permission_id) VALUES(?,?)`, orderTestRoleA, string(authorization.PermissionCatalogPriceModify)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, string(authorization.PermissionCatalogEdit))
			return err
		}); err != nil {
			return err
		}
		if _, err := catalogReader.Mutate(ctx, tokenA, committed); !errors.Is(err, catalogservice.ErrForbidden) {
			return fmt.Errorf("exact replay bypassed current catalog.edit permission: %v", err)
		}
		if result, err := catalogReader.Reconcile(ctx, tokenA, committed); !errors.Is(err, catalogservice.ErrForbidden) || result.State != catalogservice.ReconciliationInconclusive {
			return fmt.Errorf("reconciliation bypassed current catalog.edit permission: state=%v err=%v", result.State, err)
		}
		return nil
	})
}

func TestV7IdempotencyResultsSurviveV8MigrationAndReconcileReadOnly(t *testing.T) {
	fixture := newOrderFixture(t, 550, 0)
	var accountID catalog.ID
	var legacyAdd AddDraftLineCommand
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "audit-v7-open")
		if err != nil {
			return err
		}
		accountID = account.ID
		legacyAdd = AddDraftLineCommand{Key: "audit-v7-line", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2}
		v7Add := legacyAdd
		v7Add.ExpectedProductVersion = 0
		added, err := service.AddDraftLine(ctx, tokenA, legacyAdd)
		if err != nil {
			return err
		}
		if added.TotalMinor != 1100 || added.Line.UnitPriceMinor != 550 {
			return fmt.Errorf("seed v7 committed result=%+v", added)
		}
		// Model the exact v7 response encoding: integer JSON numbers, not v8
		// decimal strings. The authenticated encrypted Vault is then closed.
		legacyResponse := map[string]any{"account_id": added.AccountID, "account_version": added.AccountVersion, "total_minor": added.TotalMinor, "currency_code": added.CurrencyCode, "currency_scale": added.CurrencyScale, "line": map[string]any{"id": added.Line.ID, "account_id": added.Line.AccountID, "product_id": added.Line.ProductID, "product_version": added.Line.ProductVersion, "product_name": added.Line.ProductName, "quantity": added.Line.Quantity, "unit_price_minor": added.Line.UnitPriceMinor, "currency_code": added.Line.CurrencyCode, "currency_scale": added.Line.CurrencyScale, "line_total_minor": added.Line.LineTotalMinor, "version": added.Line.Version, "created_by": added.Line.CreatedBy, "updated_by": added.Line.UpdatedBy, "created_at": added.Line.CreatedAt, "updated_at": added.Line.UpdatedAt}}
		response, err := json.Marshal(legacyResponse)
		if err != nil {
			return err
		}
		legacyOpenResponse, err := json.Marshal(map[string]any{"account_id": account.ID, "account_version": account.Version, "total_minor": int64(0), "currency_code": account.CurrencyCode, "currency_scale": account.CurrencyScale, "account": map[string]any{"id": account.ID, "status": account.Status, "version": account.Version, "currency_code": account.CurrencyCode, "currency_scale": account.CurrencyScale, "opened_by": account.OpenedBy, "opened_at": account.OpenedAt}})
		if err != nil {
			return err
		}
		legacyHash := legacyAddDraftLineHash(v7Add)
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE idempotency_records SET response_json=? WHERE scope=? AND idempotency_key=?`, string(legacyOpenResponse), accountScopePrefix+orderTestActorA, "audit-v7-open"); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE idempotency_records SET request_hash=?,response_json=? WHERE scope=? AND idempotency_key=?`, legacyHash[:], string(response), accountScopePrefix+orderTestActorA, legacyAdd.Key)
			if err != nil {
				return err
			}
			for _, statement := range []string{`DROP TABLE IF EXISTS preparation_station_memberships`, `DROP TABLE IF EXISTS order_preparation_task_events`, `DROP TABLE IF EXISTS order_preparation_tasks`, `DROP TABLE IF EXISTS order_preparation_route_snapshots`, `DROP TABLE IF EXISTS product_preparation_routes`, `DROP TABLE IF EXISTS preparation_stations`, `DROP TABLE IF EXISTS order_preparation_line_snapshots`, `DROP TABLE IF EXISTS order_preparation_rounds`, `DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `ALTER TABLE order_accounts DROP COLUMN table_id`, `DROP TABLE inventory_reservations`, `DROP TABLE order_confirmation_lines`, `DROP TABLE order_confirmations`, `DROP TABLE product_inventory_state`, `DROP TABLE product_choice_options`, `DROP TABLE product_choice_groups`, `ALTER TABLE order_draft_lines DROP COLUMN applied_options_json`, `ALTER TABLE order_accounts DROP COLUMN modality_code`, `PRAGMA user_version=7`} {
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
	openedVault, err := keycustody.Open(fixture.path)
	if err != nil {
		t.Fatalf("reopen encrypted v7 vault: %v", err)
	}
	fixture.vault = openedVault
	if err := fixture.vault.UnlockOwner(context.Background(), orderTestPhrase); err != nil {
		t.Fatalf("unlock migrated synthetic v7 vault: %v", err)
	}
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		var version int
		err := lease.Transaction(ctx, func(tx *sql.Tx) error { return tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version) })
		if err != nil || version != 16 {
			return fmt.Errorf("schema after v7 migration=%d err=%v", version, err)
		}
		account, err := service.OpenAccount(ctx, tokenA, "audit-v7-open")
		if err != nil || account.ID != accountID || account.Modality != ModalityUnassigned {
			return fmt.Errorf("legacy account exact replay=%+v err=%v", account, err)
		}
		v7Add := legacyAdd
		v7Add.ExpectedProductVersion = 0
		reconciled, err := service.Reconcile(ctx, tokenA, v7Add)
		if err != nil || !reconciled.Confirmed {
			return fmt.Errorf("legacy add reconciliation=%+v err=%v", reconciled, err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, v7Add); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("legacy AddDraftLine accepted a read-only v7 request: %v", err)
		}
		versionedMismatch := legacyAdd
		versionedMismatch.ExpectedProductVersion = 999
		if result, err := service.Reconcile(ctx, tokenA, versionedMismatch); err != nil || result.Confirmed {
			return fmt.Errorf("positive current version incorrectly fell back to v7: result=%+v err=%v", result, err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, versionedMismatch); !errors.Is(err, ErrIdempotencyConflict) {
			return fmt.Errorf("versioned AddDraftLine fell back to the v7 fingerprint: %v", err)
		}
		changed := v7Add
		changed.Quantity = 3
		if changedResult, err := service.Reconcile(ctx, tokenA, changed); err != nil || changedResult.Confirmed {
			return fmt.Errorf("same legacy key/different intent was reconciled: result=%+v err=%v", changedResult, err)
		}
		missing := v7Add
		missing.Key = "audit-v7-missing"
		missing.ExpectedAccountVersion = 2
		countsBefore := int64(0)
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency_records WHERE idempotency_key=?`, missing.Key).Scan(&countsBefore)
		}); err != nil {
			return err
		}
		absent, err := service.Reconcile(ctx, tokenA, missing)
		if err != nil || absent.Confirmed || countsBefore != 0 {
			return fmt.Errorf("missing legacy reconciliation=%+v records=%d err=%v", absent, countsBefore, err)
		}
		// A new command after an inconclusive lookup writes only the current
		// versioned fingerprint; legacy compatibility is read-only.
		newCommand := missing
		newCommand.ExpectedProductVersion = 1
		newCommand.Quantity = 1
		if _, err := service.AddDraftLine(ctx, tokenA, newCommand); err != nil {
			return fmt.Errorf("current command after absent legacy lookup: %w", err)
		}
		currentHash, err := requestHash("order.draft_line.add", newCommand.Key, struct {
			Key                    string            `json:"key"`
			AccountID              catalog.ID        `json:"account_id"`
			ExpectedAccountVersion int64             `json:"expected_account_version"`
			ProductID              catalog.ID        `json:"product_id"`
			ExpectedProductVersion int64             `json:"expected_product_version"`
			Quantity               int64             `json:"quantity"`
			Selections             []ChoiceSelection `json:"selections"`
		}{newCommand.Key, accountID, 2, fixture.productID, 1, 1, nil})
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var stored []byte
			if err := tx.QueryRowContext(ctx, `SELECT request_hash FROM idempotency_records WHERE scope=? AND idempotency_key=?`, accountScopePrefix+orderTestActorA, newCommand.Key).Scan(&stored); err != nil {
				return err
			}
			if !bytes.Equal(stored, currentHash[:]) {
				return errors.New("new command wrote a legacy instead of current fingerprint")
			}
			var total int64
			var lines int64
			if err := tx.QueryRowContext(ctx, `SELECT sum(line_total_minor),count(*) FROM order_draft_lines WHERE account_id=?`, accountID).Scan(&total, &lines); err != nil {
				return err
			}
			if total != 1650 || lines != 2 {
				return fmt.Errorf("migration/replay duplicated or changed domain state: total=%d lines=%d", total, lines)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, string(authorization.PermissionOrdersDraftEdit)); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
		if result, err := service.Reconcile(ctx, tokenA, v7Add); !errors.Is(err, ErrForbidden) || result.Confirmed {
			return fmt.Errorf("revoked permission allowed legacy result reconciliation: %+v err=%v", result, err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, legacyAdd); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("revoked permission allowed versioned AddDraftLine: %v", err)
		}
		return nil
	})
}

func TestProductChoiceAdjustmentsRejectNegativePriceAndOverflow(t *testing.T) {
	fixture := newOrderFixture(t, 100, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "choice-range-account")
		if err != nil {
			return err
		}
		_, err = catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choice-range-config", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Ajuste", MinSelections: 0, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Descuento excesivo", PriceDeltaMinor: -101}, {Name: "Overflow", PriceDeltaMinor: math.MaxInt64}}}}})
		if err != nil {
			return fmt.Errorf("configure adjustment boundaries: %w", err)
		}
		state, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		group := state.ChoiceGroups[0]
		_, err = catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "choice-other-product", ID: fixture.freeID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Otro producto", MinSelections: 0, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Opción"}}}}})
		if err != nil {
			return fmt.Errorf("configure other product choice: %w", err)
		}
		otherState, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		var foreignGroup catalogservice.ChoiceGroup
		for _, candidate := range otherState.ChoiceGroups {
			if candidate.ProductID == fixture.freeID {
				foreignGroup = candidate
			}
		}
		if foreignGroup.ID == "" {
			return errors.New("other product choice group missing")
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-wrong-product", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: foreignGroup.ID.String(), OptionIDs: []string{foreignGroup.Options[0].ID.String()}}}}); !errors.Is(err, ErrInvalidChoice) {
			return fmt.Errorf("cross-product option error = %v", err)
		}
		for _, option := range group.Options {
			_, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "choice-range-" + option.Name, AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 2, Selections: []ChoiceSelection{{GroupID: group.ID.String(), OptionIDs: []string{option.ID.String()}}}})
			if option.Name == "Overflow" && !errors.Is(err, ErrAmountOverflow) {
				return fmt.Errorf("adjustment overflow error = %v", err)
			}
			if option.Name == "Descuento excesivo" && !errors.Is(err, ErrInvalidChoice) {
				return fmt.Errorf("negative effective price error = %v", err)
			}
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var lines, idem int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_draft_lines`).Scan(&lines); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency_records WHERE scope LIKE 'orders/v1/actor/%'`).Scan(&idem); err != nil {
				return err
			}
			if lines != 0 || idem != 1 {
				return fmt.Errorf("invalid adjustment wrote effects: lines=%d order-idempotency=%d", lines, idem)
			}
			return nil
		})
	})
}

func TestProductChoiceConfigurationRejectsInvalidDefaultsAndRules(t *testing.T) {
	fixture := newOrderFixture(t, 100, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		invalid := []struct {
			key   string
			group catalogservice.ChoiceGroupInput
		}{
			{"choice-max-too-large", catalogservice.ChoiceGroupInput{Name: "Tamaño", MinSelections: 0, MaxSelections: 2, Options: []catalogservice.ChoiceOptionInput{{Name: "A"}}}},
			{"choice-default-out-of-range", catalogservice.ChoiceGroupInput{Name: "Tamaño", MinSelections: 1, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "A", Default: true}, {Name: "B", Default: true}}}},
			{"choice-duplicate-option", catalogservice.ChoiceGroupInput{Name: "Tamaño", MinSelections: 0, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "A"}, {Name: " a "}}}},
			{"choice-negative-max", catalogservice.ChoiceGroupInput{Name: "Tamaño", MinSelections: 0, MaxSelections: 0, Options: []catalogservice.ChoiceOptionInput{{Name: "A"}}}},
		}
		for _, test := range invalid {
			_, err := catalogReader.Mutate(ctx, tokenA, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: test.key, ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{test.group}})
			if !errors.Is(err, catalogservice.ErrInvalidCommand) {
				return fmt.Errorf("invalid rules %s error = %v", test.key, err)
			}
		}
		product, err := catalogReader.Read(ctx, tokenA)
		if err != nil {
			return err
		}
		if len(product.ChoiceGroups) != 0 {
			return fmt.Errorf("rejected rules persisted groups: %+v", product.ChoiceGroups)
		}
		return nil
	})
}

func TestDraftQuantityOverflowIsolationAndAtomicRollbackAtEveryWrite(t *testing.T) {
	fixture := newOrderFixture(t, math.MaxInt64/2+1, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "open-isolation")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "zero-quantity", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 0}); !errors.Is(err, ErrInvalidQuantity) {
			return fmt.Errorf("zero quantity error = %v", err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "overflow-quantity", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2}); !errors.Is(err, ErrAmountOverflow) {
			return fmt.Errorf("line amount overflow error = %v", err)
		}
		large, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "large-but-valid", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil || large.Line == nil {
			return fmt.Errorf("large exact line within int64: result=%+v err=%v", large, err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "account-total-overflow", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1}); !errors.Is(err, ErrAmountOverflow) {
			return fmt.Errorf("account total overflow error = %v", err)
		}
		otherAccount, err := service.OpenAccount(ctx, tokenB, "open-isolation")
		if err != nil {
			return err
		}
		if otherAccount.ID == account.ID || otherAccount.OpenedBy.String() != orderTestActorB {
			return errors.New("idempotency scope crossed fictional actor identities")
		}
		base := Account{ID: otherAccount.ID, Version: otherAccount.Version}
		for index, trigger := range []struct{ name, sql string }{
			{"domain", `CREATE TRIGGER order_test_fail_domain BEFORE INSERT ON order_draft_lines BEGIN SELECT RAISE(ABORT,'synthetic order domain failure'); END`},
			{"audit", `CREATE TRIGGER order_test_fail_audit BEFORE INSERT ON audit_records WHEN NEW.action='orders.draft_line.added' BEGIN SELECT RAISE(ABORT,'synthetic order audit failure'); END`},
			{"outbox", `CREATE TRIGGER order_test_fail_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.draft_line.added' BEGIN SELECT RAISE(ABORT,'synthetic order outbox failure'); END`},
			{"idempotency", `CREATE TRIGGER order_test_fail_idempotency BEFORE INSERT ON idempotency_records WHEN NEW.scope LIKE 'orders/v1/actor/%' BEGIN SELECT RAISE(ABORT,'synthetic order idempotency failure'); END`},
		} {
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, trigger.sql); return err }); err != nil {
				return err
			}
			var before struct{ accounts, accountVersion, lines, audits, outbox, idempotency int64 }
			if err := countEffects(ctx, lease, base.ID, &before); err != nil {
				return err
			}
			_, got := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: fmt.Sprintf("rollback-%d", index), AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 1})
			if !errors.Is(got, ErrPersistence) {
				return fmt.Errorf("%s injected error = %v; want sanitized persistence failure", trigger.name, got)
			}
			var after struct{ accounts, accountVersion, lines, audits, outbox, idempotency int64 }
			if err := countEffects(ctx, lease, base.ID, &after); err != nil {
				return err
			}
			if before != after {
				return fmt.Errorf("%s failure left partial effects: before=%+v after=%+v", trigger.name, before, after)
			}
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `DROP TRIGGER `+triggerName(trigger.name))
				return err
			}); err != nil {
				return err
			}
		}
		ok, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "after-rollback", AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 1})
		if err != nil {
			return err
		}
		if ok.AccountVersion != 2 || ok.Line == nil {
			return errors.New("account did not remain usable after each injected rollback")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleA, string(authorization.PermissionOrdersDraftEdit))
			return err
		}); err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "after-rollback", AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 1}); !errors.Is(err, ErrForbidden) {
			return fmt.Errorf("revoked permission did not block an exact replay: %v", err)
		}
		// A separate installation has a separate encrypted idempotency namespace.
		return nil
	})

	other := newOrderFixture(t, 17, 0)
	other.withServices(t, func(ctx context.Context, _ *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, tokenA, "open-isolation")
		if err != nil {
			return err
		}
		if account.ID == "" || account.OpenedBy.String() != orderTestActorA {
			return errors.New("second installation did not create its own synthetic account")
		}
		return nil
	})
}

func countEffects(ctx context.Context, lease *keycustody.StoreLease, accountID catalog.ID, dest *struct{ accounts, accountVersion, lines, audits, outbox, idempotency int64 }) error {
	return lease.Transaction(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM order_accounts WHERE id=?`, accountID).Scan(&dest.accounts, &dest.accountVersion); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_draft_lines WHERE account_id=?`, accountID).Scan(&dest.lines); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_records WHERE action LIKE 'orders.%'`).Scan(&dest.audits); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='account'`).Scan(&dest.outbox); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM idempotency_records WHERE scope LIKE ?`, `orders/v1/actor/%`).Scan(&dest.idempotency)
	})
}

func triggerName(name string) string {
	switch name {
	case "domain":
		return "order_test_fail_domain"
	case "audit":
		return "order_test_fail_audit"
	case "outbox":
		return "order_test_fail_outbox"
	default:
		return "order_test_fail_idempotency"
	}
}

func TestConfirmDraftReservesTrackedInventoryAndSnapshotsUntrackedLines(t *testing.T) {
	fixture := newOrderFixture(t, 4200, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, token, tokenB authentication.SessionToken) error {
		if _, err := catalogReader.Mutate(ctx, token, catalogservice.SessionCommand{Operation: "product.choices.replace", Key: "confirm-choice-rules", ID: fixture.productID.String(), ExpectedVersion: 1, ChoiceGroups: []catalogservice.ChoiceGroupInput{{Name: "Preparación", MinSelections: 0, MaxSelections: 1, Options: []catalogservice.ChoiceOptionInput{{Name: "Extra", PriceDeltaMinor: 500}}}}}); err != nil {
			return err
		}
		state, err := catalogReader.Read(ctx, token)
		if err != nil {
			return err
		}
		var group catalogservice.ChoiceGroup
		for _, item := range state.ChoiceGroups {
			if item.Name == "Preparación" && item.ProductID == fixture.productID {
				group = item
			}
		}
		if group.ID == "" || len(group.Options) != 1 {
			return errors.New("configured lifecycle options missing")
		}
		account, err := service.OpenAccount(ctx, token, "confirm-open")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "confirm-tracked", AccountID: string(account.ID), ExpectedAccountVersion: 1, ProductID: string(fixture.productID), ExpectedProductVersion: 2, Quantity: 2, Selections: []ChoiceSelection{{GroupID: group.ID.String(), OptionIDs: []string{group.Options[0].ID.String()}}}}); err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "confirm-untracked", AccountID: string(account.ID), ExpectedAccountVersion: 2, ProductID: string(fixture.freeID), ExpectedProductVersion: 1, Quantity: 1}); err != nil {
			return err
		}
		if err := service.ConfigureProductInventory(ctx, token, "inventory-config", string(fixture.productID), 0, true, 3); err != nil {
			return err
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "confirm-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 3, Modality: ModalityDineIn}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, string(account.ID), 4, "confirm-key"); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, string(account.ID), 4, "confirm-key"); err != nil {
			return fmt.Errorf("exact replay: %w", err)
		}
		if err := service.ConfirmDraft(ctx, token, string(account.ID), 4, "confirm-another-key"); !errors.Is(err, ErrAlreadyConfirmed) {
			return fmt.Errorf("new confirmation key error=%v", err)
		}
		view, err := service.ReadAccount(ctx, token, string(account.ID))
		if err != nil || view.Account.Status != "confirmed" || view.Account.Version != 5 || view.TotalMinor != 9400 || view.Account.Modality != ModalityDineIn {
			return fmt.Errorf("confirmed view=%+v err=%v", view, err)
		}
		var onHand, reserved, reservations, snapshots, rounds, preparationLines int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT on_hand_units,reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&onHand, &reserved); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_reservations WHERE confirmation_account_id=?`, account.ID).Scan(&reservations); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmation_lines WHERE confirmation_account_id=?`, account.ID).Scan(&snapshots); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_preparation_rounds WHERE confirmation_account_id=?`, account.ID).Scan(&rounds); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_preparation_line_snapshots WHERE round_id IN (SELECT id FROM order_preparation_rounds WHERE confirmation_account_id=?)`, account.ID).Scan(&preparationLines)
		}); err != nil {
			return err
		}
		if onHand != 3 || reserved != 2 || reservations != 1 || snapshots != 2 || rounds != 1 || preparationLines != 2 {
			return fmt.Errorf("on hand=%d reserved=%d reservations=%d snapshots=%d preparation rounds/lines=%d/%d", onHand, reserved, reservations, snapshots, rounds, preparationLines)
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			var name, options string
			var productVersion, quantity, unitPrice, lineTotal int64
			if err := tx.QueryRowContext(ctx, `SELECT product_name_snapshot,product_version,quantity,unit_price_minor,line_total_minor,applied_options_json FROM order_preparation_line_snapshots WHERE line_id=(SELECT line_id FROM inventory_reservations WHERE confirmation_account_id=?)`, account.ID).Scan(&name, &productVersion, &quantity, &unitPrice, &lineTotal, &options); err != nil {
				return err
			}
			if name != "Synthetic product" || productVersion != 2 || quantity != 2 || unitPrice != 4700 || lineTotal != 9400 || !strings.Contains(options, `"option_name":"Extra"`) {
				return fmt.Errorf("preparation snapshot changed: name=%q product_version=%d quantity=%d unit=%d total=%d options=%s", name, productVersion, quantity, unitPrice, lineTotal, options)
			}
			var eventCount int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE event_type='orders.preparation.round_created' AND aggregate_id=(SELECT id FROM order_preparation_rounds WHERE confirmation_account_id=?)`, account.ID).Scan(&eventCount); err != nil {
				return err
			}
			if eventCount != 1 {
				return fmt.Errorf("preparation round outbox events=%d", eventCount)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE order_preparation_line_snapshots SET quantity=99 WHERE line_id=(SELECT line_id FROM inventory_reservations WHERE confirmation_account_id=?)`, account.ID); err == nil {
				return errors.New("preparation line snapshot accepted an update")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM order_preparation_rounds WHERE confirmation_account_id=?`, account.ID); err == nil {
				return errors.New("preparation round accepted a delete")
			}
			return nil
		}); err != nil {
			return err
		}
		return exerciseDraftSplitJoin(ctx, lease, service, fixture, token, tokenB, account, group)
	})
}

func exerciseDraftSplitJoin(ctx context.Context, lease *keycustody.StoreLease, service *Service, fixture *orderFixture, tokenA, tokenB authentication.SessionToken, confirmed Account, group catalogservice.ChoiceGroup) error {
	confirmedView, err := service.ReadAccount(ctx, tokenA, confirmed.ID.String())
	if err != nil || !confirmedView.Confirmed || confirmedView.TotalMinor != 9400 || len(confirmedView.Lines) != 2 || len(confirmedView.Lines[0].AppliedOptions) != 1 {
		return fmt.Errorf("confirmed source snapshot changed: %+v err=%v", confirmedView, err)
	}
	if _, err := service.SplitDraftLines(ctx, tokenA, SplitAccountCommand{Key: "lifecycle-confirmed-denial", SourceAccountID: confirmed.ID.String(), ExpectedSourceVersion: confirmedView.Account.Version, LineIDs: []string{confirmedView.Lines[0].ID.String()}}); !errors.Is(err, ErrAlreadyConfirmed) {
		return fmt.Errorf("confirmed line split error=%v", err)
	}
	var reserved int64
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reserved)
	}); err != nil || reserved != 2 {
		return fmt.Errorf("reservation before lifecycle=%d err=%v", reserved, err)
	}
	draft, err := service.OpenAccount(ctx, tokenB, "lifecycle-draft-open")
	if err != nil {
		return err
	}
	added, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "lifecycle-draft-line", AccountID: draft.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1, Selections: []ChoiceSelection{{GroupID: group.ID.String(), OptionIDs: []string{group.Options[0].ID.String()}}}})
	if err != nil {
		return err
	}
	lineID := added.Line.ID
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER split_rollback_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.account.draft_split' BEGIN SELECT RAISE(ABORT,'synthetic split outbox failure'); END`)
		return err
	}); err != nil {
		return err
	}
	if _, err := service.SplitDraftLines(ctx, tokenA, SplitAccountCommand{Key: "lifecycle-split-rollback", SourceAccountID: draft.ID.String(), ExpectedSourceVersion: 2, LineIDs: []string{lineID.String()}}); !errors.Is(err, ErrPersistence) {
		return fmt.Errorf("outbox failure split error=%v", err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER split_rollback_outbox`)
		return err
	}); err != nil {
		return err
	}
	unchanged, err := service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil || unchanged.Account.Version != 2 || unchanged.TotalMinor != 4700 || len(unchanged.Lines) != 1 {
		return fmt.Errorf("outbox rollback changed source=%+v err=%v", unchanged, err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER split_destination_rollback_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.account.draft_split_received' BEGIN SELECT RAISE(ABORT,'synthetic destination outbox failure'); END`)
		return err
	}); err != nil {
		return err
	}
	if _, err := service.SplitDraftLines(ctx, tokenA, SplitAccountCommand{Key: "lifecycle-split-dest-rollback", SourceAccountID: draft.ID.String(), ExpectedSourceVersion: 2, LineIDs: []string{lineID.String()}}); !errors.Is(err, ErrPersistence) {
		return fmt.Errorf("destination outbox failure split error=%v", err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER split_destination_rollback_outbox`)
		return err
	}); err != nil {
		return err
	}
	unchanged, err = service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil || unchanged.Account.Version != 2 || unchanged.TotalMinor != 4700 || len(unchanged.Lines) != 1 {
		return fmt.Errorf("destination outbox rollback changed source=%+v err=%v", unchanged, err)
	}
	split, err := service.SplitDraftLines(ctx, tokenA, SplitAccountCommand{Key: "lifecycle-split", SourceAccountID: draft.ID.String(), ExpectedSourceVersion: 2, LineIDs: []string{lineID.String()}})
	if err != nil {
		return err
	}
	if split.TotalMinor != 0 || len(split.RelatedAccounts) != 1 || len(split.MovedLineIDs) != 1 || len(split.MovedLines) != 1 || split.MovedLines[0].UnitPriceMinor != 4700 {
		return fmt.Errorf("split result=%+v", split)
	}
	separateID := split.RelatedAccounts[0].ID
	moved, err := service.ReadAccount(ctx, tokenA, separateID.String())
	if err != nil || moved.TotalMinor != 4700 || len(moved.Lines) != 1 || moved.Lines[0].ID != lineID || moved.Lines[0].UnitPriceMinor != 4700 || len(moved.Lines[0].AppliedOptions) != 1 || moved.Lines[0].AppliedOptions[0].OptionID != group.Options[0].ID {
		return fmt.Errorf("split line snapshot=%+v err=%v", moved, err)
	}
	if _, err := service.SplitDraftLines(ctx, tokenA, SplitAccountCommand{Key: "lifecycle-stale-source-split", SourceAccountID: draft.ID.String(), ExpectedSourceVersion: 2, LineIDs: []string{lineID.String()}}); !errors.Is(err, ErrVersionConflict) {
		return fmt.Errorf("stale source split error=%v", err)
	}
	if _, err := service.JoinDraftAccounts(ctx, tokenB, JoinAccountsCommand{Key: "lifecycle-stale-join", SourceAccountID: separateID.String(), DestinationAccountID: draft.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 999}); !errors.Is(err, ErrVersionConflict) {
		return fmt.Errorf("stale join error=%v", err)
	}
	stillThere, err := service.ReadAccount(ctx, tokenA, separateID.String())
	if err != nil || stillThere.TotalMinor != 4700 {
		return fmt.Errorf("stale destination changed source=%+v err=%v", stillThere, err)
	}
	staleDestination, err := service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil || staleDestination.TotalMinor != 0 || staleDestination.Account.Version != 3 || len(staleDestination.Lines) != 0 {
		return fmt.Errorf("stale destination changed account=%+v err=%v", staleDestination, err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER join_source_rollback_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.account.draft_joined' BEGIN SELECT RAISE(ABORT,'synthetic join source outbox failure'); END`)
		return err
	}); err != nil {
		return err
	}
	if _, err := service.JoinDraftAccounts(ctx, tokenB, JoinAccountsCommand{Key: "lifecycle-join-source-rollback", SourceAccountID: separateID.String(), DestinationAccountID: draft.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 3}); !errors.Is(err, ErrPersistence) {
		return fmt.Errorf("source outbox failure join error=%v", err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER join_source_rollback_outbox`)
		return err
	}); err != nil {
		return err
	}
	stillThere, err = service.ReadAccount(ctx, tokenA, separateID.String())
	if err != nil || stillThere.Account.Status != "open" || stillThere.Account.Version != 1 || stillThere.TotalMinor != 4700 {
		return fmt.Errorf("join source outbox rollback changed source=%+v err=%v", stillThere, err)
	}
	staleDestination, err = service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil || staleDestination.Account.Version != 3 || staleDestination.TotalMinor != 0 || len(staleDestination.Lines) != 0 {
		return fmt.Errorf("join source outbox rollback changed destination=%+v err=%v", staleDestination, err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER join_destination_rollback_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.account.draft_join_received' BEGIN SELECT RAISE(ABORT,'synthetic join destination outbox failure'); END`)
		return err
	}); err != nil {
		return err
	}
	if _, err := service.JoinDraftAccounts(ctx, tokenB, JoinAccountsCommand{Key: "lifecycle-join-dest-rollback", SourceAccountID: separateID.String(), DestinationAccountID: draft.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 3}); !errors.Is(err, ErrPersistence) {
		return fmt.Errorf("destination outbox failure join error=%v", err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER join_destination_rollback_outbox`)
		return err
	}); err != nil {
		return err
	}
	stillThere, err = service.ReadAccount(ctx, tokenA, separateID.String())
	if err != nil || stillThere.Account.Status != "open" || stillThere.Account.Version != 1 || stillThere.TotalMinor != 4700 {
		return fmt.Errorf("join destination outbox rollback changed source=%+v err=%v", stillThere, err)
	}
	staleDestination, err = service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil || staleDestination.Account.Version != 3 || staleDestination.TotalMinor != 0 || len(staleDestination.Lines) != 0 {
		return fmt.Errorf("join destination outbox rollback changed destination=%+v err=%v", staleDestination, err)
	}
	joinedCommand := JoinAccountsCommand{Key: "lifecycle-join", SourceAccountID: separateID.String(), DestinationAccountID: draft.ID.String(), ExpectedSourceVersion: 1, ExpectedDestinationVersion: 3}
	joined, err := service.JoinDraftAccounts(ctx, tokenB, joinedCommand)
	if err != nil {
		return err
	}
	replay, err := service.JoinDraftAccounts(ctx, tokenB, joinedCommand)
	if err != nil {
		return fmt.Errorf("exact join replay: %w", err)
	}
	reconciled, err := service.ReconcileMutation(ctx, tokenB, ReconcileCommand{Operation: "account.draft.join", Key: joinedCommand.Key, SourceAccountID: joinedCommand.SourceAccountID, DestinationAccountID: joinedCommand.DestinationAccountID, ExpectedAccountVersion: joinedCommand.ExpectedSourceVersion, ExpectedDestinationVersion: joinedCommand.ExpectedDestinationVersion})
	var recovered MutationResult
	if err != nil || !reconciled.Confirmed || decodeMutationResult(string(reconciled.Result), &recovered) != nil || len(recovered.MovedLines) != 1 || recovered.MovedLines[0].ID != lineID {
		return fmt.Errorf("join reconciliation confirmed=%v result=%s err=%v", reconciled.Confirmed, reconciled.Result, err)
	}
	finalDraft, err := service.ReadAccount(ctx, tokenA, draft.ID.String())
	if err != nil {
		return err
	}
	if joined.TotalMinor != 4700 || replay.TotalMinor != 4700 || len(joined.MovedLines) != 1 || len(replay.MovedLines) != 1 || joined.MovedLines[0].ID != lineID || len(finalDraft.Lines) != 1 || finalDraft.Lines[0].ID != lineID || finalDraft.Lines[0].AppliedOptions[0].OptionName != "Extra" {
		return fmt.Errorf("joined result/replay/view=%+v/%+v/%+v", joined, replay, finalDraft)
	}
	joinedSource, err := service.ReadAccount(ctx, tokenA, separateID.String())
	if err != nil || joinedSource.Account.Status != "joined" {
		return fmt.Errorf("joined source remains active: %+v err=%v", joinedSource, err)
	}
	openAccounts, err := service.ListOpenAccounts(ctx, tokenA)
	if err != nil {
		return err
	}
	for _, candidate := range openAccounts {
		if candidate.Account.ID == separateID {
			return errors.New("joined source appears in active account list")
		}
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		var splits, splitReceipts, joins, joinReceipts, closures int
		for query, destination := range map[string]*int{
			`SELECT count(*) FROM outbox_events WHERE event_type='orders.account.draft_split'`:          &splits,
			`SELECT count(*) FROM outbox_events WHERE event_type='orders.account.draft_split_received'`: &splitReceipts,
			`SELECT count(*) FROM outbox_events WHERE event_type='orders.account.draft_joined'`:         &joins,
			`SELECT count(*) FROM outbox_events WHERE event_type='orders.account.draft_join_received'`:  &joinReceipts,
		} {
			if err := tx.QueryRowContext(ctx, query).Scan(destination); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_account_closures WHERE source_account_id=?`, separateID).Scan(&closures); err != nil {
			return err
		}
		if splits != 1 || splitReceipts != 1 || joins != 1 || joinReceipts != 1 || closures != 1 {
			return fmt.Errorf("split/join/receipts/closure rows=%d/%d/%d/%d/%d", splits, splitReceipts, joins, joinReceipts, closures)
		}
		return nil
	}); err != nil {
		return err
	}
	confirmedAgain, err := service.ReadAccount(ctx, tokenA, confirmed.ID.String())
	if err != nil || confirmedAgain.TotalMinor != 9400 || !confirmedAgain.Confirmed {
		return fmt.Errorf("confirmed account changed after draft lifecycle: %+v err=%v", confirmedAgain, err)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reserved)
	}); err != nil || reserved != 2 {
		return fmt.Errorf("reservation after lifecycle=%d err=%v", reserved, err)
	}
	if confirmedAgain.TotalMinor+finalDraft.TotalMinor != 14100 {
		return fmt.Errorf("combined exact total=%d", confirmedAgain.TotalMinor+finalDraft.TotalMinor)
	}
	if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM role_permission_grants WHERE role_id=? AND permission_id=?`, orderTestRoleB, authorization.PermissionOrdersDraftEdit)
		return err
	}); err != nil {
		return err
	}
	if _, err := service.JoinDraftAccounts(ctx, tokenB, joinedCommand); !errors.Is(err, ErrForbidden) {
		return fmt.Errorf("exact replay after permission revocation error=%v", err)
	}
	return nil
}

func TestConfirmDraftInsufficientStockRollsBackAllConfirmationEffects(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, token authentication.SessionToken, _ authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, token, "stock-open")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "stock-add", AccountID: string(account.ID), ExpectedAccountVersion: 1, ProductID: string(fixture.productID), ExpectedProductVersion: 1, Quantity: 2}); err != nil {
			return err
		}
		if err := service.ConfigureProductInventory(ctx, token, "stock-config", string(fixture.productID), 0, true, 1); err != nil {
			return err
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "stock-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityTakeaway}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, string(account.ID), 3, "stock-confirm"); !errors.Is(err, ErrInsufficientStock) {
			return fmt.Errorf("confirm error=%v", err)
		}
		var confirmations, snapshots, reservations, confirmRows int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmations WHERE account_id=?`, account.ID).Scan(&confirmations); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmation_lines WHERE confirmation_account_id=?`, account.ID).Scan(&snapshots); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_reservations WHERE confirmation_account_id=?`, account.ID).Scan(&reservations); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM idempotency_records WHERE idempotency_key='stock-confirm'`).Scan(&confirmRows)
		}); err != nil {
			return err
		}
		if confirmations != 0 || snapshots != 0 || reservations != 0 || confirmRows != 0 {
			return fmt.Errorf("partial confirmation rows: %d/%d/%d/%d", confirmations, snapshots, reservations, confirmRows)
		}
		return nil
	})
}

func TestConfirmDraftConcurrentLastUnitReservesExactlyOnce(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, tokenA, tokenB authentication.SessionToken) error {
		accountA, err := service.OpenAccount(ctx, tokenA, "race-confirm-open-a")
		if err != nil {
			return err
		}
		accountB, err := service.OpenAccount(ctx, tokenB, "race-confirm-open-b")
		if err != nil {
			return err
		}
		for _, item := range []struct {
			token   authentication.SessionToken
			account catalog.ID
			key     string
		}{{tokenA, accountA.ID, "race-confirm-line-a"}, {tokenB, accountB.ID, "race-confirm-line-b"}} {
			if _, err := service.AddDraftLine(ctx, item.token, AddDraftLineCommand{Key: item.key, AccountID: item.account.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 1}); err != nil {
				return err
			}
		}
		if err := service.ConfigureProductInventory(ctx, tokenA, "race-confirm-stock", fixture.productID.String(), 0, true, 1); err != nil {
			return err
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, item := range []struct {
			token   authentication.SessionToken
			account catalog.ID
			key     string
		}{{tokenA, accountA.ID, "race-confirm-a"}, {tokenB, accountB.ID, "race-confirm-b"}} {
			if _, err := service.SetAccountModality(ctx, item.token, SetAccountModalityCommand{Key: item.key + "-modality", AccountID: item.account.String(), ExpectedAccountVersion: 2, Modality: ModalityDineIn}); err != nil {
				return err
			}
			item := item
			go func() { <-start; results <- service.ConfirmDraft(ctx, item.token, item.account.String(), 3, item.key) }()
		}
		close(start)
		first, second := <-results, <-results
		if !((first == nil && errors.Is(second, ErrInsufficientStock)) || (second == nil && errors.Is(first, ErrInsufficientStock))) {
			return fmt.Errorf("concurrent confirmation results = %v, %v", first, second)
		}
		var reserved, confirmed, reservedEvents int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reserved); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmations`).Scan(&confirmed); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE event_type='inventory.product.reserved' AND aggregate_id=?`, fixture.productID).Scan(&reservedEvents)
		}); err != nil {
			return err
		}
		if reserved != 1 || confirmed != 1 || reservedEvents != 1 {
			return fmt.Errorf("reserved=%d confirmed=%d reservation events=%d", reserved, confirmed, reservedEvents)
		}
		return nil
	})
}

func TestInventoryOutboxUsesIndependentAggregateAndExactReservationEvents(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, catalogReader *catalogservice.SessionReader, token, _ authentication.SessionToken) error {
		if err := service.ConfigureProductInventory(ctx, token, "event-stock-v1", fixture.productID.String(), 0, true, 5); err != nil {
			return err
		}
		if err := service.ConfigureProductInventory(ctx, token, "event-stock-v2", fixture.productID.String(), 1, true, 6); err != nil {
			return err
		}
		if _, err := catalogReader.Mutate(ctx, token, catalogservice.SessionCommand{Operation: "product.price.modify", Key: "event-price-v2", ID: fixture.productID.String(), ExpectedVersion: 1, PriceMinor: 550, CurrencyCode: "MXN", CurrencyScale: 2}); err != nil {
			return err
		}
		account, err := service.OpenAccount(ctx, token, "event-account")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "event-add", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 2}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, account.ID.String(), 2, "event-confirm-without-modality"); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("confirmation without explicit modality error=%v", err)
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "event-invalid-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 2, Modality: "table-7"}); !errors.Is(err, ErrInvalidCommand) {
			return fmt.Errorf("client-invented modality error=%v", err)
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "event-modality", AccountID: account.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityDineIn}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, account.ID.String(), 3, "event-confirm"); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, account.ID.String(), 3, "event-confirm"); err != nil {
			return fmt.Errorf("exact replay: %w", err)
		}
		var inventoryEvents []struct {
			typ     string
			version int64
			payload string
		}
		var reserveAudits int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT event_type,aggregate_version,payload_json FROM outbox_events WHERE aggregate_type='product_inventory' AND aggregate_id=? ORDER BY aggregate_version`, fixture.productID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var row struct {
					typ     string
					version int64
					payload string
				}
				if err := rows.Scan(&row.typ, &row.version, &row.payload); err != nil {
					return err
				}
				inventoryEvents = append(inventoryEvents, row)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_records WHERE action='inventory.product.reserved' AND entity_id=?`, fixture.productID).Scan(&reserveAudits)
		}); err != nil {
			return err
		}
		wantTypes := []string{"inventory.product.configured", "inventory.product.configured", "inventory.product.reserved"}
		if len(inventoryEvents) != len(wantTypes) || reserveAudits != 1 {
			return fmt.Errorf("inventory events=%+v reserve audits=%d", inventoryEvents, reserveAudits)
		}
		for i, event := range inventoryEvents {
			if event.typ != wantTypes[i] || event.version != int64(i+1) {
				return fmt.Errorf("event %d = %+v", i, event)
			}
		}
		var reserved int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT reserved_units FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reserved)
		}); err != nil {
			return err
		}
		if reserved != 2 {
			return fmt.Errorf("reserved=%d after replay", reserved)
		}
		var payload inventoryReservationEvent
		if err := json.Unmarshal([]byte(inventoryEvents[2].payload), &payload); err != nil {
			return err
		}
		if payload.ProductID != fixture.productID || payload.AccountID != account.ID || payload.LineID == "" || payload.Quantity != 2 || payload.Before.Version != 2 || payload.After.Version != 3 || payload.Before.ReservedUnits != 0 || payload.After.ReservedUnits != 2 {
			return fmt.Errorf("reservation event lacks exact product/line/transaction transition: %+v", payload)
		}
		var confirmedModality string
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT modality_code FROM order_confirmations WHERE account_id=?`, account.ID).Scan(&confirmedModality)
		}); err != nil {
			return err
		}
		if confirmedModality != ModalityDineIn {
			return fmt.Errorf("confirmed modality snapshot=%q", confirmedModality)
		}

		// Multiple lines for one product each advance the same independent
		// inventory aggregate and carry their own immutable line identity.
		secondAccount, err := service.OpenAccount(ctx, token, "multi-reserve-open")
		if err != nil {
			return err
		}
		for i, quantity := range []int64{1, 2} {
			if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: fmt.Sprintf("multi-reserve-add-%d", i), AccountID: secondAccount.ID.String(), ExpectedAccountVersion: int64(i + 1), ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: quantity}); err != nil {
				return err
			}
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "multi-modality", AccountID: secondAccount.ID.String(), ExpectedAccountVersion: 3, Modality: ModalityCounter}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, secondAccount.ID.String(), 4, "multi-reserve-confirm"); err != nil {
			return err
		}
		var reserveVersions, reserveQuantities []int64
		var reserveLines []catalog.ID
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT aggregate_version,payload_json FROM outbox_events WHERE event_type='inventory.product.reserved' AND aggregate_id=? ORDER BY aggregate_version`, fixture.productID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var version int64
				var raw string
				if err := rows.Scan(&version, &raw); err != nil {
					return err
				}
				var event inventoryReservationEvent
				if err := json.Unmarshal([]byte(raw), &event); err != nil {
					return err
				}
				reserveVersions = append(reserveVersions, version)
				reserveQuantities = append(reserveQuantities, event.Quantity)
				reserveLines = append(reserveLines, event.LineID)
			}
			return rows.Err()
		}); err != nil {
			return err
		}
		if !reflect.DeepEqual(reserveVersions, []int64{3, 4, 5}) || !reflect.DeepEqual(reserveQuantities, []int64{2, 1, 2}) || len(reserveLines) != 3 || reserveLines[1] == reserveLines[2] {
			return fmt.Errorf("per-line reservation events versions=%v quantities=%v lines=%v", reserveVersions, reserveQuantities, reserveLines)
		}

		// Failures at either durable record boundary roll the whole confirmation
		// back, including the inventory version, reservation and idempotency row.
		rollbackAccount, err := service.OpenAccount(ctx, token, "reserve-rollback-open")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "reserve-rollback-add", AccountID: rollbackAccount.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 2, Quantity: 1}); err != nil {
			return err
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "rollback-modality", AccountID: rollbackAccount.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityDineIn}); err != nil {
			return err
		}
		for _, item := range []struct{ name, create, drop string }{
			{"audit", `CREATE TRIGGER fail_reservation_audit BEFORE INSERT ON audit_records WHEN NEW.action='inventory.product.reserved' BEGIN SELECT RAISE(ABORT,'synthetic reservation audit failure'); END`, `DROP TRIGGER fail_reservation_audit`},
			{"outbox", `CREATE TRIGGER fail_reservation_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='inventory.product.reserved' BEGIN SELECT RAISE(ABORT,'synthetic reservation outbox failure'); END`, `DROP TRIGGER fail_reservation_outbox`},
			{"preparation", `CREATE TRIGGER fail_preparation_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.preparation.round_created' BEGIN SELECT RAISE(ABORT,'synthetic preparation outbox failure'); END`, `DROP TRIGGER fail_preparation_outbox`},
		} {
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, item.create); return err }); err != nil {
				return err
			}
			key := "reserve-rollback-" + item.name
			if err := service.ConfirmDraft(ctx, token, rollbackAccount.ID.String(), 3, key); !errors.Is(err, ErrPersistence) {
				return fmt.Errorf("%s failure confirmation error=%v", item.name, err)
			}
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
				var reserved, version, confirmations, snapshots, reservations, rounds, prepLines, idem int64
				if err := tx.QueryRowContext(ctx, `SELECT reserved_units,version FROM product_inventory_state WHERE product_id=?`, fixture.productID).Scan(&reserved, &version); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmations WHERE account_id=?`, rollbackAccount.ID).Scan(&confirmations); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_confirmation_lines WHERE confirmation_account_id=?`, rollbackAccount.ID).Scan(&snapshots); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_reservations WHERE confirmation_account_id=?`, rollbackAccount.ID).Scan(&reservations); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_preparation_rounds WHERE confirmation_account_id=?`, rollbackAccount.ID).Scan(&rounds); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_preparation_line_snapshots WHERE round_id IN (SELECT id FROM order_preparation_rounds WHERE confirmation_account_id=?)`, rollbackAccount.ID).Scan(&prepLines); err != nil {
					return err
				}
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM idempotency_records WHERE idempotency_key=?`, key).Scan(&idem); err != nil {
					return err
				}
				if reserved != 5 || version != 5 || confirmations+snapshots+reservations+rounds+prepLines+idem != 0 {
					return fmt.Errorf("partial %s rollback reserve/version=%d/%d rows=%d/%d/%d/%d/%d/%d", item.name, reserved, version, confirmations, snapshots, reservations, rounds, prepLines, idem)
				}
				return nil
			}); err != nil {
				return err
			}
			if err := lease.Transaction(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, item.drop); return err }); err != nil {
				return err
			}
		}

		// Existing v9 rows retain aggregate_type=product. New code starts a
		// product_inventory stream at the exact current-state checkpoint.
		legacyAccount, err := service.OpenAccount(ctx, token, "legacy-inventory-open")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "legacy-inventory-add", AccountID: legacyAccount.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 1}); err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO product_inventory_state(product_id,is_tracked,on_hand_units,reserved_units,version,updated_by,updated_at) VALUES(?,1,4,0,2,?,?)`, fixture.freeID, orderTestActorA, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				return err
			}
			for version := int64(1); version <= 2; version++ {
				id, err := catalog.NewID()
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO outbox_events(id,event_type,aggregate_type,aggregate_id,aggregate_version,occurred_at,payload_json) VALUES(?,?,?,?,?,?,?)`, id, "inventory.product.configured", "product", fixture.freeID, version, time.Now().UTC().Format(time.RFC3339Nano), `{"legacy_v9":true}`); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "legacy-modality", AccountID: legacyAccount.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityTakeaway}); err != nil {
			return err
		}
		if err := service.ConfirmDraft(ctx, token, legacyAccount.ID.String(), 3, "legacy-inventory-confirm"); err != nil {
			return err
		}
		var checkpoint, legacyRows int64
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='product_inventory' AND aggregate_id=? AND event_type='inventory.product.stream_checkpoint' AND aggregate_version=2`, fixture.freeID).Scan(&checkpoint); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='product' AND aggregate_id=? AND event_type='inventory.product.configured'`, fixture.freeID).Scan(&legacyRows)
		}); err != nil {
			return err
		}
		if checkpoint != 1 || legacyRows != 2 {
			return fmt.Errorf("legacy event compatibility checkpoint=%d untouched_v9_events=%d", checkpoint, legacyRows)
		}
		return nil
	})
}

func TestModalityPersistsExactCurrentTotalAndReplay(t *testing.T) {
	const price int64 = 9007199254741001
	fixture := newOrderFixture(t, price, 0)
	fixture.withServices(t, func(ctx context.Context, lease *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, token, tokenB authentication.SessionToken) error {
		account, err := service.OpenAccount(ctx, token, "modality-total-open")
		if err != nil {
			return err
		}
		reconcile := func(command ReconcileCommand) error {
			result, err := service.ReconcileMutation(ctx, token, command)
			if err != nil || !result.Confirmed || len(result.Result) == 0 {
				return fmt.Errorf("exact reconcile %s: confirmed=%v err=%v", command.Operation, result.Confirmed, err)
			}
			return nil
		}
		if err := reconcile(ReconcileCommand{Operation: "account.open", Key: "modality-total-open"}); err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, token, AddDraftLineCommand{Key: "modality-total-add", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2}); err != nil {
			return err
		}
		if err := reconcile(ReconcileCommand{Operation: "order.draft_line.add", Key: "modality-total-add", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), ExpectedProductVersion: 1, Quantity: 2}); err != nil {
			return err
		}
		command := SetAccountModalityCommand{Key: "modality-total-set", AccountID: account.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityTakeaway}
		first, err := service.SetAccountModality(ctx, token, command)
		if err != nil {
			return err
		}
		if first.TotalMinor != 2*price {
			return fmt.Errorf("modality result total=%d want=%d", first.TotalMinor, 2*price)
		}
		if err := reconcile(ReconcileCommand{Operation: "account.modality.set", Key: command.Key, AccountID: account.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityTakeaway}); err != nil {
			return err
		}
		replay, err := service.SetAccountModality(ctx, token, command)
		if err != nil {
			return err
		}
		if replay.TotalMinor != 2*price {
			return fmt.Errorf("modality replay total=%d", replay.TotalMinor)
		}
		view, err := service.ReadAccount(ctx, token, account.ID.String())
		if err != nil {
			return err
		}
		if view.TotalMinor != 2*price {
			return fmt.Errorf("read total=%d", view.TotalMinor)
		}
		var payload string
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT payload_json FROM outbox_events WHERE event_type='orders.account.modality_set' AND aggregate_id=?`, account.ID).Scan(&payload)
		}); err != nil {
			return err
		}
		var wire struct {
			Result struct {
				Total int64 `json:"total_minor,string"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(payload), &wire); err != nil {
			return err
		}
		if wire.Result.Total != 2*price {
			return fmt.Errorf("outbox total=%d", wire.Result.Total)
		}
		table, err := service.CreateTable(ctx, token, CreateTableCommand{Key: "table-create-main", Name: "  Mesa 7  "})
		if err != nil {
			return err
		}
		if err := reconcile(ReconcileCommand{Operation: "table.create", Key: "table-create-main", Name: "  Mesa 7  "}); err != nil {
			return err
		}
		second, err := service.OpenAccount(ctx, tokenB, "table-open-second")
		if err != nil {
			return err
		}
		if _, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "table-zero-line", AccountID: second.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.freeID.String(), ExpectedProductVersion: 1, Quantity: 3}); err != nil {
			return err
		}
		zeroCommand := SetAccountModalityCommand{Key: "table-zero-modality", AccountID: second.ID.String(), ExpectedAccountVersion: 2, Modality: ModalityCounter}
		zeroResult, err := service.SetAccountModality(ctx, tokenB, zeroCommand)
		if err != nil {
			return err
		}
		if zeroResult.TotalMinor != 0 {
			return fmt.Errorf("legitimate zero total=%d", zeroResult.TotalMinor)
		}
		zeroReplay, err := service.SetAccountModality(ctx, tokenB, zeroCommand)
		if err != nil || zeroReplay.TotalMinor != 0 {
			return fmt.Errorf("zero total replay=%d err=%v", zeroReplay.TotalMinor, err)
		}
		if _, err := service.AssignAccountTable(ctx, token, AssignAccountTableCommand{Key: "table-assign-first", AccountID: account.ID.String(), TableID: table.ID.String(), ExpectedAccountVersion: 3}); err != nil {
			return err
		}
		if err := reconcile(ReconcileCommand{Operation: "account.table.assign", Key: "table-assign-first", AccountID: account.ID.String(), TableID: table.ID.String(), ExpectedAccountVersion: 3}); err != nil {
			return err
		}
		if _, err := service.AssignAccountTable(ctx, tokenB, AssignAccountTableCommand{Key: "table-assign-second", AccountID: second.ID.String(), TableID: table.ID.String(), ExpectedAccountVersion: 3}); err != nil {
			return err
		}
		view, err = service.ReadAccount(ctx, token, account.ID.String())
		if err != nil {
			return err
		}
		if view.Account.TableID == nil || *view.Account.TableID != table.ID || view.Account.Modality != ModalityTakeaway {
			return fmt.Errorf("table assignment changed independent modality: %+v", view.Account)
		}
		tables, err := service.ListTables(ctx, token)
		if err != nil {
			return err
		}
		if len(tables) != 1 || tables[0].OpenAccounts != 2 {
			return fmt.Errorf("multiple accounts on table: %+v", tables)
		}
		occupiedRenameCommand := UpdateTableCommand{Key: "table-occupied-rename", TableID: table.ID.String(), Name: "Mesa ocupada", ExpectedVersion: tables[0].Version}
		occupiedRename, err := service.UpdateTableName(ctx, tokenB, occupiedRenameCommand)
		if err != nil || occupiedRename.OpenAccounts != 2 {
			return fmt.Errorf("rename occupied table=%+v err=%v", occupiedRename, err)
		}
		occupiedReplay, err := service.UpdateTableName(ctx, tokenB, occupiedRenameCommand)
		if err != nil || occupiedReplay.OpenAccounts != 2 || occupiedReplay.Version != occupiedRename.Version {
			return fmt.Errorf("rename replay=%+v err=%v", occupiedReplay, err)
		}
		table.Version = occupiedRename.Version
		if _, err := service.ArchiveTable(ctx, token, ArchiveTableCommand{Key: "table-archive-busy", TableID: table.ID.String(), ExpectedVersion: table.Version}); !errors.Is(err, ErrVersionConflict) {
			return fmt.Errorf("occupied table archive err=%v", err)
		}
		if _, err := service.AssignAccountTable(ctx, token, AssignAccountTableCommand{Key: "table-unassign-first", AccountID: account.ID.String(), ExpectedAccountVersion: 4}); err != nil {
			return err
		}
		if _, err := service.AssignAccountTable(ctx, tokenB, AssignAccountTableCommand{Key: "table-unassign-second", AccountID: second.ID.String(), ExpectedAccountVersion: 4}); err != nil {
			return err
		}
		currentTables, err := service.ListTables(ctx, token)
		if err != nil || len(currentTables) != 1 {
			return fmt.Errorf("read table before rename: tables=%d err=%v", len(currentTables), err)
		}
		renamed, err := service.UpdateTableName(ctx, token, UpdateTableCommand{Key: "table-rename", TableID: table.ID.String(), Name: "  Terraza 2  ", ExpectedVersion: currentTables[0].Version})
		if err != nil {
			return err
		}
		if err := reconcile(ReconcileCommand{Operation: "table.rename", Key: "table-rename", TableID: table.ID.String(), Name: "  Terraza 2  ", ExpectedAccountVersion: currentTables[0].Version}); err != nil {
			return err
		}
		archived, err := service.ArchiveTable(ctx, token, ArchiveTableCommand{Key: "table-archive", TableID: table.ID.String(), ExpectedVersion: renamed.Version})
		if err != nil {
			return err
		}
		if archived.Status != "archived" {
			return fmt.Errorf("archive status=%s", archived.Status)
		}
		var retained int
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE event_type LIKE 'orders.account.table_%'`).Scan(&retained)
		}); err != nil {
			return err
		}
		if retained != 4 {
			return fmt.Errorf("retained assignment event count=%d", retained)
		}
		var diningTableEvents, occupancyEvents int
		var occupancyPayloads []string
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='dining_table' AND aggregate_id=?`, table.ID).Scan(&diningTableEvents); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE event_type='orders.table.occupancy_changed' AND aggregate_type='dining_table' AND aggregate_id=?`, table.ID).Scan(&occupancyEvents); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT payload_json FROM outbox_events WHERE event_type='orders.table.occupancy_changed' AND aggregate_type='dining_table' AND aggregate_id=? ORDER BY aggregate_version`, table.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var payload string
				if err := rows.Scan(&payload); err != nil {
					return err
				}
				occupancyPayloads = append(occupancyPayloads, payload)
			}
			return rows.Err()
		}); err != nil {
			return err
		}
		if diningTableEvents < 7 || occupancyEvents != 4 {
			return fmt.Errorf("table event stream count=%d occupancy events=%d", diningTableEvents, occupancyEvents)
		}
		transitions := map[[2]int]bool{}
		for _, payload := range occupancyPayloads {
			var wire struct {
				Previous struct {
					OpenAccounts int `json:"open_accounts"`
				} `json:"previous"`
				Result struct {
					Table *DiningTable `json:"table"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(payload), &wire); err != nil {
				return err
			}
			if wire.Result.Table == nil {
				return errors.New("occupancy event omitted table snapshot")
			}
			transitions[[2]int{wire.Previous.OpenAccounts, wire.Result.Table.OpenAccounts}] = true
		}
		for _, expected := range [][2]int{{0, 1}, {1, 2}, {2, 1}, {1, 0}} {
			if !transitions[expected] {
				return fmt.Errorf("occupancy event missing exact transition %v; observed=%v payloads=%v", expected, transitions, occupancyPayloads)
			}
		}
		legacyID, err := catalog.NewID()
		if err != nil {
			return err
		}
		legacyAt := time.Now().UTC().Format(time.RFC3339Nano)
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO dining_tables(id,display_name,status,version,created_by,created_at,updated_at) VALUES(?,?,'active',1,?,?,?)`, legacyID, "Legacy v11", account.OpenedBy, legacyAt, legacyAt); err != nil {
				return err
			}
			legacyOutboxID, err := catalog.NewID()
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO outbox_events(id,event_type,aggregate_type,aggregate_id,aggregate_version,occurred_at,payload_json) VALUES(?,?,?,?,?,?,?)`, legacyOutboxID, "orders.table.created", "account", legacyID, 1, legacyAt, `{"legacy_v11":true}`)
			return err
		}); err != nil {
			return err
		}
		if _, err := service.AssignAccountTable(ctx, token, AssignAccountTableCommand{Key: "legacy-table-assignment", AccountID: account.ID.String(), TableID: legacyID.String(), ExpectedAccountVersion: 5}); err != nil {
			return err
		}
		var checkpoint, immutableLegacy int
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='dining_table' AND aggregate_id=? AND event_type='orders.table.stream_checkpoint' AND aggregate_version=1`, legacyID).Scan(&checkpoint); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE aggregate_type='account' AND aggregate_id=? AND event_type='orders.table.created'`, legacyID).Scan(&immutableLegacy)
		}); err != nil {
			return err
		}
		if checkpoint != 1 || immutableLegacy != 1 {
			return fmt.Errorf("v11 table checkpoint=%d preserved legacy row=%d", checkpoint, immutableLegacy)
		}
		rollbackTable, err := service.CreateTable(ctx, token, CreateTableCommand{Key: "table-rollback-create", Name: "Rollback target"})
		if err != nil {
			return err
		}
		rollbackAccount, err := service.OpenAccount(ctx, token, "table-rollback-open")
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TRIGGER table_occupancy_test_fail BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.table.occupancy_changed' BEGIN SELECT RAISE(ABORT,'synthetic occupancy failure'); END`)
			return err
		}); err != nil {
			return err
		}
		_, assignmentErr := service.AssignAccountTable(ctx, token, AssignAccountTableCommand{Key: "table-rollback-assign", AccountID: rollbackAccount.ID.String(), TableID: rollbackTable.ID.String(), ExpectedAccountVersion: 1})
		if assignmentErr == nil {
			return errors.New("assignment survived synthetic occupancy event failure")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER table_occupancy_test_fail`)
			return err
		}); err != nil {
			return err
		}
		rollbackView, err := service.ReadAccount(ctx, token, rollbackAccount.ID.String())
		if err != nil || rollbackView.Account.TableID != nil || rollbackView.Account.Version != 1 {
			return fmt.Errorf("assignment rollback account=%+v err=%v", rollbackView.Account, err)
		}
		modalityRollbackAccount, err := service.OpenAccount(ctx, token, "modality-rollback-open")
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TRIGGER modality_test_fail_outbox BEFORE INSERT ON outbox_events WHEN NEW.event_type='orders.account.modality_set' BEGIN SELECT RAISE(ABORT,'synthetic modality outbox failure'); END`)
			return err
		}); err != nil {
			return err
		}
		if _, err := service.SetAccountModality(ctx, token, SetAccountModalityCommand{Key: "modality-rollback", AccountID: modalityRollbackAccount.ID.String(), ExpectedAccountVersion: 1, Modality: ModalityDelivery}); err == nil {
			return fmt.Errorf("modality outbox failure was accepted")
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER modality_test_fail_outbox`)
			return err
		}); err != nil {
			return err
		}
		modalityRollbackView, err := service.ReadAccount(ctx, token, modalityRollbackAccount.ID.String())
		if err != nil {
			return err
		}
		if modalityRollbackView.Account.Modality != ModalityUnassigned || modalityRollbackView.Account.Version != 1 {
			return fmt.Errorf("failed modality mutation persisted: %+v", modalityRollbackView.Account)
		}
		return verifyIndependentOrdersWorkspace(t, ctx, service, token, tokenB, rollbackTable, rollbackAccount)
	})
}
