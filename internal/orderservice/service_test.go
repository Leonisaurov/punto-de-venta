package orderservice

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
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
				for _, permission := range []authorization.Permission{authorization.PermissionOrdersDraftEdit, authorization.PermissionOrdersRead, authorization.PermissionCatalogPriceModify} {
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
			return err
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
		installationID, err := lease.InstallationID()
		if err != nil {
			return err
		}
		config := authentication.SyntheticConfig()
		config.InstallationScope = installationID
		sessions, err := authentication.NewService(verifier, config)
		if err != nil {
			return err
		}
		defer sessions.Close()
		tokenA, err := sessions.Login(ctx, fixture.credentialA, "synthetic operator alpha password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		tokenB, err := sessions.Login(ctx, fixture.credentialB, "synthetic operator beta password", authentication.SessionOptions{AbsoluteLifetime: 8 * time.Hour, InactivityLifetime: 30 * time.Minute})
		if err != nil {
			return err
		}
		currency, err := money.NewCurrency("MXN", 2)
		if err != nil {
			return err
		}
		service, err := New(lease, sessions, currency)
		if err != nil {
			return err
		}
		catalogReader, err := catalogservice.NewSessionReader(lease, sessions)
		if err != nil {
			return err
		}
		return fn(ctx, lease, service, catalogReader, tokenA, tokenB)
	})
	if err != nil {
		t.Fatal(err)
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
		if account.Status != "open" || account.Version != 1 || account.OpenedBy.String() != orderTestActorA || account.CurrencyCode != "MXN" {
			return fmt.Errorf("account opening snapshot = %+v", account)
		}
		view, err := service.ReadAccount(ctx, tokenB, account.ID.String())
		if err != nil || view.Account.ID != account.ID || len(view.Lines) != 0 || view.TotalMinor != 0 {
			return fmt.Errorf("other authorized operator could not read shared open account: view=%+v err=%v", view, err)
		}
		first, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-first", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), Quantity: 2})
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
		second, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-after-price", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), Quantity: 1})
		if err != nil {
			return err
		}
		if second.TotalMinor != 800 || second.Line.UnitPriceMinor != 550 || second.Line.ProductVersion != 2 || originalLine.UnitPriceMinor != 125 {
			return fmt.Errorf("price history changed across lines: first=%+v second=%+v", originalLine, second)
		}
		// A free item is represented as a line and contributes exact zero.
		free, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "add-free", AccountID: account.ID.String(), ExpectedAccountVersion: 3, ProductID: fixture.freeID.String(), Quantity: 4})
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
			r, e := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "simultaneous-add", AccountID: account.ID.String(), ExpectedAccountVersion: 4, ProductID: fixture.productID.String(), Quantity: 1})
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
			loser.result, loser.err = service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "retry-add-after-refresh", AccountID: account.ID.String(), ExpectedAccountVersion: 5, ProductID: fixture.productID.String(), Quantity: 1})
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
		command := AddDraftLineCommand{Key: "concurrent-replay", AccountID: account.ID.String(), ExpectedAccountVersion: 6, ProductID: fixture.freeID.String(), Quantity: 2}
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
		if replayA.err != nil || replayB.err != nil || replayA.result.Line == nil || replayB.result.Line == nil || *replayA.result.Line != *replayB.result.Line {
			return fmt.Errorf("same-key replay mismatch: %v %v", replayA.err, replayB.err)
		}
		if replayA.result.AccountVersion != 7 || replayA.result.TotalMinor != 1475 {
			return fmt.Errorf("concurrent replay changed account: %+v", replayA.result)
		}
		if _, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: command.Key, AccountID: command.AccountID, ExpectedAccountVersion: command.ExpectedAccountVersion, ProductID: command.ProductID, Quantity: command.Quantity + 1}); !errors.Is(err, ErrIdempotencyConflict) {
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
		replay, err := service.AddDraftLine(ctx, tokenB, AddDraftLineCommand{Key: "concurrent-replay", AccountID: account.ID.String(), ExpectedAccountVersion: 6, ProductID: fixture.freeID.String(), Quantity: 2})
		if err != nil {
			return err
		}
		if replay.Line == nil || savedAdd.Line == nil || *replay.Line != *savedAdd.Line || replay.TotalMinor != 1475 {
			return errors.New("same-key result did not survive encrypted vault reopen")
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
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "zero-quantity", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.freeID.String(), Quantity: 0}); !errors.Is(err, ErrInvalidQuantity) {
			return fmt.Errorf("zero quantity error = %v", err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "overflow-quantity", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), Quantity: 2}); !errors.Is(err, ErrAmountOverflow) {
			return fmt.Errorf("line amount overflow error = %v", err)
		}
		large, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "large-but-valid", AccountID: account.ID.String(), ExpectedAccountVersion: 1, ProductID: fixture.productID.String(), Quantity: 1})
		if err != nil || large.Line == nil {
			return fmt.Errorf("large exact line within int64: result=%+v err=%v", large, err)
		}
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "account-total-overflow", AccountID: account.ID.String(), ExpectedAccountVersion: 2, ProductID: fixture.productID.String(), Quantity: 1}); !errors.Is(err, ErrAmountOverflow) {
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
			_, got := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: fmt.Sprintf("rollback-%d", index), AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), Quantity: 1})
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
		ok, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "after-rollback", AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), Quantity: 1})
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
		if _, err := service.AddDraftLine(ctx, tokenA, AddDraftLineCommand{Key: "after-rollback", AccountID: base.ID.String(), ExpectedAccountVersion: base.Version, ProductID: fixture.freeID.String(), Quantity: 1}); !errors.Is(err, ErrForbidden) {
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

func TestConfirmationRemainsClosedUntilVariantAndInventoryPrerequisitesExist(t *testing.T) {
	fixture := newOrderFixture(t, 125, 0)
	fixture.withServices(t, func(_ context.Context, _ *keycustody.StoreLease, service *Service, _ *catalogservice.SessionReader, token authentication.SessionToken, _ authentication.SessionToken) error {
		if err := service.ConfirmDraft(context.Background(), token, "00000000000000000000000000000001", 1, "confirm-key"); !errors.Is(err, ErrConfirmationBlocked) {
			return fmt.Errorf("draft confirmation error = %v", err)
		}
		return nil
	})
}
