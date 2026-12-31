// Package enrollment implements an isolated, synthetic invitation lifecycle.
// It does not enroll devices, authenticate people, or grant any authority.
// All methods are for a trusted internal caller, never a public HTTP handler.
package enrollment

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	secretBytes = 32
	maxCapacity = 128
	maxLifetime = 15 * time.Minute
)

var (
	ErrConfiguration       = errors.New("invalid invitation configuration")
	ErrRejected            = errors.New("invitation rejected")
	ErrCapacity            = errors.New("invitation capacity unavailable")
	ErrUnavailable         = errors.New("invitation lifecycle unavailable")
	ErrSecretSerialization = errors.New("invitation secret cannot be serialized")
)

// Binding is a pair of opaque, nonzero, canonical 128-bit identifiers.
// The intended enrollment ID is assigned by the trusted caller; it is not
// an actor, role, network address, or proof of confirmation.
type Binding struct {
	InstallationID string
	EnrollmentID   string
}

// Secret is an opaque invitation, not a session or reusable credential.
// There is intentionally no public wire conversion in this isolated slice.
// Common log representations are redacted and generic serialization is
// rejected; this is defense in depth, not protection against memory access
// or arbitrary reflection. Do not persist or log raw values.
type Secret struct {
	wire string
}

const redactedSecret = "[redacted invitation]"

func (Secret) String() string               { return redactedSecret }
func (Secret) GoString() string             { return redactedSecret }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redactedSecret) }
func (Secret) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }
func (Secret) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }
func (Secret) GobEncode() ([]byte, error)   { return nil, ErrSecretSerialization }

// Generic decoding is not an invitation admission path.
func (*Secret) UnmarshalJSON([]byte) error { return ErrSecretSerialization }
func (*Secret) UnmarshalText([]byte) error { return ErrSecretSerialization }
func (*Secret) GobDecode([]byte) error     { return ErrSecretSerialization }

type record struct {
	enrollmentID string
	expiresAt    time.Time
}

// Invitations is a bounded, memory-only, single-installation lifecycle.
// Use only the pointer returned by New; do not copy it. Restart invalidates
// outstanding invitations. A backwards or invalid clock closes the instance.
type Invitations struct {
	mu             sync.Mutex
	installationID string
	capacity       int
	now            func() time.Time
	last           time.Time
	closed         bool
	records        map[[sha256.Size]byte]record
}

// New constructs a synthetic lifecycle for one installation. Limits here
// are conservative test bounds, not a production enrollment policy.
func New(installationID string, capacity int, now func() time.Time) (*Invitations, error) {
	if !validID(installationID) || capacity < 1 || capacity > maxCapacity || now == nil {
		return nil, ErrConfiguration
	}
	return &Invitations{installationID: installationID, capacity: capacity, now: now, records: make(map[[sha256.Size]byte]record)}, nil
}

// Issue creates a random 256-bit invitation and stores only its digest.
// A live invitation for an intended enrollment blocks replacement until it
// is consumed, explicitly revoked, or expires. No live entry is evicted.
func (s *Invitations) Issue(binding Binding, lifetime time.Duration) (Secret, error) {
	if s == nil || !s.validBinding(binding) || lifetime <= 0 || lifetime > maxLifetime {
		return Secret{}, ErrRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now, err := s.observe()
	if err != nil {
		return Secret{}, err
	}
	if len(s.records) >= s.capacity {
		return Secret{}, ErrCapacity
	}
	for _, r := range s.records {
		if r.enrollmentID == binding.EnrollmentID {
			return Secret{}, ErrCapacity
		}
	}
	var raw [secretBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Secret{}, ErrUnavailable
	}
	digest := sha256.Sum256(raw[:])
	if _, exists := s.records[digest]; exists {
		return Secret{}, ErrUnavailable
	}
	s.records[digest] = record{enrollmentID: binding.EnrollmentID, expiresAt: now.Add(lifetime)}
	return Secret{wire: base64.RawURLEncoding.EncodeToString(raw[:])}, nil
}

// Consume atomically removes a matching live invitation. A nil error means
// only that the invitation was consumed: the caller must still independently
// establish attended primary-computer confirmation, identity and policy.
// Incorrect scope, malformed, expired, revoked and replayed secrets all fail
// without revealing which condition applied.
func (s *Invitations) Consume(binding Binding, secret Secret) error {
	digest, ok := secretDigest(secret)
	if s == nil || !ok || !s.validBinding(binding) {
		return ErrRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.observe(); err != nil {
		return ErrRejected
	}
	r, exists := s.records[digest]
	if !exists || r.enrollmentID != binding.EnrollmentID {
		return ErrRejected
	}
	delete(s.records, digest)
	return nil
}

// Preview checks that the bearer is currently live for this exact trusted
// scope without consuming it. Callers must still separately establish an
// attended primary-computer confirmation, authenticate the person, resolve
// current authority, and perform any eventual binding atomically. Preview is
// suitable for a non-mutating preview path; it is not confirmation or proof
// of identity. Repeated calls are allowed until expiry, revocation, or consume.
func (s *Invitations) Preview(binding Binding, secret Secret) error {
	digest, ok := secretDigest(secret)
	if s == nil || !ok || !s.validBinding(binding) {
		return ErrRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.observe(); err != nil {
		return ErrRejected
	}
	r, exists := s.records[digest]
	if !exists || r.enrollmentID != binding.EnrollmentID {
		return ErrRejected
	}
	return nil
}

// Revoke invalidates the invitation for the exact intended enrollment.
// This trusted operation needs no copy of the bearer secret. Repeating it
// for an absent invitation is a no-op, never an enumeration mechanism.
func (s *Invitations) Revoke(binding Binding) error {
	if s == nil || !s.validBinding(binding) {
		return ErrRejected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.observe(); err != nil {
		return err
	}
	for digest, r := range s.records {
		if r.enrollmentID == binding.EnrollmentID {
			delete(s.records, digest)
		}
	}
	return nil
}

// Close irreversibly invalidates every outstanding invitation.
func (s *Invitations) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	clear(s.records)
}

func (s *Invitations) validBinding(binding Binding) bool {
	return validID(binding.InstallationID) && binding.InstallationID == s.installationID && validID(binding.EnrollmentID)
}

// observe runs under the same mutex as issuance/consumption/revocation, so
// the expiry check and deletion are one linearizable decision.
func (s *Invitations) observe() (time.Time, error) {
	if s.closed || s.now == nil {
		return time.Time{}, ErrUnavailable
	}
	now := s.now().UTC()
	if now.IsZero() || (!s.last.IsZero() && now.Before(s.last)) {
		s.closed = true
		clear(s.records)
		return time.Time{}, ErrUnavailable
	}
	s.last = now
	for digest, r := range s.records {
		if !now.Before(r.expiresAt) {
			delete(s.records, digest)
		}
	}
	return now, nil
}

func validID(value string) bool {
	if len(value) != 32 {
		return false
	}
	nonzero := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func secretDigest(secret Secret) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	if len(secret.wire) != base64.RawURLEncoding.EncodedLen(secretBytes) {
		return zero, false
	}
	var raw [secretBytes]byte
	n, err := base64.RawURLEncoding.Strict().Decode(raw[:], []byte(secret.wire))
	if err != nil || n != secretBytes {
		return zero, false
	}
	return sha256.Sum256(raw[:]), true
}
