package owner

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

var ErrApprovalRejected = errors.New("attended approval could not be completed")

// ApprovalIntent is an opaque exact operation scope. It is not a device
// identity, invitation, session, credential, or transferable proof.
type ApprovalIntent struct {
	installationID    string
	enrollmentID      string
	deviceChallengeID string
}

// NewApprovalIntent is for trusted local code that already owns these
// server-selected identifiers. No HTTP caller is defined or accepted here.
func NewApprovalIntent(installationID, enrollmentID, deviceChallengeID string) (ApprovalIntent, error) {
	if !stableID(installationID) || !stableID(enrollmentID) || !stableID(deviceChallengeID) {
		return ApprovalIntent{}, ErrInvalidEnrollment
	}
	return ApprovalIntent{installationID: installationID, enrollmentID: enrollmentID, deviceChallengeID: deviceChallengeID}, nil
}

type ApprovalRequest struct {
	ActorID      identity.ActorID
	CredentialID credential.CredentialID
	// Password is sensitive input. This package never logs or serializes the
	// request; callers must not include it in diagnostics or persistent state.
	Password                 string
	Intent                   ApprovalIntent
	ConfirmAtPrimaryComputer func(context.Context, ApprovalIntent) error
}

type ApprovalEffect func(context.Context, *sql.Tx, ApprovalIntent) error

// ApproveAtPrimaryComputer verifies a fresh password, obtains explicit
// attended confirmation through the trusted local callback, and revalidates
// credential generation and installation-owner authority in the same lease
// transaction as the synthetic effect callback. It returns no proof and does
// not consume invitations, persist a binding, write audit/outbox, or log input.
// A successful callback is not remote proof of physical presence or invitee
// identity. Call only from a trusted local primary-computer boundary.
func (enroller *Enroller) ApproveAtPrimaryComputer(ctx context.Context, vault *keycustody.Vault, request ApprovalRequest, effect ApprovalEffect) error {
	if enroller == nil || ctx == nil || vault == nil || request.ConfirmAtPrimaryComputer == nil || effect == nil || request.Password == "" || !stableID(request.installation()) || !stableID(request.Intent.enrollmentID) || !stableID(request.Intent.deviceChallengeID) {
		return ErrApprovalRejected
	}
	if ctx.Err() != nil {
		return ErrApprovalRejected
	}
	if err := request.ConfirmAtPrimaryComputer(ctx, request.Intent); err != nil || ctx.Err() != nil {
		return ErrApprovalRejected
	}
	return vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		installationID, err := lease.InstallationID()
		if err != nil || installationID != request.Intent.installationID {
			return ErrApprovalRejected
		}
		verifier, err := credential.NewLeaseVerifier(lease, enroller.credentialProfile, 1, 0)
		if err != nil {
			return ErrApprovalRejected
		}
		proof, err := verifier.VerifyPasswordProof(ctx, request.CredentialID, request.Password)
		if err != nil || proof.ActorID() != request.ActorID {
			return ErrApprovalRejected
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if !lease.OwnsTransaction(tx) || verifier.ValidateVerifiedCredentialTx(ctx, tx, proof) != nil {
				return ErrApprovalRejected
			}
			principal, _, err := identity.ResolveForInstallation(ctx, tx, proof.ActorID(), lease, nil)
			if err != nil || !principal.OwnerAuthority() {
				return ErrApprovalRejected
			}
			if err := effect(ctx, tx, request.Intent); err != nil {
				return ErrApprovalRejected
			}
			return nil
		})
	})
}

func (r ApprovalRequest) installation() string { return r.Intent.installationID }
