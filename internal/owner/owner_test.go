package owner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
)

const (
	testOwnerActorID     = identity.ActorID("00000000000000000000000000000001")
	testOwnerRoleID      = "0000000000000000000000000000000a"
	testOwnerUnlock      = "synthetic independent vault unlock phrase"
	testOwnerPassword    = "synthetic personal password for owner"
	testDifferentActorID = identity.ActorID("00000000000000000000000000000002")
)

type ownerFixture struct {
	vault      *keycustody.Vault
	directory  string
	recovery   string
	enroller   *Enroller
	credential credential.CredentialID
}

func newOwnerFixture(t *testing.T) *ownerFixture {
	t.Helper()
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "synthetic-installation")
	vault, recovery, err := keycustody.Initialize(ctx, directory, testOwnerUnlock)
	if err != nil {
		t.Fatalf("initialize encrypted synthetic installation: %v", err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	enroller, err := NewEnroller(Config{CredentialProfile: credential.CandidateOWASP9MiB})
	if err != nil {
		t.Fatalf("create synthetic owner enroller: %v", err)
	}
	fixture := &ownerFixture{vault: vault, directory: directory, recovery: recovery, enroller: enroller}
	err = vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, 'owner', 1)`, testOwnerRoleID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, string(testOwnerActorID), testOwnerRoleID)
			return err
		}); err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		fixture.credential, err = verifier.CreatePasswordCredential(ctx, testOwnerActorID, testOwnerPassword)
		return err
	})
	if err != nil {
		t.Fatalf("seed fictitious owner actor and password credential: %v", err)
	}
	return fixture
}

func (fixture *ownerFixture) request() EnrollmentRequest {
	return EnrollmentRequest{
		ActorID:                          testOwnerActorID,
		CredentialID:                     fixture.credential,
		Password:                         testOwnerPassword,
		ConfirmedLocalAttendedEnrollment: true,
	}
}

func TestAttendedOwnerEnrollmentPersistsBindingAndAuditAndRestoreFailsClosed(t *testing.T) {
	ctx := context.Background()
	fixture := newOwnerFixture(t)
	if err := fixture.enroller.Enroll(ctx, fixture.vault, fixture.request()); err != nil {
		t.Fatalf("enroll first owner with attended confirmation: %v", err)
	}
	installationID, err := fixture.vault.InstallationID()
	if err != nil {
		t.Fatalf("read installation identity: %v", err)
	}
	assertOwnerBindingAndAudit(t, fixture.vault, installationID, fixture.credential)
	if err := fixture.enroller.Enroll(ctx, fixture.vault, fixture.request()); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("duplicate owner enrollment error = %v; want ErrAlreadyEnrolled", err)
	}
	assertOwnerAuditCount(t, fixture.vault, 1)

	backupDirectory := filepath.Join(t.TempDir(), "owner-backup")
	manifest, err := fixture.vault.CreateBackup(ctx, keycustody.BackupOptions{
		DestinationDir:     backupDirectory,
		Sequence:           1,
		CreatedAt:          time.Now().UTC(),
		OwnerPassphrase:    testOwnerUnlock,
		RecoveryCredential: fixture.recovery,
	})
	if err != nil {
		t.Fatalf("create authenticated synthetic owner backup: %v", err)
	}
	if err := fixture.vault.Lock(); err != nil {
		t.Fatalf("lock source installation before reopen: %v", err)
	}
	reopened, err := keycustody.Open(fixture.directory)
	if err != nil {
		t.Fatalf("open same portable installation: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := reopened.UnlockOwner(ctx, testOwnerUnlock); err != nil {
		t.Fatalf("unlock same installation after restart: %v", err)
	}
	reopenedID, err := reopened.InstallationID()
	if err != nil || reopenedID != installationID {
		t.Fatalf("same-installation ID after reopen = %q, %v; want %q", reopenedID, err, installationID)
	}
	assertOwnerAuthority(t, reopened, installationID)

	restored, _, _, err := keycustody.RestoreBackup(ctx, keycustody.RestoreBackupOptions{
		BackupDirectory:      backupDirectory,
		BackupCredential:     fixture.recovery,
		DestinationDirectory: filepath.Join(t.TempDir(), "fresh-restore"),
		NewOwnerPassphrase:   "synthetic independent restored unlock phrase",
		Confirmation: keycustody.RestoreConfirmation{
			Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence,
		},
	})
	if err != nil {
		t.Fatalf("restore owner-bound backup to fresh installation: %v", err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	restoredID, err := restored.InstallationID()
	if err != nil || restoredID == installationID {
		t.Fatalf("fresh restored installation ID = %q, %v; want a distinct ID", restoredID, err)
	}
	if err := restored.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, _, err := identity.ResolveForInstallation(ctx, tx, testOwnerActorID, lease, nil)
			if !errors.Is(err, identity.ErrOwnerInstallationMismatch) {
				return fmt.Errorf("restored owner resolution error = %v; want installation mismatch", err)
			}
			return nil
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("reject inherited owner binding on fresh restore: %v", err)
	}
	if err := fixture.enroller.Enroll(ctx, restored, fixture.request()); !errors.Is(err, ErrInstallationMismatch) {
		t.Fatalf("replacement enrollment on mismatched restore error = %v; want ErrInstallationMismatch", err)
	}
	assertStoredOwnerInstallation(t, restored, installationID)
	assertOwnerAuditCount(t, restored, 1)
}

func TestEnrollmentRequiresConsentPasswordEnabledActorAndRole(t *testing.T) {
	ctx := context.Background()
	fixture := newOwnerFixture(t)
	request := fixture.request()
	request.ConfirmedLocalAttendedEnrollment = false
	if err := fixture.enroller.Enroll(ctx, fixture.vault, request); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("enrollment without local confirmation = %v; want ErrConfirmationRequired", err)
	}
	request = fixture.request()
	request.Password = "incorrect fictitious personal password"
	if err := fixture.enroller.Enroll(ctx, fixture.vault, request); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("incorrect owner password error = %v; want generic rejection", err)
	}
	if strings.Contains(ErrEnrollmentRejected.Error(), testOwnerPassword) {
		t.Fatal("generic enrollment failure exposed the password")
	}
	if err := fixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 0 WHERE actor_id = ?`, string(testOwnerActorID))
			return err
		})
	}); err != nil {
		t.Fatalf("disable synthetic actor: %v", err)
	}
	if err := fixture.enroller.Enroll(ctx, fixture.vault, fixture.request()); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("disabled actor enrollment error = %v; want generic rejection", err)
	}
	if err := fixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE actors SET is_enabled = 1 WHERE actor_id = ?`, string(testOwnerActorID)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE roles SET is_enabled = 0 WHERE role_id = ?`, testOwnerRoleID)
			return err
		})
	}); err != nil {
		t.Fatalf("disable synthetic owner role: %v", err)
	}
	if err := fixture.enroller.Enroll(ctx, fixture.vault, fixture.request()); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("disabled role enrollment error = %v; want generic rejection", err)
	}
	request = fixture.request()
	request.ActorID = testDifferentActorID
	if err := fixture.enroller.Enroll(ctx, fixture.vault, request); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("credential for a different selected actor error = %v; want generic rejection", err)
	}
	assertNoOwnerBinding(t, fixture.vault)
}

func TestAttendedApprovalRequiresLocalConfirmationFreshOwnerPasswordAndExactIntent(t *testing.T) {
	ctx := context.Background()
	fixture := newOwnerFixture(t)
	if err := fixture.enroller.Enroll(ctx, fixture.vault, fixture.request()); err != nil {
		t.Fatal(err)
	}
	installationID, err := fixture.vault.InstallationID()
	if err != nil {
		t.Fatal(err)
	}
	intent, err := NewApprovalIntent(installationID, "00000000000000000000000000000003", "00000000000000000000000000000004")
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	confirmedIntent := intent
	request := ApprovalRequest{ActorID: testOwnerActorID, CredentialID: fixture.credential, Password: testOwnerPassword,
		Intent: intent, ConfirmAtPrimaryComputer: func(_ context.Context, confirmed ApprovalIntent) error {
			if confirmed != confirmedIntent {
				return errors.New("local confirmation intent mismatch")
			}
			return nil
		}}
	effect := func(_ context.Context, _ *sql.Tx, got ApprovalIntent) error {
		called++
		if got != intent {
			return errors.New("intent scope changed")
		}
		return nil
	}
	noConfirm := request
	noConfirm.ConfirmAtPrimaryComputer = nil
	if err := fixture.enroller.ApproveAtPrimaryComputer(ctx, fixture.vault, noConfirm, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("missing local confirmer: %v", err)
	}
	wrongPassword := request
	wrongPassword.Password = "incorrect synthetic fresh password"
	if err := fixture.enroller.ApproveAtPrimaryComputer(ctx, fixture.vault, wrongPassword, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("wrong password: %v", err)
	}
	if called != 0 {
		t.Fatalf("effect called after denials: %d", called)
	}
	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	confirmations := 0
	cancelledRequest := request
	cancelledRequest.ConfirmAtPrimaryComputer = func(context.Context, ApprovalIntent) error {
		confirmations++
		return nil
	}
	if err := fixture.enroller.ApproveAtPrimaryComputer(cancelledCtx, fixture.vault, cancelledRequest, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("pre-cancelled approval error = %v; want ErrApprovalRejected", err)
	}
	if confirmations != 0 {
		t.Fatalf("pre-cancelled request invoked local confirmation %d times", confirmations)
	}
	callbackCancelled, stopCallback := context.WithCancel(ctx)
	cancelDuringConfirmation := request
	cancelDuringConfirmation.ConfirmAtPrimaryComputer = func(context.Context, ApprovalIntent) error {
		stopCallback()
		return nil
	}
	if err := fixture.enroller.ApproveAtPrimaryComputer(callbackCancelled, fixture.vault, cancelDuringConfirmation, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("cancelled-during-confirmation approval error = %v; want ErrApprovalRejected", err)
	}
	stopCallback()
	otherIntent, err := NewApprovalIntent(installationID, "00000000000000000000000000000005", "00000000000000000000000000000006")
	if err != nil {
		t.Fatal(err)
	}
	confirmedIntent = otherIntent
	if err := fixture.enroller.ApproveAtPrimaryComputer(ctx, fixture.vault, request, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("confirmation for a different intent error = %v; want ErrApprovalRejected", err)
	}
	confirmedIntent = intent
	if err := fixture.enroller.ApproveAtPrimaryComputer(ctx, fixture.vault, request, effect); err != nil {
		t.Fatalf("valid attended owner approval: %v", err)
	}
	if called != 1 {
		t.Fatalf("effect calls = %d; want exactly one for one invocation", called)
	}
	ordinaryActor := testDifferentActorID
	ordinaryRole := "0000000000000000000000000000000b"
	var ordinaryCredential credential.CredentialID
	if err := fixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, 'dueño', 1)`, ordinaryRole); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, ordinaryActor.String(), ordinaryRole); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, 'catalog.read')`, ordinaryRole)
			return err
		}); err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		ordinaryCredential, err = verifier.CreatePasswordCredential(ctx, ordinaryActor, "synthetic ordinary actor password")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ordinaryRequest := request
	ordinaryRequest.ActorID = ordinaryActor
	ordinaryRequest.CredentialID = ordinaryCredential
	ordinaryRequest.Password = "synthetic ordinary actor password"
	if err := fixture.enroller.ApproveAtPrimaryComputer(ctx, fixture.vault, ordinaryRequest, effect); !errors.Is(err, ErrApprovalRejected) {
		t.Fatalf("role named dueño plus ordinary grant must not approve: %v", err)
	}
	if called != 1 {
		t.Fatalf("ordinary actor reached effect; calls=%d", called)
	}
	assertOwnerAuditCount(t, fixture.vault, 1)
}

func TestEnrollmentRejectsForeignCredentialAndStaleProof(t *testing.T) {
	ctx := context.Background()
	first := newOwnerFixture(t)
	second := newOwnerFixture(t)
	foreign := first.request()
	foreign.CredentialID = second.credential
	if err := first.enroller.Enroll(ctx, first.vault, foreign); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("foreign installation credential selector error = %v; want generic rejection", err)
	}
	if err := first.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		proof, err := verifier.VerifyPasswordProof(ctx, first.credential, testOwnerPassword)
		if err != nil {
			return err
		}
		if err := lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE actor_password_credentials SET generation = generation + 1 WHERE credential_id = ?`, first.credential.String())
			return err
		}); err != nil {
			return err
		}
		if err := bindVerifiedCredential(ctx, lease, testOwnerActorID, verifier, proof); !errors.Is(err, ErrEnrollmentRejected) {
			return fmt.Errorf("stale proof enrollment error = %v; want generic rejection", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("reject exact-generation proof made stale before binding transaction: %v", err)
	}
	assertNoOwnerBinding(t, first.vault)

	if err := first.vault.WithStoreLease(ctx, func(firstLease *keycustody.StoreLease) error {
		firstVerifier, err := credential.NewLeaseVerifier(firstLease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		proof, err := firstVerifier.VerifyPasswordProof(ctx, first.credential, testOwnerPassword)
		if err != nil {
			return err
		}
		return second.vault.WithStoreLease(ctx, func(secondLease *keycustody.StoreLease) error {
			secondVerifier, err := credential.NewLeaseVerifier(secondLease, credential.CandidateOWASP9MiB, 1, 0)
			if err != nil {
				return err
			}
			if err := bindVerifiedCredential(ctx, secondLease, testOwnerActorID, secondVerifier, proof); !errors.Is(err, ErrEnrollmentRejected) {
				return fmt.Errorf("cross-installation proof error = %v; want generic rejection", err)
			}
			if err := secondLease.Transaction(ctx, func(tx *sql.Tx) error {
				_, _, err := identity.ResolveForInstallation(ctx, tx, testOwnerActorID, firstLease, nil)
				if !errors.Is(err, identity.ErrInvalidResolver) {
					return fmt.Errorf("cross-installation resolver error = %v; want invalid resolver", err)
				}
				return nil
			}); err != nil {
				return err
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("reject cross-installation verification proof: %v", err)
	}
	assertNoOwnerBinding(t, second.vault)
}

func TestEnrollmentAuditFailureRollsBackBindingAndConcurrentAttemptsBindAtMostOnce(t *testing.T) {
	ctx := context.Background()
	rollbackFixture := newOwnerFixture(t)
	if err := rollbackFixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_owner_enrollment_audit BEFORE INSERT ON audit_records WHEN NEW.action = 'installation.owner.enrolled' BEGIN SELECT RAISE(ABORT, 'synthetic audit failure'); END`)
			return err
		})
	}); err != nil {
		t.Fatalf("install synthetic audit failure trigger: %v", err)
	}
	if err := rollbackFixture.enroller.Enroll(ctx, rollbackFixture.vault, rollbackFixture.request()); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("required audit failure error = %v; want generic rejection", err)
	}
	assertNoOwnerBinding(t, rollbackFixture.vault)
	assertOwnerAuditCount(t, rollbackFixture.vault, 0)

	raceFixture := newOwnerFixture(t)
	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for index := 0; index < 2; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			results <- raceFixture.enroller.Enroll(ctx, raceFixture.vault, raceFixture.request())
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
			continue
		}
		if !errors.Is(err, ErrEnrollmentBusy) && !errors.Is(err, ErrAlreadyEnrolled) {
			t.Fatalf("racing owner enrollment error = %v; want bounded busy or duplicate rejection", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful racing enrollments = %d; want exactly one", succeeded)
	}
	assertOwnerBindingCount(t, raceFixture.vault, 1)
	assertOwnerAuditCount(t, raceFixture.vault, 1)
}

func TestConcurrentBindingTransactionsCommitAtMostOneOwnerAndAudit(t *testing.T) {
	ctx := context.Background()
	fixture := newOwnerFixture(t)
	err := fixture.vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		verifier, err := credential.NewLeaseVerifier(lease, credential.CandidateOWASP9MiB, 1, 0)
		if err != nil {
			return err
		}
		proof, err := verifier.VerifyPasswordProof(ctx, fixture.credential, testOwnerPassword)
		if err != nil {
			return err
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		var workers sync.WaitGroup
		for index := 0; index < 2; index++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				<-start
				results <- bindVerifiedCredential(ctx, lease, testOwnerActorID, verifier, proof)
			}()
		}
		close(start)
		workers.Wait()
		close(results)
		succeeded := 0
		for result := range results {
			if result == nil {
				succeeded++
				continue
			}
			if !errors.Is(result, ErrAlreadyEnrolled) {
				return fmt.Errorf("concurrent binding transaction error = %v; want duplicate rejection", result)
			}
		}
		if succeeded != 1 {
			return fmt.Errorf("concurrent successful bindings = %d; want exactly one", succeeded)
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var bindingCount, auditCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&bindingCount); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_records WHERE action = 'installation.owner.enrolled'`).Scan(&auditCount); err != nil {
				return err
			}
			if bindingCount != 1 || auditCount != 1 {
				return fmt.Errorf("binding/audit rows after concurrent insert = %d/%d; want 1/1", bindingCount, auditCount)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("race atomic owner binding transactions: %v", err)
	}
}

func assertOwnerBindingAndAudit(t *testing.T, vault *keycustody.Vault, installationID string, credentialID credential.CredentialID) {
	t.Helper()
	ctx := context.Background()
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		currentID, err := lease.InstallationID()
		if err != nil {
			return err
		}
		if currentID != installationID {
			return errors.New("Vault lease returned a different installation identity")
		}
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var storedInstallationID, actorID, method, origin, storedCredentialID, enrolledAt string
			var generation int64
			if err := tx.QueryRowContext(ctx, `SELECT installation_id, actor_id, enrollment_method, enrollment_origin, enrollment_credential_id, enrollment_credential_generation, enrolled_at FROM installation_owner_bindings WHERE binding_id = 1`).Scan(&storedInstallationID, &actorID, &method, &origin, &storedCredentialID, &generation, &enrolledAt); err != nil {
				return err
			}
			if storedInstallationID != installationID || actorID != string(testOwnerActorID) || method != "password" || origin != "attended_local_setup" || storedCredentialID != credentialID.String() || generation != 1 || enrolledAt == "" {
				return errors.New("persisted owner binding evidence differs from the verified enrollment")
			}
			principal, policy, err := identity.ResolveForInstallation(ctx, tx, testOwnerActorID, lease, []authorization.Permission{authorization.PermissionCatalogArchive})
			if err != nil || !principal.OwnerAuthority() {
				return fmt.Errorf("resolve enrolled installation owner: principal=%v error=%v", principal.OwnerAuthority(), err)
			}
			decision := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogArchive)
			if !decision.Allowed || decision.Reason != authorization.ReasonOwnerAuthority {
				return errors.New("owner binding did not authorize its reserved permission")
			}
			ordinary := authorization.Evaluate(policy, &principal, authorization.PermissionCatalogCreate)
			if ordinary.Allowed {
				return errors.New("owner binding implicitly granted an ordinary permission")
			}
			var action, auditActor, entityID, details string
			if err := tx.QueryRowContext(ctx, `SELECT action, actor_id, entity_id, details_json FROM audit_records WHERE action = 'installation.owner.enrolled'`).Scan(&action, &auditActor, &entityID, &details); err != nil {
				return err
			}
			if action != "installation.owner.enrolled" || auditActor != string(testOwnerActorID) || entityID != installationID || strings.Contains(details, testOwnerPassword) || strings.Contains(strings.ToLower(details), "verifier") {
				return errors.New("owner audit record has incorrect attribution or contains sensitive material")
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("verify atomic owner binding, authorization, and audit evidence: %v", err)
	}
}

func assertOwnerAuthority(t *testing.T, vault *keycustody.Vault, installationID string) {
	t.Helper()
	ctx := context.Background()
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			principal, _, err := identity.ResolveForInstallation(ctx, tx, testOwnerActorID, lease, nil)
			if err != nil {
				return err
			}
			currentID, err := lease.InstallationID()
			if err != nil {
				return err
			}
			if !principal.OwnerAuthority() || currentID != installationID {
				return errors.New("owner authority did not survive same-installation restart")
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("resolve owner after same-installation restart: %v", err)
	}
}

func assertStoredOwnerInstallation(t *testing.T, vault *keycustody.Vault, expected string) {
	t.Helper()
	ctx := context.Background()
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var stored string
			if err := tx.QueryRowContext(ctx, `SELECT installation_id FROM installation_owner_bindings WHERE binding_id = 1`).Scan(&stored); err != nil {
				return err
			}
			if stored != expected {
				return errors.New("restore rewrote the inherited owner binding")
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("verify inherited binding remained unchanged: %v", err)
	}
}

func assertNoOwnerBinding(t *testing.T, vault *keycustody.Vault) {
	t.Helper()
	assertOwnerBindingCount(t, vault, 0)
}

func assertOwnerBindingCount(t *testing.T, vault *keycustody.Vault, expected int) {
	t.Helper()
	ctx := context.Background()
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&count); err != nil {
				return err
			}
			if count != expected {
				return fmt.Errorf("owner binding rows = %d, want %d", count, expected)
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("verify owner binding row count: %v", err)
	}
}

func assertOwnerAuditCount(t *testing.T, vault *keycustody.Vault, expected int) {
	t.Helper()
	ctx := context.Background()
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_records WHERE action = 'installation.owner.enrolled'`).Scan(&count); err != nil {
				return err
			}
			if count != expected {
				return fmt.Errorf("owner enrollment audit rows = %d, want %d", count, expected)
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("verify owner audit count: %v", err)
	}
}
