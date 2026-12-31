package authentication

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"sort"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
)

var (
	ErrInvalidManagementID = errors.New("session management selector is invalid")
	ErrCurrentSession      = errors.New("use logout for the current session")
)

// OwnSession is deliberately not an authentication credential. No bearer,
// digest, CSRF token, credential identifier, IP or device fingerprint leaves
// the session manager. Device enrollment is a separate product phase.
type OwnSession struct {
	ID           string    `json:"id"`
	Current      bool      `json:"current"`
	CreatedAt    time.Time `json:"created_at"`
	LastActivity time.Time `json:"last_activity"`
}

func validManagementID(value string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(raw) == 16 && base64.RawURLEncoding.EncodeToString(raw) == value
}

// ListOwnSessions is passive: polling does not renew inactivity. The caller
// must present the session cookie AND its synchronizer token, preventing a
// stale page from listing a newly switched identity's sessions.
func (service *Service) ListOwnSessions(ctx context.Context, tx *sql.Tx, token SessionToken, csrf string) ([]OwnSession, error) {
	return service.manageOwnSessions(ctx, tx, token, csrf, "")
}

// RevokeOtherOwnSession removes at most one session belonging to the currently
// authenticated actor in this installation. Unknown, expired, already revoked
// and foreign selectors have the same successful no-op result.
func (service *Service) RevokeOtherOwnSession(ctx context.Context, tx *sql.Tx, token SessionToken, csrf, target string) error {
	if !validManagementID(target) {
		return ErrInvalidManagementID
	}
	_, err := service.manageOwnSessions(ctx, tx, token, csrf, target)
	return err
}

func (service *Service) manageOwnSessions(ctx context.Context, tx *sql.Tx, token SessionToken, csrf, target string) ([]OwnSession, error) {
	if service == nil || service.verifier == nil || tx == nil {
		return nil, ErrSessionInvalid
	}
	if ctx == nil {
		return nil, credential.ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	digest, ok := tokenDigest(token)
	if !ok {
		return nil, ErrSessionInvalid
	}
	// tx is already owned by the caller; these bounded credential lookups never
	// acquire another transaction. Keep the volatile state stable while checking
	// the caller, filtering live bindings, and deleting the selected session.
	service.mu.Lock()
	defer service.mu.Unlock()
	now := service.config.Now().UTC()
	if service.closed || service.observeTimeLocked(now) != nil {
		return nil, ErrSessionInvalid
	}
	service.removeExpiredLocked(now)
	current, exists := service.sessions[digest]
	if !exists {
		return nil, ErrSessionInvalid
	}
	if csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(current.csrfToken)) != 1 {
		return nil, ErrCSRFInvalid
	}
	if err := service.verifier.ValidateSessionBindingTx(ctx, tx, current.actorID, current.credentialID, current.generation); err != nil {
		if errors.Is(err, credential.ErrAuthenticationFailed) {
			delete(service.sessions, digest)
			return nil, ErrSessionInvalid
		}
		return nil, ErrSessionUnavailable
	}
	if target != "" && target == current.managementID {
		return nil, ErrCurrentSession
	}
	// At most MaxSessionsPerActor credential lookups, never enumerate others.
	eligible := make(map[[32]byte]sessionRecord)
	for key, record := range service.sessions {
		if record.actorID != current.actorID || record.installation != current.installation ||
			(target != "" && record.managementID != target) {
			continue
		}
		if key != digest {
			if err := service.verifier.ValidateSessionBindingTx(ctx, tx, record.actorID, record.credentialID, record.generation); err != nil {
				if errors.Is(err, credential.ErrAuthenticationFailed) {
					delete(service.sessions, key)
					continue
				}
				return nil, ErrSessionUnavailable
			}
		}
		eligible[key] = record
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now = service.config.Now().UTC()
	if service.observeTimeLocked(now) != nil || sessionExpired(current, now) {
		delete(service.sessions, digest)
		return nil, ErrSessionInvalid
	}
	views := make([]OwnSession, 0, len(eligible))
	for key, record := range eligible {
		if sessionExpired(record, now) || target != "" {
			delete(service.sessions, key)
			continue
		}
		views = append(views, OwnSession{
			ID: record.managementID, Current: key == digest,
			CreatedAt: record.createdAt, LastActivity: record.lastActivity,
		})
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Current != views[j].Current {
			return views[i].Current
		}
		if !views[i].CreatedAt.Equal(views[j].CreatedAt) {
			return views[i].CreatedAt.After(views[j].CreatedAt)
		}
		return views[i].ID < views[j].ID
	})
	return views, nil
}
