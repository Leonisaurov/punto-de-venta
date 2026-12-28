package credential

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	testRoleID                   = "0000000000000000000000000000000a"
	testActor1                   = identity.ActorID("00000000000000000000000000000001")
	testActor2                   = identity.ActorID("00000000000000000000000000000002")
	testCredential1 CredentialID = "00000000000000000000000000000011"
	testCredential2 CredentialID = "00000000000000000000000000000012"
	testPassword                 = "synthetic-password phrase for tests"
)

func TestMain(m *testing.M) {
	fmt.Printf("TEST_PROCESS credential GOOS=%s GOARCH=%s\n", runtime.GOOS, runtime.GOARCH)
	os.Exit(m.Run())
}

func TestPasswordCredentialPersistsAndVerifiesAfterReopen(t *testing.T) {
	ctx := context.Background()
	store, path, key := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	password := "Cafe\u0301 con leche y canela phrase"
	credentialID, err := verifier.CreatePasswordCredential(ctx, testActor1, password)
	if err != nil {
		t.Fatalf("create synthetic password credential: %v", err)
	}

	var salt, encodedVerifier []byte
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT salt, verifier FROM actor_password_credentials WHERE credential_id = ?`, credentialID.String()).Scan(&salt, &encodedVerifier)
	}); err != nil {
		t.Fatalf("read synthetic credential metadata: %v", err)
	}
	if len(salt) != saltSize || len(encodedVerifier) != verifierSize {
		t.Fatalf("persisted salt/verifier lengths = %d/%d; want %d/%d", len(salt), len(encodedVerifier), saltSize, verifierSize)
	}
	if bytes.Equal(encodedVerifier, []byte(password)) {
		t.Fatal("persisted verifier equals the plaintext password")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close encrypted credential store: %v", err)
	}

	store, err = storage.Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen encrypted credential store: %v", err)
	}
	verifier = newTestVerifier(t, store, CandidateOWASP19MiB)
	actorID, err := verifier.VerifyPassword(ctx, credentialID, strings.ReplaceAll(password, "e\u0301", "é"))
	if err != nil || actorID != testActor1 {
		t.Fatalf("verify normalized password after reopen = %q, %v; want actor %q", actorID, err, testActor1)
	}
	if _, err := verifier.VerifyPassword(ctx, CredentialID(testActor1.String()), password); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("actor ID used as credential selector error = %v; want generic authentication failure", err)
	}
	if _, err := verifier.VerifyPassword(ctx, credentialID, "incorrect synthetic password"); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("incorrect password error = %v; want generic authentication failure", err)
	}
	if _, err := verifier.VerifyPassword(ctx, credentialID, string(encodedVerifier)); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("stored verifier submitted as password error = %v; want generic authentication failure", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close reopened credential store: %v", err)
	}
	assertSecretAbsentFromArtifacts(t, path, password)
}

func TestIdenticalPasswordsReceiveUniqueSalts(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1, testActor2)
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	first, err := verifier.CreatePasswordCredential(ctx, testActor1, testPassword)
	if err != nil {
		t.Fatalf("create first synthetic credential: %v", err)
	}
	second, err := verifier.CreatePasswordCredential(ctx, testActor2, testPassword)
	if err != nil {
		t.Fatalf("create second synthetic credential: %v", err)
	}
	var firstSalt, secondSalt []byte
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT salt FROM actor_password_credentials WHERE credential_id = ?`, first.String()).Scan(&firstSalt); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT salt FROM actor_password_credentials WHERE credential_id = ?`, second.String()).Scan(&secondSalt)
	}); err != nil {
		t.Fatalf("read unique credential salts: %v", err)
	}
	if bytes.Equal(firstSalt, secondSalt) {
		t.Fatal("identical synthetic passwords received the same salt")
	}
}

func TestMissingDisabledAndDisabledActorCredentialsFailGenerically(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1, testActor2)
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	seedCredential(t, store, testActor1, testCredential1, "enabled")
	seedCredential(t, store, testActor2, testCredential2, "enabled")

	for _, credentialID := range []CredentialID{CredentialID("00000000000000000000000000000099")} {
		_, err := verifier.VerifyPassword(ctx, credentialID, testPassword)
		if !errors.Is(err, ErrAuthenticationFailed) || err.Error() != ErrAuthenticationFailed.Error() {
			t.Fatalf("missing credential %s error = %v; want generic authentication failure", credentialID, err)
		}
		if strings.Contains(err.Error(), testPassword) || strings.Contains(err.Error(), credentialID.String()) {
			t.Fatalf("authentication error disclosed submitted secret or selector: %v", err)
		}
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET state = 'disabled', disabled_at = '2026-12-28T00:00:00Z', generation = generation + 1 WHERE credential_id = ?`, testCredential1.String())
		return err
	}); err != nil {
		t.Fatalf("disable synthetic credential fixture: %v", err)
	}
	if _, err := verifier.VerifyPassword(ctx, testCredential1, testPassword); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("disabled credential error = %v; want generic authentication failure", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, testActor2.String())
		return err
	}); err != nil {
		t.Fatalf("disable synthetic actor fixture: %v", err)
	}
	if _, err := verifier.VerifyPassword(ctx, testCredential2, testPassword); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("disabled actor error = %v; want generic authentication failure", err)
	}
}

func TestMalformedCredentialVersionsAndParametersFailBeforeKDF(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	seedCredential(t, store, testActor1, testCredential1, "enabled")
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	kdfCalls := 0
	verifier.derive = func([]byte, []byte, uint32, uint32, uint8, uint32) []byte {
		kdfCalls++
		return testVerifierBytes()
	}
	mutations := []struct {
		name  string
		query string
	}{
		{name: "method version", query: `UPDATE actor_password_credentials SET method_version = 99`},
		{name: "verifier format version", query: `UPDATE actor_password_credentials SET verifier_format_version = 99`},
		{name: "unknown method", query: `UPDATE actor_password_credentials SET method = 'future-method'`},
		{name: "unknown algorithm", query: `UPDATE actor_password_credentials SET algorithm = 'unknown-kdf'`},
		{name: "unsupported Argon2 version", query: `UPDATE actor_password_credentials SET algorithm_version = 255`},
		{name: "unknown profile", query: `UPDATE actor_password_credentials SET profile_id = 'unreviewed-profile'`},
		{name: "excessive memory", query: `UPDATE actor_password_credentials SET memory_kib = 262144`},
		{name: "unsupported work factor", query: `UPDATE actor_password_credentials SET time_cost = 16`},
		{name: "unsupported parallelism", query: `UPDATE actor_password_credentials SET parallelism = 8`},
		{name: "short salt", query: `UPDATE actor_password_credentials SET salt = zeroblob(8)`},
		{name: "short verifier", query: `UPDATE actor_password_credentials SET verifier = zeroblob(16)`},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			if err := store.Transaction(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, mutation.query+` WHERE credential_id = ?`, testCredential1.String())
				return err
			}); err != nil {
				t.Fatalf("persist malformed synthetic credential record: %v", err)
			}
			if _, err := verifier.VerifyPassword(ctx, testCredential1, testPassword); !errors.Is(err, ErrAuthenticationFailed) {
				t.Fatalf("malformed credential error = %v; want generic authentication failure", err)
			}
			if kdfCalls != 0 {
				t.Fatalf("malformed credential reached KDF %d times", kdfCalls)
			}
			if err := resetCredentialRecord(ctx, store); err != nil {
				t.Fatalf("restore valid synthetic credential record: %v", err)
			}
		})
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_password_credentials (credential_id, actor_id, method, method_version, verifier_format_version, algorithm, algorithm_version, profile_id, salt, verifier, time_cost, memory_kib, parallelism, state, generation, created_at) VALUES (?, ?, 'password', 1, 1, 'argon2id', 19, ?, ?, ?, 2, 262145, 1, 'enabled', 1, '2026-12-28T00:00:00Z')`, "00000000000000000000000000000013", testActor1.String(), string(CandidateOWASP19MiB), bytes.Repeat([]byte{1}, saltSize), testVerifierBytes())
		return err
	}); err == nil {
		t.Fatal("database accepted KDF parameters above its hard resource bound")
	}
}

func TestPasswordPolicyBoundsUnicodeAndDoesNotTruncate(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	kdfCalls := 0
	verifier.derive = func([]byte, []byte, uint32, uint32, uint8, uint32) []byte {
		kdfCalls++
		return testVerifierBytes()
	}
	invalidPasswords := []string{
		"short-password",
		strings.Repeat("p", 513),
		strings.Repeat("💩", 257),
		string([]byte{0xff, 0xfe, 0xfd}) + "long enough synthetic password",
	}
	for _, password := range invalidPasswords {
		if _, err := verifier.CreatePasswordCredential(ctx, testActor1, password); !errors.Is(err, ErrPasswordPolicy) {
			t.Fatalf("invalid password input (bytes=%d) error = %v; want ErrPasswordPolicy", len(password), err)
		}
	}
	if kdfCalls != 0 {
		t.Fatalf("invalid password input reached KDF %d times", kdfCalls)
	}
	longPassphrase := strings.Repeat("x", 64)
	if _, err := verifier.CreatePasswordCredential(ctx, testActor1, longPassphrase); err != nil {
		t.Fatalf("accept a 64-character password-only passphrase: %v", err)
	}
	if kdfCalls != 1 {
		t.Fatalf("accepted password reached KDF %d times; want 1", kdfCalls)
	}
}

func TestVerificationAdmissionBoundsActiveAndQueuedWork(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	seedCredential(t, store, testActor1, testCredential1, "enabled")
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseKDF := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseKDF()
	verifier.derive = func([]byte, []byte, uint32, uint32, uint8, uint32) []byte {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return testVerifierBytes()
	}
	firstResult := make(chan error, 1)
	go func() {
		_, err := verifier.VerifyPassword(ctx, testCredential1, testPassword)
		firstResult <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first verification did not enter the KDF")
	}

	queuedCtx, cancelQueued := context.WithCancel(ctx)
	queuedResult := make(chan error, 1)
	go func() {
		_, err := verifier.VerifyPassword(queuedCtx, testCredential1, testPassword)
		queuedResult <- err
	}()
	waitForAdmissionCount(t, verifier, 2)
	if _, err := verifier.VerifyPassword(ctx, testCredential1, testPassword); !errors.Is(err, ErrVerificationBusy) {
		t.Fatalf("verification beyond active+queued bound error = %v; want ErrVerificationBusy", err)
	}
	cancelQueued()
	select {
	case err := <-queuedResult:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled queued verification error = %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled queued verification did not return")
	}
	releaseKDF()
	select {
	case err := <-firstResult:
		if err != nil {
			t.Fatalf("active verification error = %v; want success", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active verification did not finish after releasing the KDF")
	}
}

func TestCredentialAndActorStateAreRevalidatedAfterKDF(t *testing.T) {
	for _, test := range []struct {
		name   string
		update string
	}{
		{name: "credential revoked", update: `UPDATE actor_password_credentials SET state = 'revoked', revoked_at = '2026-12-28T00:00:00Z', generation = generation + 1 WHERE credential_id = ?`},
		{name: "actor disabled", update: `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			store, _, _ := newEncryptedStore(t)
			seedActors(t, store, testActor1)
			seedCredential(t, store, testActor1, testCredential1, "enabled")
			verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseKDF := func() { releaseOnce.Do(func() { close(release) }) }
			defer releaseKDF()
			verifier.derive = func([]byte, []byte, uint32, uint32, uint8, uint32) []byte {
				close(started)
				<-release
				return testVerifierBytes()
			}
			result := make(chan error, 1)
			go func() {
				_, err := verifier.VerifyPassword(ctx, testCredential1, testPassword)
				result <- err
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("verification did not enter the KDF")
			}
			if err := store.Transaction(ctx, func(tx *sql.Tx) error {
				var err error
				if test.name == "credential revoked" {
					_, err = tx.ExecContext(ctx, test.update, testCredential1.String())
				} else {
					_, err = tx.ExecContext(ctx, test.update, testActor1.String())
				}
				return err
			}); err != nil {
				t.Fatalf("change persistent state during KDF: %v", err)
			}
			releaseKDF()
			select {
			case err := <-result:
				if !errors.Is(err, ErrAuthenticationFailed) {
					t.Fatalf("state change during KDF result error = %v; want generic authentication failure", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("verification did not finish after state change")
			}
		})
	}
}

func TestCancellationDuringKDFNeverReturnsAnActor(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	seedCredential(t, store, testActor1, testCredential1, "enabled")
	verifier := newTestVerifier(t, store, CandidateOWASP19MiB)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseKDF := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseKDF()
	verifier.derive = func([]byte, []byte, uint32, uint32, uint8, uint32) []byte {
		close(started)
		<-release
		return testVerifierBytes()
	}
	result := make(chan error, 1)
	go func() {
		_, err := verifier.VerifyPassword(ctx, testCredential1, testPassword)
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("verification did not enter the KDF")
	}
	cancel()
	releaseKDF()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled KDF result error = %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("verification did not finish after KDF cancellation")
	}
}

func TestArgon2CandidateMeasurement(t *testing.T) {
	profile := ProfileID(os.Getenv("PVD_ARGON2_PROFILE"))
	if profile == "" {
		t.Skip("hosted candidate measurement is opt-in")
	}
	if profile != CandidateOWASP19MiB && profile != CandidateOWASP9MiB {
		t.Fatalf("unknown hosted Argon2 candidate %q", profile)
	}
	ctx := context.Background()
	store, _, _ := newEncryptedStore(t)
	seedActors(t, store, testActor1)
	verifier := newTestVerifier(t, store, profile)
	credentialID, err := verifier.CreatePasswordCredential(ctx, testActor1, testPassword)
	if err != nil {
		t.Fatalf("prepare synthetic candidate credential: %v", err)
	}
	started := time.Now()
	if _, err := verifier.VerifyPassword(ctx, credentialID, testPassword); err != nil {
		t.Fatalf("verify synthetic candidate credential: %v", err)
	}
	t.Logf("ARGON2_CANDIDATE profile=%s verification_latency_ms=%.3f", profile, float64(time.Since(started).Nanoseconds())/1e6)
}

func newEncryptedStore(t *testing.T) (*storage.Store, string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.sqlite")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal("generate synthetic encrypted-store key")
	}
	store, err := storage.Create(context.Background(), path, key)
	if err != nil {
		t.Fatalf("create encrypted synthetic store: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
		clear(key)
	})
	return store, path, key
}

func seedActors(t *testing.T, store *storage.Store, actorIDs ...identity.ActorID) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO roles (role_id, name, is_enabled) VALUES (?, 'synthetic-password-test', 1)`, testRoleID); err != nil {
			return err
		}
		for _, actorID := range actorIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, actorID.String(), testRoleID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed fictitious persistent actors: %v", err)
	}
}

func seedCredential(t *testing.T, store *storage.Store, actorID identity.ActorID, credentialID CredentialID, state string) {
	t.Helper()
	ctx := context.Background()
	var revokedAt any
	var disabledAt any
	if state == "revoked" {
		revokedAt = "2026-12-28T00:00:00Z"
	}
	if state == "disabled" {
		disabledAt = "2026-12-28T00:00:00Z"
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_password_credentials (credential_id, actor_id, method, method_version, verifier_format_version, algorithm, algorithm_version, profile_id, salt, verifier, time_cost, memory_kib, parallelism, state, generation, created_at, disabled_at, revoked_at) VALUES (?, ?, 'password', 1, 1, 'argon2id', 19, ?, ?, ?, 2, 19456, 1, ?, 1, '2026-12-28T00:00:00Z', ?, ?)`, credentialID.String(), actorID.String(), string(CandidateOWASP19MiB), bytes.Repeat([]byte{7}, saltSize), testVerifierBytes(), state, disabledAt, revokedAt)
		return err
	}); err != nil {
		t.Fatalf("seed synthetic credential record: %v", err)
	}
}

func newTestVerifier(t *testing.T, store *storage.Store, profile ProfileID) *Verifier {
	t.Helper()
	verifier, err := NewVerifier(store, profile, 1, 1)
	if err != nil {
		t.Fatalf("construct isolated credential verifier: %v", err)
	}
	return verifier
}

func testVerifierBytes() []byte {
	return bytes.Repeat([]byte{0x42}, verifierSize)
}

func resetCredentialRecord(ctx context.Context, store *storage.Store) error {
	return store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET method = 'password', method_version = 1, verifier_format_version = 1, algorithm = 'argon2id', algorithm_version = 19, profile_id = ?, salt = ?, verifier = ?, time_cost = 2, memory_kib = 19456, parallelism = 1 WHERE credential_id = ?`, string(CandidateOWASP19MiB), bytes.Repeat([]byte{7}, saltSize), testVerifierBytes(), testCredential1.String())
		return err
	})
}

func waitForAdmissionCount(t *testing.T, verifier *Verifier, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(verifier.admissions) == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("verification admission count = %d; want %d", len(verifier.admissions), want)
}

func assertSecretAbsentFromArtifacts(t *testing.T, path, secret string) {
	t.Helper()
	for _, artifact := range []string{path, path + "-wal", path + "-journal", path + "-shm"} {
		contents, err := os.ReadFile(artifact)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read encrypted artifact %q: %v", artifact, err)
		}
		if bytes.Contains(contents, []byte(secret)) {
			t.Fatalf("plaintext password leaked into encrypted artifact %q", artifact)
		}
	}
}
