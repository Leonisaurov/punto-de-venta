package authentication

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	authTestActorID     identity.ActorID        = "00000000000000000000000000000101"
	authTestRoleID                              = "00000000000000000000000000000102"
	authTestPassword                            = "synthetic password phrase for auth tests"
	authTestCredential1 credential.CredentialID = "00000000000000000000000000000111"
	authTestCredential2 credential.CredentialID = "00000000000000000000000000000112"
)

func TestMain(m *testing.M) {
	fmt.Printf("TEST_PROCESS authentication GOOS=%s GOARCH=%s\n", runtime.GOOS, runtime.GOARCH)
	os.Exit(m.Run())
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
}

func (clock *testClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *testClock) Advance(duration time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(duration)
}

func (clock *testClock) Set(value time.Time) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = value
}

type testFixture struct {
	store        *storage.Store
	verifier     *credential.Verifier
	service      *Service
	credentialID credential.CredentialID
	clock        *testClock
}

func newTestFixture(t *testing.T, configure func(*Config)) *testFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "authentication.sqlite")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal("generate synthetic encrypted-store key")
	}
	store, err := storage.Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted synthetic store: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
		clear(key)
	})
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, 'synthetic-auth-test', 1)`, authTestRoleID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, authTestActorID.String(), authTestRoleID)
		return err
	}); err != nil {
		t.Fatalf("seed fictitious actor and role: %v", err)
	}
	verifier, err := credential.NewVerifier(store, credential.CandidateOWASP9MiB, 1, 1)
	if err != nil {
		t.Fatalf("create synthetic password verifier: %v", err)
	}
	credentialID, err := verifier.CreatePasswordCredential(ctx, authTestActorID, authTestPassword)
	if err != nil {
		t.Fatalf("create synthetic password credential: %v", err)
	}
	clock := newTestClock()
	config := SyntheticConfig()
	config.Now = clock.Now
	config.InstallationScope = fmt.Sprintf("synthetic-test-%s", t.Name())
	if configure != nil {
		configure(&config)
	}
	service, err := NewService(verifier, config)
	if err != nil {
		t.Fatalf("create bounded authentication service: %v", err)
	}
	t.Cleanup(func() {
		_ = service.Close()
		processAttemptRegistryMu.Lock()
		delete(processAttemptRegistry, config.InstallationScope)
		processAttemptRegistryMu.Unlock()
	})
	return &testFixture{store: store, verifier: verifier, service: service, credentialID: credentialID, clock: clock}
}

func defaultSessionOptions() SessionOptions {
	return SessionOptions{AbsoluteLifetime: 4 * time.Hour, InactivityLifetime: 20 * time.Minute, ShiftScope: "shift-00000001"}
}

func (fixture *testFixture) verified(t *testing.T) credential.VerifiedCredential {
	t.Helper()
	verified, err := fixture.verifier.VerifyPasswordProof(context.Background(), fixture.credentialID, authTestPassword)
	if err != nil {
		t.Fatalf("verify synthetic credential: %v", err)
	}
	return verified
}

func (fixture *testFixture) validate(token SessionToken) (AuthenticatedIdentity, error) {
	var authenticated AuthenticatedIdentity
	err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		var err error
		authenticated, err = fixture.service.Validate(context.Background(), tx, token)
		return err
	})
	return authenticated, err
}

func TestLoginIssuesOpaqueSessionAndValidatesCurrentIdentity(t *testing.T) {
	fixture := newTestFixture(t, nil)
	token, err := fixture.service.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions())
	if err != nil {
		t.Fatalf("login with synthetic password: %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(string(token))
	if err != nil || len(decoded) != 32 {
		t.Fatalf("session token decoding length = %d, error = %v; want 32 random bytes", len(decoded), err)
	}
	clear(decoded)
	identity, err := fixture.validate(token)
	if err != nil {
		t.Fatalf("validate newly issued session: %v", err)
	}
	if identity.ActorID != authTestActorID || identity.CredentialID != fixture.credentialID || identity.CredentialGeneration != 1 || identity.InstallationScope != fixture.service.config.InstallationScope || identity.ShiftScope != "shift-00000001" {
		t.Fatalf("authenticated identity = %+v; unexpected actor or session binding", identity)
	}
	if _, err := fixture.validate("malformed"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("malformed token error = %v; want generic invalid session", err)
	}
	if _, err := fixture.validate(SessionToken("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("unknown token error = %v; want generic invalid session", err)
	}

	if len(fixture.service.sessions) != 1 {
		t.Fatalf("in-memory session count = %d; want 1", len(fixture.service.sessions))
	}
	for storedDigest := range fixture.service.sessions {
		tokenBytes := decodedTokenBytes(t, token)
		digest := sha256.Sum256(tokenBytes)
		clear(tokenBytes)
		if storedDigest != digest {
			t.Fatal("session manager did not index the token by its SHA-256 digest")
		}
	}
	var persistedSessions int
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sessions'`).Scan(&persistedSessions)
	}); err != nil {
		t.Fatalf("check for persistent session schema: %v", err)
	}
	if persistedSessions != 0 {
		t.Fatal("initial session implementation unexpectedly persisted session state")
	}
	if !fixture.service.RevokeSession(token) {
		t.Fatal("revoke issued session for error-disclosure check")
	}
	if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) || strings.Contains(err.Error(), string(token)) {
		t.Fatalf("revoked-token failure = %v; want generic error without the raw token", err)
	}
}

func decodedTokenBytes(t *testing.T, token SessionToken) []byte {
	t.Helper()
	decoded, err := base64.RawURLEncoding.DecodeString(string(token))
	if err != nil {
		t.Fatalf("decode synthetic session token: %v", err)
	}
	defer clear(decoded)
	return append([]byte(nil), decoded...)
}

func TestIncorrectAndUnknownSelectorsShareTemporaryCooldown(t *testing.T) {
	fixture := newTestFixture(t, func(config *Config) {
		config.MaxFailedAttempts = 1
		config.FailureCooldown = time.Minute
		config.AttemptStateTTL = 2 * time.Minute
	})
	if _, err := fixture.service.Login(context.Background(), fixture.credentialID, "incorrect synthetic password phrase", defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("incorrect password error = %v; want generic authentication failure", err)
	}
	if len(fixture.service.sessions) != 0 {
		t.Fatal("incorrect password created a session")
	}
	if _, err := fixture.service.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("correct password during credential cooldown = %v; want generic authentication failure", err)
	}
	unknownOne := credential.CredentialID("00000000000000000000000000000201")
	unknownTwo := credential.CredentialID("00000000000000000000000000000202")
	if _, err := fixture.service.Login(context.Background(), unknownOne, authTestPassword, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("unknown selector error = %v; want generic authentication failure", err)
	}
	if _, err := fixture.service.Login(context.Background(), unknownTwo, authTestPassword, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("cycled unknown selector error = %v; want shared generic cooldown", err)
	}
	fixture.clock.Advance(time.Minute)
	token, err := fixture.service.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions())
	if err != nil || token == "" {
		t.Fatalf("login after temporary cooldown = %q, %v; want issued session", token, err)
	}
}

func TestAttemptTrackingCapacityNeverEvictsActiveCooldown(t *testing.T) {
	config := SyntheticConfig()
	config.MaxTrackedCredentials = 1
	config.MaxFailedAttempts = 1
	config.FailureCooldown = time.Minute
	config.AttemptStateTTL = 2 * time.Minute
	limiter := newAttemptLimiter(config)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	firstID := authTestCredential1
	first, err := limiter.begin(true, firstID, now)
	if err != nil {
		t.Fatalf("reserve first selector: %v", err)
	}
	first.finish(attemptFailed, now)
	if _, err := limiter.begin(true, authTestCredential2, now); !errors.Is(err, ErrAuthenticationBusy) {
		t.Fatalf("new selector at tracking capacity error = %v; want bounded overload", err)
	}
	if len(limiter.states) != 1 || limiter.states[firstID].cooldownUntil.IsZero() {
		t.Fatal("tracking-capacity pressure evicted active cooldown state")
	}
	second, err := limiter.begin(true, authTestCredential2, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("reserve selector after bounded state expiry: %v", err)
	}
	second.finish(attemptNeutral, now.Add(2*time.Minute))
}

func TestAuthenticationAdmissionBoundsQueueAndCancellation(t *testing.T) {
	admission := &admission{accepted: make(chan struct{}, 2), active: make(chan struct{}, 1)}
	done := make(chan struct{})
	firstRelease, err := admission.acquireOne(context.Background(), done)
	if err != nil {
		t.Fatalf("acquire active authentication slot: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiting := make(chan error, 1)
	go func() {
		release, err := admission.acquireOne(ctx, done)
		if err == nil {
			release()
		}
		waiting <- err
	}()
	waitForAdmissions(t, admission, 2)
	if _, err := admission.acquireOne(context.Background(), done); !errors.Is(err, ErrAuthenticationBusy) {
		t.Fatalf("full bounded queue error = %v; want overload", err)
	}
	cancel()
	if err := <-waiting; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled queued request error = %v; want context cancellation", err)
	}
	if got := len(admission.accepted); got != 1 {
		t.Fatalf("queued admission count after cancellation = %d; want only active request", got)
	}
	firstRelease()
	if len(admission.accepted) != 0 || len(admission.active) != 0 {
		t.Fatal("authentication admission slots leaked after release")
	}
	if cap(processAuthenticationAdmission.active) != 1 || cap(processAuthenticationAdmission.accepted) != 1+maxProcessQueuedKDFs {
		t.Fatal("process-wide authentication concurrency or queue ceiling changed")
	}
}

func TestProcessAdmissionBoundsAggregateQueuesAcrossServiceInstances(t *testing.T) {
	done := make(chan struct{})
	activeGate := newAdmission(1, 0)
	activeRelease, err := activeGate.acquire(context.Background(), done)
	if err != nil {
		t.Fatalf("acquire the process-wide active slot: %v", err)
	}

	const queuedServices = 8
	type waiter struct {
		cancel context.CancelFunc
		result chan error
	}
	waiters := make([]waiter, 0, queuedServices)
	gates := make([]*admission, 0, queuedServices)
	for range queuedServices {
		gate := newAdmission(1, 1)
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		gates = append(gates, gate)
		waiters = append(waiters, waiter{cancel: cancel, result: result})
		go func(gate *admission, ctx context.Context, result chan<- error) {
			release, err := gate.acquire(ctx, done)
			if err == nil {
				release()
			}
			result <- err
		}(gate, ctx, result)
	}
	waitForProcessAdmissions(t, 1+queuedServices)

	for index, gate := range gates {
		if _, err := gate.acquire(context.Background(), done); !errors.Is(err, ErrAuthenticationBusy) {
			t.Fatalf("additional queued request for service %d = %v; want process-wide overload", index, err)
		}
	}
	if got := len(processAuthenticationAdmission.accepted); got != cap(processAuthenticationAdmission.accepted) {
		t.Fatalf("process queue count = %d; want fixed capacity %d", got, cap(processAuthenticationAdmission.accepted))
	}

	for _, waiter := range waiters {
		waiter.cancel()
	}
	for _, waiter := range waiters {
		if err := <-waiter.result; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled cross-service waiter error = %v; want cancellation", err)
		}
	}
	activeRelease()
	if len(processAuthenticationAdmission.accepted) != 0 || len(processAuthenticationAdmission.active) != 0 {
		t.Fatal("process-wide admission slots leaked after cross-service cancellation")
	}
}

func waitForAdmissions(t *testing.T, admission *admission, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(admission.accepted) == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("admitted requests = %d; want %d", len(admission.accepted), want)
}

func waitForProcessAdmissions(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(processAuthenticationAdmission.accepted) == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("process-wide admitted requests = %d; want %d", len(processAuthenticationAdmission.accepted), want)
}

func TestSessionActivityCannotExtendAbsoluteExpiryAndInactiveSessionsExpire(t *testing.T) {
	fixture := newTestFixture(t, nil)
	proof := fixture.verified(t)
	absoluteOptions := SessionOptions{AbsoluteLifetime: 20 * time.Minute, InactivityLifetime: 10 * time.Minute}
	absoluteToken, err := fixture.service.issueSession(context.Background(), proof, absoluteOptions)
	if err != nil {
		t.Fatalf("issue synthetic session: %v", err)
	}
	fixture.clock.Advance(9 * time.Minute)
	if _, err := fixture.validate(absoluteToken); err != nil {
		t.Fatalf("renew session activity: %v", err)
	}
	fixture.clock.Advance(9 * time.Minute)
	if _, err := fixture.validate(absoluteToken); err != nil {
		t.Fatalf("validate renewed session before absolute expiry: %v", err)
	}
	fixture.clock.Advance(2 * time.Minute)
	if _, err := fixture.validate(absoluteToken); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session at absolute expiry error = %v; want invalid session", err)
	}

	inactiveOptions := SessionOptions{AbsoluteLifetime: time.Hour, InactivityLifetime: 5 * time.Minute}
	inactiveToken, err := fixture.service.issueSession(context.Background(), proof, inactiveOptions)
	if err != nil {
		t.Fatalf("issue inactivity-limited synthetic session: %v", err)
	}
	fixture.clock.Advance(5 * time.Minute)
	if _, err := fixture.validate(inactiveToken); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session at inactivity expiry error = %v; want invalid session", err)
	}
}

func TestShiftEndRevokesAllMatchingSessionsOnly(t *testing.T) {
	fixture := newTestFixture(t, func(config *Config) {
		config.MaxSessions = 4
		config.MaxSessionsPerActor = 4
	})
	proof := fixture.verified(t)
	issue := func(scope string) SessionToken {
		t.Helper()
		options := defaultSessionOptions()
		options.ShiftScope = scope
		token, err := fixture.service.issueSession(context.Background(), proof, options)
		if err != nil {
			t.Fatalf("issue session for test scope %q: %v", scope, err)
		}
		return token
	}
	first, second := issue("fixture-shift-a"), issue("fixture-shift-a")
	other, unscoped := issue("fixture-shift-b"), issue("")
	for _, token := range []SessionToken{first, second, other, unscoped} {
		if _, err := fixture.validate(token); err != nil {
			t.Fatalf("session unexpectedly invalid before shift end: %v", err)
		}
	}
	if count := fixture.service.RevokeShiftSessions(""); count != 0 {
		t.Fatalf("empty scope revoked %d sessions", count)
	}
	if count := fixture.service.RevokeShiftSessions("fixture-shift-unknown"); count != 0 {
		t.Fatalf("unknown scope revoked %d sessions", count)
	}
	if count := fixture.service.RevokeShiftSessions("fixture-shift-a"); count != 2 {
		t.Fatalf("end of shift revoked %d sessions; want 2", count)
	}
	if count := fixture.service.RevokeShiftSessions("fixture-shift-a"); count != 0 {
		t.Fatalf("repeated shift end revoked %d sessions", count)
	}
	for _, token := range []SessionToken{first, second} {
		if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("ended shift token validation error = %v; want invalid session", err)
		}
	}
	for i, token := range []SessionToken{other, unscoped} {
		identity, err := fixture.validate(token)
		if err != nil || identity.ShiftScope != []string{"fixture-shift-b", ""}[i] {
			t.Fatalf("unaffected scope should remain valid: %v", err)
		}
	}
}

func TestSessionCapacityAndExplicitRevocationScopes(t *testing.T) {
	fixture := newTestFixture(t, func(config *Config) {
		config.MaxSessions = 3
		config.MaxSessionsPerActor = 3
	})
	proof := fixture.verified(t)
	options := defaultSessionOptions()
	first, err := fixture.service.issueSession(context.Background(), proof, options)
	if err != nil {
		t.Fatalf("issue first session: %v", err)
	}
	options.ShiftScope = "shift-00000002"
	second, err := fixture.service.issueSession(context.Background(), proof, options)
	if err != nil {
		t.Fatalf("issue second session: %v", err)
	}
	options.ShiftScope = "shift-00000003"
	third, err := fixture.service.issueSession(context.Background(), proof, options)
	if err != nil {
		t.Fatalf("issue third session: %v", err)
	}
	if first == second || first == third || second == third {
		t.Fatal("successful session issuance reused an opaque token")
	}
	if _, err := fixture.service.issueSession(context.Background(), proof, options); !errors.Is(err, ErrSessionCapacity) {
		t.Fatalf("session beyond finite actor/manager capacity error = %v; want capacity rejection", err)
	}
	if !fixture.service.RevokeSession(first) || fixture.service.RevokeSession(first) {
		t.Fatal("individual session revocation did not remove exactly one token")
	}
	if count := fixture.service.RevokeShiftSessions("shift-00000002"); count != 1 {
		t.Fatalf("end-of-shift revocation count = %d; want 1", count)
	}
	if _, err := fixture.validate(second); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("shift-ended session error = %v; want invalid session", err)
	}
	if count := fixture.service.RevokeCredentialSessions(fixture.credentialID); count != 1 {
		t.Fatalf("credential-wide revocation count = %d; want 1", count)
	}
	if _, err := fixture.validate(third); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("credential-revoked session error = %v; want invalid session", err)
	}
	actorToken, err := fixture.service.issueSession(context.Background(), proof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue actor-wide revocation session: %v", err)
	}
	if count := fixture.service.RevokeActorSessions(authTestActorID); count != 1 {
		t.Fatalf("actor-wide revocation count = %d; want 1", count)
	}
	if _, err := fixture.validate(actorToken); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("actor-revoked session error = %v; want invalid session", err)
	}
}

func TestCredentialGenerationAndActorStateInvalidateSessions(t *testing.T) {
	fixture := newTestFixture(t, nil)
	proof := fixture.verified(t)
	token, err := fixture.service.issueSession(context.Background(), proof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue generation-bound session: %v", err)
	}
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE actor_password_credentials SET generation = generation + 1 WHERE credential_id = ?`, fixture.credentialID.String())
		return err
	}); err != nil {
		t.Fatalf("advance synthetic credential generation: %v", err)
	}
	if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after credential generation change = %v; want invalid session", err)
	}

	newProof, err := fixture.verifier.VerifyPasswordProof(context.Background(), fixture.credentialID, authTestPassword)
	if err != nil {
		t.Fatalf("verify current credential generation: %v", err)
	}
	actorToken, err := fixture.service.issueSession(context.Background(), newProof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue current-generation session: %v", err)
	}
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, authTestActorID.String())
		return err
	}); err != nil {
		t.Fatalf("disable synthetic actor: %v", err)
	}
	if _, err := fixture.validate(actorToken); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after actor deactivation = %v; want invalid session", err)
	}
}

func TestCredentialRevocationInvalidatesSession(t *testing.T) {
	fixture := newTestFixture(t, nil)
	proof := fixture.verified(t)
	token, err := fixture.service.issueSession(context.Background(), proof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue revocation-test session: %v", err)
	}
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE actor_password_credentials SET state = 'revoked', generation = generation + 1, revoked_at = '2026-12-28T12:01:00Z' WHERE credential_id = ?`, fixture.credentialID.String())
		return err
	}); err != nil {
		t.Fatalf("revoke synthetic persistent credential: %v", err)
	}
	if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after credential revocation = %v; want invalid session", err)
	}
}

func TestStaleVerificationCannotIssueSessionAndManagerRestartInvalidatesAll(t *testing.T) {
	fixture := newTestFixture(t, func(config *Config) { config.MaxFailedAttempts = 1 })
	staleProof := fixture.verified(t)
	if err := fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE actor_password_credentials SET generation = generation + 1 WHERE credential_id = ?`, fixture.credentialID.String())
		return err
	}); err != nil {
		t.Fatalf("advance credential generation before issue: %v", err)
	}
	if _, err := fixture.service.issueSession(context.Background(), staleProof, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("issue stale verification proof error = %v; want generic authentication failure", err)
	}
	currentProof, err := fixture.verifier.VerifyPasswordProof(context.Background(), fixture.credentialID, authTestPassword)
	if err != nil {
		t.Fatalf("verify current synthetic credential: %v", err)
	}
	token, err := fixture.service.issueSession(context.Background(), currentProof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue current session: %v", err)
	}
	if _, err := fixture.service.Login(context.Background(), fixture.credentialID, "incorrect synthetic password phrase", defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("wrong password before manager restart = %v; want generic failure", err)
	}
	if err := fixture.service.Close(); err != nil {
		t.Fatalf("close authentication manager: %v", err)
	}
	config := SyntheticConfig()
	config.Now = fixture.clock.Now
	config.MaxFailedAttempts = 1
	config.InstallationScope = fixture.service.config.InstallationScope
	restarted, err := NewService(fixture.verifier, config)
	if err != nil {
		t.Fatalf("create restarted in-memory session manager: %v", err)
	}
	defer restarted.Close()
	err = fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		_, err := restarted.Validate(context.Background(), tx, token)
		return err
	})
	if !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after manager restart = %v; want invalid session", err)
	}
	if _, err := restarted.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("same-process manager reconstruction did not preserve attempt cooldown: %v", err)
	}
	fixture.clock.Advance(time.Minute)
	if _, err := restarted.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions()); err != nil {
		t.Fatalf("login after temporary cooldown expiration: %v", err)
	}
}

func TestClockRollbackInvalidatesVolatileSessions(t *testing.T) {
	fixture := newTestFixture(t, nil)
	proof := fixture.verified(t)
	token, err := fixture.service.issueSession(context.Background(), proof, defaultSessionOptions())
	if err != nil {
		t.Fatalf("issue rollback-test session: %v", err)
	}
	fixture.clock.Advance(time.Second)
	if _, err := fixture.validate(token); err != nil {
		t.Fatalf("validate before clock rollback: %v", err)
	}
	fixture.clock.Advance(-2 * time.Second)
	if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session during clock rollback = %v; want fail-closed invalid session", err)
	}
	fixture.clock.Advance(2 * time.Second)
	if _, err := fixture.validate(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after clock recovers = %v; want rollback-invalidated session", err)
	}
}

func TestSessionPolicyCannotExceedAdministratorLimits(t *testing.T) {
	fixture := newTestFixture(t, nil)
	options := defaultSessionOptions()
	options.AbsoluteLifetime = fixture.service.config.MaxAbsoluteLifetime + time.Second
	if _, err := fixture.service.Login(context.Background(), fixture.credentialID, authTestPassword, options); !errors.Is(err, ErrInvalidSessionPolicy) {
		t.Fatalf("excessive requested session lifetime error = %v; want policy rejection", err)
	}
	if _, err := fixture.service.issueSession(context.Background(), credential.VerifiedCredential{}, defaultSessionOptions()); !errors.Is(err, credential.ErrAuthenticationFailed) {
		t.Fatalf("zero-value verification proof issue error = %v; want generic authentication failure", err)
	}
}

func TestServiceShutdownRejectsNewAuthentication(t *testing.T) {
	fixture := newTestFixture(t, nil)
	if err := fixture.service.Close(); err != nil {
		t.Fatalf("shut down authentication service: %v", err)
	}
	if _, err := fixture.service.Login(context.Background(), fixture.credentialID, authTestPassword, defaultSessionOptions()); !errors.Is(err, ErrServiceClosed) {
		t.Fatalf("login after shutdown error = %v; want closed service", err)
	}
}

func TestPassiveInspectionDoesNotRenewInactivity(t *testing.T) {
	fixture := newTestFixture(t, nil)
	token, err := fixture.service.issueSession(context.Background(), fixture.verified(t), defaultSessionOptions())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		fixture.clock.Advance(5 * time.Minute)
		err = fixture.store.Transaction(context.Background(), func(tx *sql.Tx) error {
			_, err := fixture.service.Inspect(context.Background(), tx, token)
			return err
		})
		if i < 4 && err != nil {
			t.Fatal(err)
		}
		if i == 4 && !errors.Is(err, ErrSessionInvalid) {
			t.Fatalf("passive inspection extended idle lifetime: %v", err)
		}
	}
}

func TestConcurrentClockSamplingDoesNotLogout(t *testing.T) {
	base := time.Now()
	sampled, release := make(chan struct{}), make(chan struct{})
	secondSampled := make(chan struct{})
	var calls atomic.Int32
	now := func() time.Time {
		n := calls.Add(1)
		instant := base.Add(time.Duration(n) * time.Millisecond)
		if n == 1 {
			close(sampled)
			<-release
		} else if n == 2 {
			close(secondSampled)
		}
		return instant
	}
	makeToken := func(seed byte) SessionToken {
		bytes := make([]byte, 32)
		bytes[0] = seed
		return SessionToken(base64.RawURLEncoding.EncodeToString(bytes))
	}
	first, second := makeToken(1), makeToken(2)
	a, _ := tokenDigest(first)
	b, _ := tokenDigest(second)
	record := sessionRecord{createdAt: base, lastActivity: base, expiresAt: base.Add(time.Hour), inactivity: time.Hour,
		csrfToken: base64.RawURLEncoding.EncodeToString(make([]byte, 32))}
	config := SyntheticConfig()
	config.Now = now
	service := &Service{config: config, sessions: map[[32]byte]sessionRecord{a: record, b: record}}
	firstResult := make(chan error, 1)
	go func() { _, err := service.SessionCSRFToken(first); firstResult <- err }()
	select {
	case <-sampled:
	case <-time.After(time.Second):
		t.Fatal("first clock sample did not start")
	}
	secondStarted, secondResult := make(chan struct{}), make(chan error, 1)
	go func() { close(secondStarted); _, err := service.SessionCSRFToken(second); secondResult <- err }()
	<-secondStarted
	select {
	case <-secondSampled:
		t.Fatal("second request sampled time before acquiring the session lock")
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case err := <-secondResult:
		t.Fatalf("second request passed clock lock: %v", err)
	default:
	}
	close(release)
	for name, result := range map[string]<-chan error{"first": firstResult, "second": secondResult} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatalf("%s request: %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s request deadlocked", name)
		}
	}
	if _, err := service.SessionCSRFToken(second); err != nil {
		t.Fatalf("independent session afterwards: %v", err)
	}
}
