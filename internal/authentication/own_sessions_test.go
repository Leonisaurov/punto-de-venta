package authentication

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
)

func TestOwnSessionInventoryAndSelectiveRevocation(t *testing.T) {
	f := newTestFixture(t, nil)
	ctx := context.Background()
	otherActor := identity.ActorID("00000000000000000000000000000103")
	if err := f.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, otherActor.String(), authTestRoleID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	otherCredential, err := f.verifier.CreatePasswordCredential(ctx, otherActor, authTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	login := func(id credential.CredentialID, opts SessionOptions) (SessionToken, string) {
		t.Helper()
		token, csrf, err := f.service.LoginWithCSRF(ctx, id, authTestPassword, opts)
		if err != nil {
			t.Fatal(err)
		}
		return token, csrf
	}
	first, firstCSRF := login(f.credentialID, defaultSessionOptions())
	f.clock.Advance(time.Minute)
	second, secondCSRF := login(f.credentialID, defaultSessionOptions())
	foreign, foreignCSRF := login(otherCredential, defaultSessionOptions())
	short := defaultSessionOptions()
	short.InactivityLifetime = time.Second
	expired, _ := login(f.credentialID, short)
	f.clock.Advance(time.Minute)
	list := func(token SessionToken, csrf string) ([]OwnSession, error) {
		var views []OwnSession
		err := f.store.Transaction(ctx, func(tx *sql.Tx) error {
			var err error
			views, err = f.service.ListOwnSessions(ctx, tx, token, csrf)
			return err
		})
		return views, err
	}
	revoke := func(token SessionToken, csrf, target string) error {
		return f.store.Transaction(ctx, func(tx *sql.Tx) error {
			return f.service.RevokeOtherOwnSession(ctx, tx, token, csrf, target)
		})
	}
	views, err := list(first, firstCSRF)
	if err != nil || len(views) != 2 || !views[0].Current || views[1].Current {
		t.Fatalf("own list: %v, count=%d", err, len(views))
	}
	if !views[0].LastActivity.Equal(views[0].CreatedAt) || !views[1].LastActivity.Equal(views[1].CreatedAt) {
		t.Fatal("passive list renewed inactivity")
	}
	for _, view := range views {
		for _, token := range []SessionToken{first, second, foreign, expired} {
			digest := sha256.Sum256(decodedTokenBytes(t, token))
			if view.ID == string(token) || view.ID == base64.RawURLEncoding.EncodeToString(digest[:]) || view.ID == firstCSRF || view.ID == secondCSRF || view.ID == foreignCSRF {
				t.Fatal("management ID leaked authentication material")
			}
		}
		if !validManagementID(view.ID) {
			t.Fatal("invalid independent management ID")
		}
	}
	other, err := list(foreign, foreignCSRF)
	if err != nil || len(other) != 1 || !other[0].Current {
		t.Fatalf("foreign own list: %v %d", err, len(other))
	}
	if _, err := list(first, secondCSRF); !errors.Is(err, ErrCSRFInvalid) {
		t.Fatalf("wrong csrf list: %v", err)
	}
	if err := revoke(first, secondCSRF, views[1].ID); !errors.Is(err, ErrCSRFInvalid) {
		t.Fatalf("wrong csrf revoke: %v", err)
	}
	if err := revoke(first, firstCSRF, views[0].ID); !errors.Is(err, ErrCurrentSession) {
		t.Fatalf("current session revoke: %v", err)
	}
	if err := revoke(first, firstCSRF, other[0].ID); err != nil {
		t.Fatalf("foreign ID opaque no-op: %v", err)
	}
	if _, err := f.validate(foreign); err != nil {
		t.Fatal("foreign actor was revoked")
	}
	if _, err := f.validate(second); err != nil {
		t.Fatal("target revoked before valid request")
	}
	if err := revoke(first, firstCSRF, views[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := revoke(first, firstCSRF, views[1].ID); err != nil {
		t.Fatal("repeat should be opaque no-op")
	}
	if _, err := f.validate(second); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("revoked session: %v", err)
	}
	if _, err := f.validate(expired); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("expired session: %v", err)
	}
	if _, err := f.validate(first); err != nil {
		t.Fatal("caller revoked")
	}
	if err := revoke(second, secondCSRF, other[0].ID); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("stale caller: %v", err)
	}
	views, err = list(first, firstCSRF)
	if err != nil || len(views) != 1 || !views[0].Current {
		t.Fatalf("revised list: %v %d", err, len(views))
	}
	t.Log("PASS: opaque IDs, passive inventory, actor isolation, stale CSRF, current-session protection, selective and repeated revocation.")
}

func TestOwnSessionInventoryRejectsInvalidCredentialBinding(t *testing.T) {
	f := newTestFixture(t, nil)
	ctx := context.Background()
	other, _, err := f.service.LoginWithCSRF(ctx, f.credentialID, authTestPassword, defaultSessionOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET generation = generation + 1 WHERE credential_id = ?`, f.credentialID.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first, csrf, err := f.service.LoginWithCSRF(ctx, f.credentialID, authTestPassword, defaultSessionOptions())
	if err != nil {
		t.Fatal(err)
	}
	list := func() error {
		return f.store.Transaction(ctx, func(tx *sql.Tx) error {
			views, err := f.service.ListOwnSessions(ctx, tx, first, csrf)
			if err == nil && (len(views) != 1 || !views[0].Current) {
				t.Fatalf("stale credential listed: %d", len(views))
			}
			return err
		})
	}
	if err := list(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.validate(other); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("stale token still usable: %v", err)
	}
	if err := f.store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, authTestActorID.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := list(); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("disabled caller listed sessions: %v", err)
	}
}
