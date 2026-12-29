// Package owner contains the attended, installation-bound first-owner
// enrollment boundary. It has no HTTP, application, or login caller.
package owner

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

var (
	ErrInvalidConfiguration = errors.New("owner enrollment configuration is invalid")
	ErrInvalidEnrollment    = errors.New("owner enrollment request is invalid")
	ErrConfirmationRequired = errors.New("attended local owner confirmation is required")
	ErrEnrollmentRejected   = errors.New("owner enrollment could not be completed")
	ErrEnrollmentBusy       = errors.New("owner enrollment capacity is full")
	ErrAlreadyEnrolled      = errors.New("installation already has an owner binding")
	ErrInstallationMismatch = errors.New("stored owner binding belongs to a different installation")
	processEnrollmentKDF    = make(chan struct{}, 1)
)

type Config struct {
	CredentialProfile credential.ProfileID
}

type EnrollmentRequest struct {
	ActorID                          identity.ActorID
	CredentialID                     credential.CredentialID
	Password                         string
	ConfirmedLocalAttendedEnrollment bool
}

type Enroller struct {
	credentialProfile credential.ProfileID
}

type enrollmentAudit struct {
	InstallationID       string                  `json:"installationId"`
	EnrollmentOrigin     string                  `json:"origin"`
	EnrollmentMethod     string                  `json:"method"`
	CredentialID         credential.CredentialID `json:"credentialId"`
	CredentialGeneration int64                   `json:"credentialGeneration"`
}

// NewEnroller requires an explicit synthetic candidate profile; it does not
// choose production KDF parameters or create any identity or credential.
func NewEnroller(config Config) (*Enroller, error) {
	if config.CredentialProfile != credential.CandidateOWASP19MiB && config.CredentialProfile != credential.CandidateOWASP9MiB {
		return nil, ErrInvalidConfiguration
	}
	return &Enroller{credentialProfile: config.CredentialProfile}, nil
}

// Enroll binds an existing actor only after explicit local confirmation and a
// password proof generated from this unlocked Vault's own Store. The current
// caller is the attended synthetic CLI setup boundary; request fields are not
// public login claims, and no HTTP or remote-session attribution is accepted.
func (enroller *Enroller) Enroll(ctx context.Context, vault *keycustody.Vault, request EnrollmentRequest) error {
	if enroller == nil || (enroller.credentialProfile != credential.CandidateOWASP19MiB && enroller.credentialProfile != credential.CandidateOWASP9MiB) {
		return ErrInvalidConfiguration
	}
	if ctx == nil {
		return ErrInvalidEnrollment
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !request.ConfirmedLocalAttendedEnrollment {
		return ErrConfirmationRequired
	}
	if _, err := identity.ParseActorID(request.ActorID.String()); err != nil {
		return ErrEnrollmentRejected
	}
	select {
	case processEnrollmentKDF <- struct{}{}:
	default:
		return ErrEnrollmentBusy
	}
	defer func() { <-processEnrollmentKDF }()
	if vault == nil {
		return keycustody.ErrLocked
	}
	err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return enroller.enrollWithLease(ctx, lease, request)
	})
	if errors.Is(err, keycustody.ErrStoreLeaseBusy) {
		return ErrEnrollmentBusy
	}
	return err
}

func (enroller *Enroller) enrollWithLease(ctx context.Context, lease *keycustody.StoreLease, request EnrollmentRequest) error {
	verifier, err := credential.NewLeaseVerifier(lease, enroller.credentialProfile, 1, 0)
	if err != nil {
		return ErrEnrollmentRejected
	}
	proof, err := verifier.VerifyPasswordProof(ctx, request.CredentialID, request.Password)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, credential.ErrVerificationBusy) {
			return ErrEnrollmentBusy
		}
		return ErrEnrollmentRejected
	}
	if proof.ActorID() != request.ActorID {
		return ErrEnrollmentRejected
	}
	return bindVerifiedCredential(ctx, lease, request.ActorID, verifier, proof)
}

func bindVerifiedCredential(ctx context.Context, lease *keycustody.StoreLease, actorID identity.ActorID, verifier *credential.Verifier, proof credential.VerifiedCredential) error {
	if ctx == nil || lease == nil || verifier == nil || proof.ActorID() != actorID {
		return ErrEnrollmentRejected
	}
	installationID, err := lease.InstallationID()
	if err != nil || !stableID(installationID) {
		return ErrEnrollmentRejected
	}
	err = lease.Transaction(ctx, func(tx *sql.Tx) error {
		if !lease.OwnsTransaction(tx) {
			return ErrEnrollmentRejected
		}
		if err := verifier.ValidateVerifiedCredentialTx(ctx, tx, proof); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrEnrollmentRejected
		}
		if err := ensureUnbound(ctx, tx, installationID); err != nil {
			return err
		}
		if _, _, err := identity.ResolveForInstallation(ctx, tx, actorID, lease, nil); err != nil {
			return ErrEnrollmentRejected
		}
		credentialID := proof.CredentialID()
		generation := proof.Generation()
		enrolledAt := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, `INSERT INTO installation_owner_bindings (binding_id, installation_id, actor_id, enrollment_method, enrollment_origin, enrollment_credential_id, enrollment_credential_generation, enrolled_at) VALUES (1, ?, ?, 'password', 'attended_local_setup', ?, ?, ?)`, installationID, actorID.String(), credentialID.String(), generation, enrolledAt); err != nil {
			return ErrEnrollmentRejected
		}
		auditID, err := newAuditID()
		if err != nil {
			return ErrEnrollmentRejected
		}
		details, err := json.Marshal(enrollmentAudit{
			InstallationID:       installationID,
			EnrollmentOrigin:     "attended_local_setup",
			EnrollmentMethod:     "password",
			CredentialID:         credentialID,
			CredentialGeneration: generation,
		})
		if err != nil {
			return ErrEnrollmentRejected
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, 'installation.owner.enrolled', 'installation_owner_binding', ?, ?, ?)`, auditID, actorID.String(), installationID, enrolledAt, string(details)); err != nil {
			return ErrEnrollmentRejected
		}
		principal, _, err := identity.ResolveForInstallation(ctx, tx, actorID, lease, nil)
		if err != nil || !principal.OwnerAuthority() {
			return ErrEnrollmentRejected
		}
		return nil
	})
	if err == nil || errors.Is(err, ErrAlreadyEnrolled) || errors.Is(err, ErrInstallationMismatch) || errors.Is(err, identity.ErrOwnerBindingInvalid) || errors.Is(err, ErrEnrollmentRejected) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrEnrollmentRejected
}

func ensureUnbound(ctx context.Context, tx *sql.Tx, installationID string) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&count); err != nil {
		return ErrEnrollmentRejected
	}
	if count == 0 {
		return nil
	}
	if count != 1 {
		return identity.ErrOwnerBindingInvalid
	}
	var boundInstallationID, actorID, method, origin, credentialID, enrolledAt string
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT installation_id, actor_id, enrollment_method, enrollment_origin, enrollment_credential_id, enrollment_credential_generation, enrolled_at FROM installation_owner_bindings WHERE binding_id = 1`).Scan(
		&boundInstallationID, &actorID, &method, &origin, &credentialID, &generation, &enrolledAt,
	)
	if err != nil || !stableID(boundInstallationID) || !stableID(actorID) || !stableID(credentialID) ||
		method != "password" || origin != "attended_local_setup" || generation < 1 || !validTimestamp(enrolledAt) {
		return identity.ErrOwnerBindingInvalid
	}
	var evidenceExists int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM actor_password_credentials WHERE credential_id = ? AND actor_id = ? AND method = 'password' AND generation >= ?)`, credentialID, actorID, generation).Scan(&evidenceExists); err != nil || evidenceExists != 1 {
		return identity.ErrOwnerBindingInvalid
	}
	if boundInstallationID != installationID {
		return ErrInstallationMismatch
	}
	return ErrAlreadyEnrolled
}

func newAuditID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func stableID(value string) bool {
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
	parsed, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !parsed.IsZero()
}
