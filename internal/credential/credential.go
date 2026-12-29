package credential

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

const (
	MinPasswordCodePoints  = 15
	MaxPasswordBytes       = 1024
	MaxPasswordCodePoints  = 512
	saltSize               = 16
	verifierSize           = 32
	maxConcurrentKDFs      = 4
	maxQueuedVerifications = 8
)

type ProfileID string

const (
	CandidateOWASP19MiB ProfileID = "argon2id-19mib-t2-p1"
	CandidateOWASP9MiB  ProfileID = "argon2id-9mib-t4-p1"
)

var (
	ErrInvalidVerifier            = errors.New("password verifier is invalid")
	ErrInvalidContext             = errors.New("password verifier context is required")
	ErrInvalidProfile             = errors.New("Argon2id candidate profile is unsupported")
	ErrPasswordPolicy             = errors.New("password does not meet the initial password policy")
	ErrCredentialExists           = errors.New("an enabled password credential already exists for the actor")
	ErrCredentialProvision        = errors.New("password credential could not be created")
	ErrAuthenticationFailed       = errors.New("authentication failed")
	ErrCredentialStateUnavailable = errors.New("credential state is unavailable")
	ErrVerificationBusy           = errors.New("password verification capacity is full")
	processActiveKDFs             = make(chan struct{}, maxConcurrentKDFs)
	processKDFAdmissions          = make(chan struct{}, maxConcurrentKDFs+maxQueuedVerifications)
)

// CredentialID selects a persisted credential; it is not proof of identity.
type CredentialID string

func (credentialID CredentialID) String() string {
	return string(credentialID)
}

// VerifiedCredential is an opaque proof returned only after password
// verification and fresh state validation. Its zero value is invalid.
type VerifiedCredential struct {
	actorID      identity.ActorID
	credentialID CredentialID
	generation   int64
	scope        *verificationScope
}

type verificationScope struct {
	marker byte
}

func (verified VerifiedCredential) ActorID() identity.ActorID {
	return verified.actorID
}

func (verified VerifiedCredential) CredentialID() CredentialID {
	return verified.credentialID
}

func (verified VerifiedCredential) Generation() int64 {
	return verified.generation
}

type argonProfile struct {
	id          ProfileID
	timeCost    uint32
	memoryKiB   uint32
	parallelism uint8
}

type Verifier struct {
	store      verifierStore
	scope      *verificationScope
	profile    argonProfile
	active     chan struct{}
	admissions chan struct{}
	derive     func([]byte, []byte, uint32, uint32, uint8, uint32) []byte
}

type verifierStore interface {
	Transaction(context.Context, func(*sql.Tx) error) error
	OwnsTransaction(*sql.Tx) bool
}

type credentialRecord struct {
	credentialID     CredentialID
	actorID          identity.ActorID
	actorEnabled     int64
	method           string
	methodVersion    int64
	formatVersion    int64
	algorithm        string
	algorithmVersion int64
	profileID        ProfileID
	salt             []byte
	verifier         []byte
	timeCost         int64
	memoryKiB        int64
	parallelism      int64
	state            string
	generation       int64
	createdAt        string
	disabledAt       sql.NullString
	revokedAt        sql.NullString
}

// NewVerifier requires an explicit experimental profile and finite process-local
// admission limits. It does not choose production Argon2id settings.
func NewVerifier(store *storage.Store, profileID ProfileID, maxConcurrent, maxQueued int) (*Verifier, error) {
	if store == nil {
		return nil, ErrInvalidVerifier
	}
	return newVerifier(store, profileID, maxConcurrent, maxQueued)
}

// NewLeaseVerifier scopes credential operations to the active transaction
// capability supplied by an unlocked Vault; it never exposes or retains a raw
// Store handle.
func NewLeaseVerifier(lease *keycustody.StoreLease, profileID ProfileID, maxConcurrent, maxQueued int) (*Verifier, error) {
	if lease == nil {
		return nil, ErrInvalidVerifier
	}
	return newVerifier(lease, profileID, maxConcurrent, maxQueued)
}

func newVerifier(store verifierStore, profileID ProfileID, maxConcurrent, maxQueued int) (*Verifier, error) {
	if store == nil || maxConcurrent < 1 || maxConcurrent > maxConcurrentKDFs || maxQueued < 0 || maxQueued > maxQueuedVerifications {
		return nil, ErrInvalidVerifier
	}
	profile, ok := candidateProfile(profileID)
	if !ok {
		return nil, ErrInvalidProfile
	}
	return &Verifier{
		store:      store,
		scope:      &verificationScope{marker: 1},
		profile:    profile,
		active:     make(chan struct{}, maxConcurrent),
		admissions: make(chan struct{}, maxConcurrent+maxQueued),
		derive: func(password, salt []byte, timeCost, memoryKiB uint32, parallelism uint8, keyLength uint32) []byte {
			return argon2.IDKey(password, salt, timeCost, memoryKiB, parallelism, keyLength)
		},
	}, nil
}

// CreatePasswordCredential stores an Argon2id verifier for an existing enabled
// synthetic actor. The caller must be a trusted internal provisioning boundary;
// this method creates neither an actor nor an authenticated session.
func (verifier *Verifier) CreatePasswordCredential(ctx context.Context, actorID identity.ActorID, password string) (CredentialID, error) {
	if verifier == nil || verifier.store == nil || verifier.derive == nil {
		return "", ErrInvalidVerifier
	}
	if ctx == nil {
		return "", ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := identity.ParseActorID(actorID.String()); err != nil {
		return "", ErrCredentialProvision
	}
	normalizedPassword, err := normalizePassword(password)
	if err != nil {
		return "", ErrPasswordPolicy
	}
	defer clear(normalizedPassword)
	if err := verifier.validateEnrollmentActor(ctx, actorID); err != nil {
		if contextError(ctx, err) != nil {
			return "", contextError(ctx, err)
		}
		return "", err
	}
	release, err := verifier.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		clear(salt)
		return "", ErrCredentialProvision
	}
	defer clear(salt)
	encodedVerifier := verifier.derive(normalizedPassword, salt, verifier.profile.timeCost, verifier.profile.memoryKiB, verifier.profile.parallelism, verifierSize)
	defer clear(encodedVerifier)
	if len(encodedVerifier) != verifierSize {
		return "", ErrCredentialProvision
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	credentialID, err := randomCredentialID()
	if err != nil {
		return "", ErrCredentialProvision
	}
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)
	err = verifier.store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := ensureEnabledActor(ctx, tx, actorID); err != nil {
			return err
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actor_password_credentials WHERE actor_id = ? AND method = 'password' AND state = 'enabled'`, actorID.String()).Scan(&existing); err != nil {
			return ErrCredentialProvision
		}
		if existing != 0 {
			return ErrCredentialExists
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO actor_password_credentials (credential_id, actor_id, method, method_version, verifier_format_version, algorithm, algorithm_version, profile_id, salt, verifier, time_cost, memory_kib, parallelism, state, generation, created_at) VALUES (?, ?, 'password', 1, 1, 'argon2id', ?, ?, ?, ?, ?, ?, ?, 'enabled', 1, ?)`, credentialID.String(), actorID.String(), int64(argon2.Version), string(verifier.profile.id), salt, encodedVerifier, verifier.profile.timeCost, verifier.profile.memoryKiB, verifier.profile.parallelism, createdAt)
		if err != nil {
			return ErrCredentialProvision
		}
		return nil
	})
	if err != nil {
		if contextError(ctx, err) != nil {
			return "", contextError(ctx, err)
		}
		return "", err
	}
	return credentialID, nil
}

// VerifyPassword identifies the actor associated with credentialID only after
// a successful password check and fresh actor/credential-state revalidation.
// Argon2id cannot be interrupted after it starts; cancellation is checked before
// and after the KDF, and canceled results are never accepted.
func (verifier *Verifier) VerifyPassword(ctx context.Context, credentialID CredentialID, password string) (identity.ActorID, error) {
	verified, err := verifier.VerifyPasswordProof(ctx, credentialID, password)
	if err != nil {
		return "", err
	}
	return verified.actorID, nil
}

// VerifyPasswordProof returns the exact actor, credential, and generation that
// were verified. The proof carries no permissions or owner authority.
func (verifier *Verifier) VerifyPasswordProof(ctx context.Context, credentialID CredentialID, password string) (VerifiedCredential, error) {
	if verifier == nil || verifier.store == nil || verifier.derive == nil {
		return VerifiedCredential{}, ErrInvalidVerifier
	}
	if ctx == nil {
		return VerifiedCredential{}, ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return VerifiedCredential{}, err
	}
	if !validCredentialID(credentialID) {
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	normalizedPassword, err := normalizePassword(password)
	if err != nil {
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	defer clear(normalizedPassword)
	release, err := verifier.acquire(ctx)
	if err != nil {
		return VerifiedCredential{}, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return VerifiedCredential{}, err
	}
	initial, err := verifier.readCredential(ctx, credentialID)
	if err != nil {
		if contextError(ctx, err) != nil {
			return VerifiedCredential{}, contextError(ctx, err)
		}
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	encodedVerifier := verifier.derive(normalizedPassword, initial.salt, uint32(initial.timeCost), uint32(initial.memoryKiB), uint8(initial.parallelism), verifierSize)
	defer clear(encodedVerifier)
	if err := ctx.Err(); err != nil {
		return VerifiedCredential{}, err
	}
	if len(encodedVerifier) != verifierSize || subtle.ConstantTimeCompare(encodedVerifier, initial.verifier) != 1 {
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	current, err := verifier.readCredential(ctx, credentialID)
	if err != nil {
		if contextError(ctx, err) != nil {
			return VerifiedCredential{}, contextError(ctx, err)
		}
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	if !sameCredentialSnapshot(initial, current) {
		return VerifiedCredential{}, ErrAuthenticationFailed
	}
	if err := ctx.Err(); err != nil {
		return VerifiedCredential{}, err
	}
	return VerifiedCredential{actorID: initial.actorID, credentialID: initial.credentialID, generation: initial.generation, scope: verifier.scope}, nil
}

// ValidateVerifiedCredential rechecks the exact verified binding in a fresh
// store transaction before an internal caller establishes a session.
func (verifier *Verifier) ValidateVerifiedCredential(ctx context.Context, verified VerifiedCredential) error {
	if verifier == nil || verifier.store == nil {
		return ErrInvalidVerifier
	}
	if ctx == nil {
		return ErrInvalidContext
	}
	if !validVerifiedCredential(verified) {
		return ErrAuthenticationFailed
	}
	err := verifier.store.Transaction(ctx, func(tx *sql.Tx) error {
		return verifier.ValidateVerifiedCredentialTx(ctx, tx, verified)
	})
	if contextErr := contextError(ctx, err); contextErr != nil {
		return contextErr
	}
	if err != nil {
		if errors.Is(err, ErrAuthenticationFailed) {
			return ErrAuthenticationFailed
		}
		return ErrCredentialStateUnavailable
	}
	return nil
}

// ValidateVerifiedCredentialTx checks a proof using the caller-owned
// transaction, allowing session and future authorization checks to share one
// persistent-state snapshot.
func (verifier *Verifier) ValidateVerifiedCredentialTx(ctx context.Context, tx *sql.Tx, verified VerifiedCredential) error {
	if verifier == nil || verifier.store == nil || verifier.scope == nil || !validVerifiedCredential(verified) ||
		verified.scope != verifier.scope || !verifier.store.OwnsTransaction(tx) {
		return ErrAuthenticationFailed
	}
	return verifier.ValidateSessionBindingTx(ctx, tx, verified.actorID, verified.credentialID, verified.generation)
}

// ValidateSessionBindingTx fails closed unless the actor and exact credential
// generation are currently enabled in the caller's transaction.
func (verifier *Verifier) ValidateSessionBindingTx(ctx context.Context, tx *sql.Tx, actorID identity.ActorID, credentialID CredentialID, generation int64) error {
	if verifier == nil || verifier.store == nil {
		return ErrInvalidVerifier
	}
	if ctx == nil {
		return ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if tx == nil || !verifier.store.OwnsTransaction(tx) || generation < 1 || !validCredentialID(credentialID) {
		return ErrAuthenticationFailed
	}
	if _, err := identity.ParseActorID(actorID.String()); err != nil {
		return ErrAuthenticationFailed
	}
	record, err := readCredentialTx(ctx, tx, credentialID)
	if err != nil {
		if contextErr := contextError(ctx, err); contextErr != nil {
			return contextErr
		}
		if errors.Is(err, ErrAuthenticationFailed) || errors.Is(err, sql.ErrNoRows) {
			return ErrAuthenticationFailed
		}
		return ErrCredentialStateUnavailable
	}
	if record.actorID != actorID || record.generation != generation {
		return ErrAuthenticationFailed
	}
	return nil
}

// CredentialExists identifies known selectors for bounded failure tracking;
// it does not authenticate or reveal credential state to callers.
func (verifier *Verifier) CredentialExists(ctx context.Context, credentialID CredentialID) (bool, error) {
	if verifier == nil || verifier.store == nil {
		return false, ErrInvalidVerifier
	}
	if ctx == nil {
		return false, ErrInvalidContext
	}
	if !validCredentialID(credentialID) {
		return false, nil
	}
	var exists bool
	err := verifier.store.Transaction(ctx, func(tx *sql.Tx) error {
		var marker int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM actor_password_credentials AS c JOIN actors AS a ON a.actor_id = c.actor_id WHERE c.credential_id = ? AND c.state = 'enabled' AND a.is_enabled = 1`, credentialID.String()).Scan(&marker)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		exists = true
		return nil
	})
	if contextErr := contextError(ctx, err); contextErr != nil {
		return false, contextErr
	}
	if err != nil {
		return false, ErrCredentialStateUnavailable
	}
	return exists, nil
}

func (verifier *Verifier) validateEnrollmentActor(ctx context.Context, actorID identity.ActorID) error {
	err := verifier.store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := ensureEnabledActor(ctx, tx, actorID); err != nil {
			return ErrCredentialProvision
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actor_password_credentials WHERE actor_id = ? AND method = 'password' AND state = 'enabled'`, actorID.String()).Scan(&existing); err != nil {
			return ErrCredentialProvision
		}
		if existing != 0 {
			return ErrCredentialExists
		}
		return nil
	})
	if err != nil {
		if contextError(ctx, err) != nil {
			return contextError(ctx, err)
		}
		if errors.Is(err, ErrCredentialExists) {
			return ErrCredentialExists
		}
		return ErrCredentialProvision
	}
	return nil
}

func ensureEnabledActor(ctx context.Context, tx *sql.Tx, actorID identity.ActorID) error {
	var enabled int64
	if err := tx.QueryRowContext(ctx, `SELECT is_enabled FROM actors WHERE actor_id = ?`, actorID.String()).Scan(&enabled); err != nil || enabled != 1 {
		return ErrCredentialProvision
	}
	return nil
}

func (verifier *Verifier) readCredential(ctx context.Context, credentialID CredentialID) (credentialRecord, error) {
	var record credentialRecord
	err := verifier.store.Transaction(ctx, func(tx *sql.Tx) error {
		var err error
		record, err = readCredentialTx(ctx, tx, credentialID)
		return err
	})
	if err != nil {
		return credentialRecord{}, err
	}
	return record, nil
}

func readCredentialTx(ctx context.Context, tx *sql.Tx, credentialID CredentialID) (credentialRecord, error) {
	var record credentialRecord
	err := tx.QueryRowContext(ctx, `SELECT c.credential_id, c.actor_id, a.is_enabled, c.method, c.method_version, c.verifier_format_version, c.algorithm, c.algorithm_version, c.profile_id, c.salt, c.verifier, c.time_cost, c.memory_kib, c.parallelism, c.state, c.generation, c.created_at, c.disabled_at, c.revoked_at FROM actor_password_credentials AS c JOIN actors AS a ON a.actor_id = c.actor_id WHERE c.credential_id = ?`, credentialID.String()).Scan(
		&record.credentialID,
		&record.actorID,
		&record.actorEnabled,
		&record.method,
		&record.methodVersion,
		&record.formatVersion,
		&record.algorithm,
		&record.algorithmVersion,
		&record.profileID,
		&record.salt,
		&record.verifier,
		&record.timeCost,
		&record.memoryKiB,
		&record.parallelism,
		&record.state,
		&record.generation,
		&record.createdAt,
		&record.disabledAt,
		&record.revokedAt,
	)
	if err != nil {
		return credentialRecord{}, err
	}
	if err := validateCredentialRecord(record, credentialID); err != nil {
		return credentialRecord{}, err
	}
	return record, nil
}

func validVerifiedCredential(verified VerifiedCredential) bool {
	if verified.scope == nil || verified.generation < 1 || !validCredentialID(verified.credentialID) {
		return false
	}
	_, err := identity.ParseActorID(verified.actorID.String())
	return err == nil
}

func validateCredentialRecord(record credentialRecord, requestedID CredentialID) error {
	if record.credentialID != requestedID || !validCredentialID(record.credentialID) || record.actorEnabled != 1 || record.state != "enabled" ||
		record.method != "password" || record.methodVersion != 1 || record.formatVersion != 1 || record.algorithm != "argon2id" ||
		record.algorithmVersion != int64(argon2.Version) || record.generation < 1 || len(record.salt) != saltSize || len(record.verifier) != verifierSize ||
		record.disabledAt.Valid || record.revokedAt.Valid || !validTimestamp(record.createdAt) {
		return ErrAuthenticationFailed
	}
	if _, err := identity.ParseActorID(record.actorID.String()); err != nil {
		return ErrAuthenticationFailed
	}
	profile, ok := candidateProfile(record.profileID)
	if !ok || record.timeCost != int64(profile.timeCost) || record.memoryKiB != int64(profile.memoryKiB) || record.parallelism != int64(profile.parallelism) {
		return ErrAuthenticationFailed
	}
	return nil
}

func sameCredentialSnapshot(left, right credentialRecord) bool {
	return left.credentialID == right.credentialID && left.actorID == right.actorID && left.actorEnabled == right.actorEnabled &&
		left.method == right.method && left.methodVersion == right.methodVersion && left.formatVersion == right.formatVersion &&
		left.algorithm == right.algorithm && left.algorithmVersion == right.algorithmVersion && left.profileID == right.profileID &&
		left.timeCost == right.timeCost && left.memoryKiB == right.memoryKiB && left.parallelism == right.parallelism &&
		left.state == right.state && left.generation == right.generation && left.createdAt == right.createdAt &&
		left.disabledAt == right.disabledAt && left.revokedAt == right.revokedAt && bytesEqual(left.salt, right.salt) &&
		subtle.ConstantTimeCompare(left.verifier, right.verifier) == 1
}

func (verifier *Verifier) acquire(ctx context.Context) (func(), error) {
	select {
	case verifier.admissions <- struct{}{}:
	default:
		return nil, ErrVerificationBusy
	}
	select {
	case processKDFAdmissions <- struct{}{}:
	case <-ctx.Done():
		<-verifier.admissions
		return nil, ctx.Err()
	default:
		<-verifier.admissions
		return nil, ErrVerificationBusy
	}
	select {
	case verifier.active <- struct{}{}:
	case <-ctx.Done():
		<-processKDFAdmissions
		<-verifier.admissions
		return nil, ctx.Err()
	}
	select {
	case processActiveKDFs <- struct{}{}:
		return func() {
			<-processActiveKDFs
			<-verifier.active
			<-processKDFAdmissions
			<-verifier.admissions
		}, nil
	case <-ctx.Done():
		<-verifier.active
		<-processKDFAdmissions
		<-verifier.admissions
		return nil, ctx.Err()
	}
}

func candidateProfile(profileID ProfileID) (argonProfile, bool) {
	switch profileID {
	case CandidateOWASP19MiB:
		return argonProfile{id: CandidateOWASP19MiB, timeCost: 2, memoryKiB: 19456, parallelism: 1}, true
	case CandidateOWASP9MiB:
		return argonProfile{id: CandidateOWASP9MiB, timeCost: 4, memoryKiB: 9216, parallelism: 1}, true
	default:
		return argonProfile{}, false
	}
}

func normalizePassword(password string) ([]byte, error) {
	if len(password) > MaxPasswordBytes || !utf8.ValidString(password) {
		return nil, ErrPasswordPolicy
	}
	normalized := norm.NFC.String(password)
	if len(normalized) > MaxPasswordBytes {
		return nil, ErrPasswordPolicy
	}
	codePoints := utf8.RuneCountInString(normalized)
	if codePoints < MinPasswordCodePoints || codePoints > MaxPasswordCodePoints {
		return nil, ErrPasswordPolicy
	}
	return []byte(normalized), nil
}

func randomCredentialID() (CredentialID, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		clear(value)
		return "", err
	}
	encoded := make([]byte, hex.EncodedLen(len(value)))
	hex.Encode(encoded, value)
	clear(value)
	return CredentialID(encoded), nil
}

func validCredentialID(credentialID CredentialID) bool {
	value := string(credentialID)
	if len(value) != 32 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func validTimestamp(value string) bool {
	if strings.TrimSpace(value) != value || value == "" {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func bytesEqual(left, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare(left, right) == 1
}

func contextError(ctx context.Context, err error) error {
	if ctx == nil {
		return ErrInvalidContext
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}
