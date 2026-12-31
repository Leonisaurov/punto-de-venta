package authentication

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
)

var (
	ErrInvalidSessionPolicy = errors.New("session policy is invalid")
	ErrSessionInvalid       = errors.New("session is invalid")
	ErrSessionCapacity      = errors.New("session capacity is full")
	ErrSessionUnavailable   = errors.New("session state is unavailable")
	ErrClockRollback        = errors.New("authentication clock moved backwards")
)

// SessionToken is a high-entropy bearer value. Callers must not log or persist
// it; only its SHA-256 digest is retained by Service.
type SessionToken string

type SessionOptions struct {
	AbsoluteLifetime   time.Duration
	InactivityLifetime time.Duration
	ShiftScope         string
}

// AuthenticatedIdentity establishes identity only; it carries no permissions
// or owner-authority assertion.
type AuthenticatedIdentity struct {
	ActorID              identity.ActorID
	CredentialID         credential.CredentialID
	CredentialGeneration int64
	InstallationScope    string
	ShiftScope           string
}

type sessionRecord struct {
	managementID string
	actorID      identity.ActorID
	credentialID credential.CredentialID
	generation   int64
	createdAt    time.Time
	lastActivity time.Time
	expiresAt    time.Time
	inactivity   time.Duration
	installation string
	shiftScope   string
	csrfToken    string
}

func (service *Service) issueSession(ctx context.Context, verified credential.VerifiedCredential, options SessionOptions) (SessionToken, error) {
	if service == nil || service.verifier == nil {
		return "", ErrInvalidConfig
	}
	if ctx == nil {
		return "", credential.ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := service.validateSessionOptions(options); err != nil {
		return "", err
	}
	if service.isClosed() {
		return "", ErrServiceClosed
	}
	if err := service.verifier.ValidateVerifiedCredential(ctx, verified); err != nil {
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			return "", credential.ErrAuthenticationFailed
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return "", contextErr
		}
		return "", ErrAuthenticationBusy
	}

	var tokenBytes [32]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		clear(tokenBytes[:])
		return "", ErrAuthenticationBusy
	}
	token := SessionToken(base64.RawURLEncoding.EncodeToString(tokenBytes[:]))
	digest := sha256.Sum256(tokenBytes[:])
	clear(tokenBytes[:])
	var csrfBytes [32]byte
	if _, err := rand.Read(csrfBytes[:]); err != nil {
		clear(csrfBytes[:])
		return "", ErrAuthenticationBusy
	}
	csrfToken := base64.RawURLEncoding.EncodeToString(csrfBytes[:])
	clear(csrfBytes[:])

	var managementBytes [16]byte
	if _, err := rand.Read(managementBytes[:]); err != nil {
		return "", ErrAuthenticationBusy
	}
	managementID := base64.RawURLEncoding.EncodeToString(managementBytes[:])
	clear(managementBytes[:])
	record := sessionRecord{
		managementID: managementID,
		actorID:      verified.ActorID(),
		credentialID: verified.CredentialID(),
		generation:   verified.Generation(),
		inactivity:   options.InactivityLifetime,
		installation: service.config.InstallationScope,
		shiftScope:   options.ShiftScope,
		csrfToken:    csrfToken,
	}

	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed {
		return "", ErrServiceClosed
	}
	now := service.config.Now().UTC()
	record.createdAt = now
	record.lastActivity = now
	record.expiresAt = now.Add(options.AbsoluteLifetime)
	if err := service.observeTimeLocked(now); err != nil {
		return "", err
	}
	service.removeExpiredLocked(now)
	if _, exists := service.sessions[digest]; exists {
		return "", ErrAuthenticationBusy
	}
	if len(service.sessions) >= service.config.MaxSessions {
		return "", ErrSessionCapacity
	}
	actorSessions := 0
	for _, current := range service.sessions {
		if current.managementID == record.managementID {
			return "", ErrAuthenticationBusy
		}
		if current.actorID == record.actorID {
			actorSessions++
		}
	}
	if actorSessions >= service.config.MaxSessionsPerActor {
		return "", ErrSessionCapacity
	}
	service.sessions[digest] = record
	return token, nil
}

// Validate checks a token and its current actor/credential state inside the
// caller-owned transaction. Future business callers must resolve current
// permissions in this same transaction before using the returned identity.
func (service *Service) Validate(ctx context.Context, tx *sql.Tx, token SessionToken) (AuthenticatedIdentity, error) {
	return service.validate(ctx, tx, token, true)
}

// Inspect validates the same live binding without counting polling as activity.
func (service *Service) Inspect(ctx context.Context, tx *sql.Tx, token SessionToken) (AuthenticatedIdentity, error) {
	return service.validate(ctx, tx, token, false)
}

func (service *Service) validate(ctx context.Context, tx *sql.Tx, token SessionToken, touch bool) (AuthenticatedIdentity, error) {
	if service == nil || service.verifier == nil || tx == nil {
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	if ctx == nil {
		return AuthenticatedIdentity{}, credential.ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return AuthenticatedIdentity{}, err
	}
	digest, ok := tokenDigest(token)
	if !ok {
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	service.mu.Lock()
	now := service.config.Now().UTC()
	if service.closed || service.observeTimeLocked(now) != nil {
		service.mu.Unlock()
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	record, exists := service.sessions[digest]
	if !exists {
		service.mu.Unlock()
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	if sessionExpired(record, now) {
		delete(service.sessions, digest)
		service.mu.Unlock()
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	service.mu.Unlock()

	err := service.verifier.ValidateSessionBindingTx(ctx, tx, record.actorID, record.credentialID, record.generation)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return AuthenticatedIdentity{}, contextErr
		}
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			service.removeIfUnchanged(digest, record)
			return AuthenticatedIdentity{}, ErrSessionInvalid
		}
		return AuthenticatedIdentity{}, ErrSessionUnavailable
	}
	if err := ctx.Err(); err != nil {
		return AuthenticatedIdentity{}, err
	}

	service.mu.Lock()
	defer service.mu.Unlock()
	now = service.config.Now().UTC()
	if service.closed || service.observeTimeLocked(now) != nil {
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	current, exists := service.sessions[digest]
	if !exists || !sameSessionBinding(record, current) || sessionExpired(current, now) {
		delete(service.sessions, digest)
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	if now.Before(current.lastActivity) {
		delete(service.sessions, digest)
		return AuthenticatedIdentity{}, ErrSessionInvalid
	}
	if touch && now.After(current.lastActivity) {
		current.lastActivity = now
		service.sessions[digest] = current
	}
	return AuthenticatedIdentity{
		ActorID:              current.actorID,
		CredentialID:         current.credentialID,
		CredentialGeneration: current.generation,
		InstallationScope:    current.installation,
		ShiftScope:           current.shiftScope,
	}, nil
}

// SessionCSRFToken returns the synchronizer token paired with a live volatile
// session. Callers must also validate the session against its current database
// state before using this value in an authenticated response.
func (service *Service) SessionCSRFToken(token SessionToken) (string, error) {
	if service == nil {
		return "", ErrSessionInvalid
	}
	digest, ok := tokenDigest(token)
	if !ok {
		return "", ErrSessionInvalid
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	now := service.config.Now().UTC()
	if service.closed || service.observeTimeLocked(now) != nil {
		return "", ErrSessionInvalid
	}
	record, exists := service.sessions[digest]
	if !exists || sessionExpired(record, now) || len(record.csrfToken) != base64.RawURLEncoding.EncodedLen(32) {
		delete(service.sessions, digest)
		return "", ErrSessionInvalid
	}
	return record.csrfToken, nil
}

// ValidateCSRF checks the session-bound synchronizer token and current actor/
// credential state in the caller's transaction.
func (service *Service) ValidateCSRF(ctx context.Context, tx *sql.Tx, token SessionToken, submitted string) (AuthenticatedIdentity, error) {
	if submitted == "" {
		return AuthenticatedIdentity{}, ErrCSRFInvalid
	}
	expected, err := service.SessionCSRFToken(token)
	if err != nil {
		return AuthenticatedIdentity{}, err
	}
	if len(expected) != len(submitted) || subtle.ConstantTimeCompare([]byte(expected), []byte(submitted)) != 1 {
		return AuthenticatedIdentity{}, ErrCSRFInvalid
	}
	return service.Validate(ctx, tx, token)
}

// RevokeSession removes one session without exposing whether a token was known.
func (service *Service) RevokeSession(token SessionToken) bool {
	if service == nil {
		return false
	}
	digest, ok := tokenDigest(token)
	if !ok {
		return false
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed {
		return false
	}
	if _, exists := service.sessions[digest]; !exists {
		return false
	}
	delete(service.sessions, digest)
	return true
}

func (service *Service) RevokeActorSessions(actorID identity.ActorID) int {
	if service == nil {
		return 0
	}
	if _, err := identity.ParseActorID(actorID.String()); err != nil {
		return 0
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.revokeMatchingLocked(func(record sessionRecord) bool { return record.actorID == actorID })
}

func (service *Service) RevokeCredentialSessions(credentialID credential.CredentialID) int {
	if service == nil || len(credentialID) != 32 {
		return 0
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.revokeMatchingLocked(func(record sessionRecord) bool { return record.credentialID == credentialID })
}

// RevokeShiftSessions implements the explicit end-of-shift invalidation hook.
// Sessions without that shift scope are not affected.
func (service *Service) RevokeShiftSessions(shiftScope string) int {
	if service == nil || !validLabel(shiftScope, maxInstallationScopeBytes) {
		return 0
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.revokeMatchingLocked(func(record sessionRecord) bool { return record.shiftScope == shiftScope })
}

func (service *Service) revokeMatchingLocked(matches func(sessionRecord) bool) int {
	if service.closed {
		return 0
	}
	revoked := 0
	for digest, record := range service.sessions {
		if matches(record) {
			delete(service.sessions, digest)
			revoked++
		}
	}
	return revoked
}

// Close invalidates all volatile sessions. Process-local failed-attempt state
// remains until expiry or process exit. An Argon2id call already in progress
// cannot be interrupted, but its result cannot issue a session after shutdown.
func (service *Service) Close() error {
	if service == nil {
		return nil
	}
	service.mu.Lock()
	if !service.closed {
		service.closed = true
		if service.done != nil {
			close(service.done)
		}
		service.sessions = make(map[[32]byte]sessionRecord)
	}
	service.mu.Unlock()
	return nil
}

func (service *Service) removeIfUnchanged(digest [32]byte, record sessionRecord) {
	service.mu.Lock()
	defer service.mu.Unlock()
	current, exists := service.sessions[digest]
	if exists && sameSessionBinding(record, current) {
		delete(service.sessions, digest)
	}
}

func (service *Service) observeTimeLocked(now time.Time) error {
	if now.IsZero() {
		service.sessions = make(map[[32]byte]sessionRecord)
		return ErrClockRollback
	}
	if !service.lastObservedTime.IsZero() && now.Before(service.lastObservedTime) {
		service.sessions = make(map[[32]byte]sessionRecord)
		return ErrClockRollback
	}
	service.lastObservedTime = now
	return nil
}

func (service *Service) removeExpiredLocked(now time.Time) {
	for digest, record := range service.sessions {
		if sessionExpired(record, now) {
			delete(service.sessions, digest)
		}
	}
}

func sessionExpired(record sessionRecord, now time.Time) bool {
	return now.Before(record.createdAt) || now.Before(record.lastActivity) ||
		!now.Before(record.expiresAt) || !now.Before(record.lastActivity.Add(record.inactivity))
}

func sameSessionBinding(left, right sessionRecord) bool {
	return left.managementID == right.managementID && left.actorID == right.actorID && left.credentialID == right.credentialID &&
		left.generation == right.generation && left.createdAt.Equal(right.createdAt) &&
		left.expiresAt.Equal(right.expiresAt) && left.inactivity == right.inactivity &&
		left.installation == right.installation && left.shiftScope == right.shiftScope && left.csrfToken == right.csrfToken
}

func tokenDigest(token SessionToken) ([32]byte, bool) {
	value := string(token)
	if len(value) != base64.RawURLEncoding.EncodedLen(32) {
		return [32]byte{}, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != value {
		clear(decoded)
		return [32]byte{}, false
	}
	digest := sha256.Sum256(decoded)
	clear(decoded)
	return digest, true
}
