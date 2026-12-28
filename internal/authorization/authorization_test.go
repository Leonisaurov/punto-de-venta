package authorization

import (
	"errors"
	"reflect"
	"runtime"
	"testing"
)

func TestReportsActualProcessArchitecture(t *testing.T) {
	t.Logf("TEST_PROCESS GOOS=%s GOARCH=%s", runtime.GOOS, runtime.GOARCH)
}

func TestEvaluateFailsClosedForMissingInvalidAndDisabledPrincipals(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{})
	tests := []struct {
		name      string
		principal *Principal
		want      DecisionReason
	}{
		{name: "missing", want: ReasonMissingPrincipal},
		{name: "zero value", principal: &Principal{}, want: ReasonInvalidPrincipal},
		{name: "disabled", principal: mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "cashier", State: ActorDisabled}), want: ReasonDisabledPrincipal},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			decision := Evaluate(policy, test.principal, PermissionCatalogRead)
			if decision.Allowed || decision.Reason != test.want {
				t.Fatalf("Evaluate() = %+v, want denied with reason %q", decision, test.want)
			}
		})
	}
}

func TestNewPrincipalRejectsInvalidIdentityRoleStateAndOverrides(t *testing.T) {
	tests := []PrincipalInput{
		{RoleID: "cashier", State: ActorActive},
		{UserID: "user-1", State: ActorActive},
		{UserID: " ", RoleID: "cashier", State: ActorActive},
		{UserID: "user-1", RoleID: " cashier", State: ActorActive},
		{UserID: "user-1", RoleID: "cashier", DeviceID: "bad\x00device", State: ActorActive},
		{UserID: "user-1", RoleID: "cashier", State: ActorState(255)},
		{UserID: "user-1", RoleID: "cashier", State: ActorActive, Overrides: map[Permission]Override{Permission("future.permission"): OverrideAllow}},
		{UserID: "user-1", RoleID: "cashier", State: ActorActive, Overrides: map[Permission]Override{PermissionCatalogRead: Override(255)}},
	}
	for index, input := range tests {
		if _, err := NewPrincipal(input); !errors.Is(err, ErrInvalidPrincipal) {
			t.Errorf("NewPrincipal case %d error = %v; want ErrInvalidPrincipal", index, err)
		}
	}
}

func TestUnknownPermissionsAndInvalidPoliciesFailClosed(t *testing.T) {
	principal := mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "cashier", State: ActorActive})
	policy := mustPolicy(t, PolicyInput{})
	unknown := Permission("inventory.adjust")
	decision := Evaluate(policy, principal, unknown)
	if decision.Allowed || decision.Reason != ReasonUnknownPermission {
		t.Fatalf("unknown permission decision = %+v; want fail-closed unknown-permission denial", decision)
	}
	if decision := Evaluate(Policy{}, principal, PermissionCatalogRead); decision.Allowed || decision.Reason != ReasonInvalidPolicy {
		t.Fatalf("zero policy decision = %+v; want invalid-policy denial", decision)
	}
	if _, err := NewPolicy(PolicyInput{RoleGrants: map[RoleID][]Permission{"cashier": {unknown}}}); !errors.Is(err, ErrUnknownPermission) {
		t.Fatalf("unknown role grant error = %v; want ErrUnknownPermission", err)
	}
}

func TestRoleGrantsAreExplicitAndDefaultIsDenied(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{RoleGrants: map[RoleID][]Permission{
		"cashier": {PermissionCatalogRead},
	}})
	principal := mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "cashier", State: ActorActive})

	granted := Evaluate(policy, principal, PermissionCatalogRead)
	if !granted.Allowed || granted.Reason != ReasonRoleGrant {
		t.Fatalf("role-granted decision = %+v, want role grant", granted)
	}
	denied := Evaluate(policy, principal, PermissionCatalogCreate)
	if denied.Allowed || denied.Reason != ReasonDefaultDeny {
		t.Fatalf("ungranted decision = %+v, want default denial", denied)
	}
	unknownRole := mustPrincipal(t, PrincipalInput{UserID: "user-2", RoleID: "unconfigured-role", State: ActorActive})
	if decision := Evaluate(policy, unknownRole, PermissionCatalogRead); decision.Allowed || decision.Reason != ReasonDefaultDeny {
		t.Fatalf("unconfigured role decision = %+v, want default denial", decision)
	}
}

func TestIndividualOverridesUseDeterministicPrecedence(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{
		RoleGrants: map[RoleID][]Permission{
			"cashier": {PermissionCatalogRead, PermissionCatalogEdit},
		},
		OwnerReserved: []Permission{PermissionCatalogArchive},
	})
	tests := []struct {
		name       string
		permission Permission
		override   Override
		owner      bool
		allowed    bool
		reason     DecisionReason
	}{
		{name: "inherit role grant", permission: PermissionCatalogRead, override: OverrideInherit, allowed: true, reason: ReasonRoleGrant},
		{name: "explicit allow overrides role grant", permission: PermissionCatalogRead, override: OverrideAllow, allowed: true, reason: ReasonUserAllow},
		{name: "explicit allow grants unassigned permission", permission: PermissionCatalogCreate, override: OverrideAllow, allowed: true, reason: ReasonUserAllow},
		{name: "explicit deny overrides role", permission: PermissionCatalogEdit, override: OverrideDeny, allowed: false, reason: ReasonUserDeny},
		{name: "explicit deny overrides owner authority", permission: PermissionCatalogArchive, override: OverrideDeny, owner: true, allowed: false, reason: ReasonUserDeny},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			principal := mustPrincipal(t, PrincipalInput{
				UserID:         "user-1",
				RoleID:         "cashier",
				State:          ActorActive,
				OwnerAuthority: test.owner,
				Overrides:      map[Permission]Override{test.permission: test.override},
			})
			decision := Evaluate(policy, principal, test.permission)
			if decision.Allowed != test.allowed || decision.Reason != test.reason {
				t.Fatalf("decision = %+v, want allowed=%t reason=%q", decision, test.allowed, test.reason)
			}
		})
	}
}

func TestOwnerReservedPermissionCannotBeEscalatedByRoleOrUserGrant(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{
		RoleGrants:    map[RoleID][]Permission{"owner": {PermissionCatalogArchive}, "administrator": {PermissionCatalogArchive}},
		OwnerReserved: []Permission{PermissionCatalogArchive},
	})
	for _, test := range []struct {
		name           string
		role           RoleID
		ownerAuthority bool
		override       Override
		allowed        bool
		reason         DecisionReason
	}{
		{name: "owner label and role grant are insufficient", role: "owner", override: OverrideAllow, reason: ReasonOwnerReserved},
		{name: "administrator is not owner", role: "administrator", override: OverrideAllow, reason: ReasonOwnerReserved},
		{name: "separately verified owner authority", role: "custom-role", ownerAuthority: true, allowed: true, reason: ReasonOwnerAuthority},
		{name: "owner explicit denial remains effective", role: "custom-role", ownerAuthority: true, override: OverrideDeny, reason: ReasonUserDeny},
	} {
		t.Run(test.name, func(t *testing.T) {
			principal := mustPrincipal(t, PrincipalInput{
				UserID:         "user-1",
				RoleID:         test.role,
				State:          ActorActive,
				OwnerAuthority: test.ownerAuthority,
				Overrides:      map[Permission]Override{PermissionCatalogArchive: test.override},
			})
			decision := Evaluate(policy, principal, PermissionCatalogArchive)
			if decision.Allowed != test.allowed || decision.Reason != test.reason {
				t.Fatalf("decision = %+v, want allowed=%t reason=%q", decision, test.allowed, test.reason)
			}
		})
	}
}

func TestCatalogPermissionIdentifiersAreStableAndDistinct(t *testing.T) {
	permissions := []Permission{
		PermissionCatalogRead,
		PermissionCatalogCreate,
		PermissionCatalogEdit,
		PermissionCatalogPriceModify,
		PermissionCatalogArchive,
	}
	seen := make(map[Permission]struct{}, len(permissions))
	for _, permission := range permissions {
		if !knownPermission(permission) {
			t.Errorf("catalog permission %q is not registered", permission)
		}
		if _, exists := seen[permission]; exists {
			t.Errorf("catalog permission identifier %q is duplicated", permission)
		}
		seen[permission] = struct{}{}
	}
}

func TestDecisionExplainsIdentityRoleAndGrantSource(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{RoleGrants: map[RoleID][]Permission{"waiter": {PermissionCatalogRead}}})
	principal := mustPrincipal(t, PrincipalInput{UserID: "user-42", RoleID: "waiter", DeviceID: "device-7", State: ActorActive})
	decision := Evaluate(policy, principal, PermissionCatalogRead)
	if !decision.Allowed || decision.Reason != ReasonRoleGrant || decision.UserID != "user-42" || decision.RoleID != "waiter" {
		t.Fatalf("authorization explanation = %+v", decision)
	}
}

func TestDeviceIdentityDoesNotChangePermissionEvaluation(t *testing.T) {
	policy := mustPolicy(t, PolicyInput{RoleGrants: map[RoleID][]Permission{"waiter": {PermissionCatalogRead}}})
	first := mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "waiter", DeviceID: "tablet-a", State: ActorActive})
	second := mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "waiter", DeviceID: "tablet-b", State: ActorActive})
	firstDecision := Evaluate(policy, first, PermissionCatalogRead)
	secondDecision := Evaluate(policy, second, PermissionCatalogRead)
	if !reflect.DeepEqual(firstDecision, secondDecision) {
		t.Fatalf("device identity changed authorization: first=%+v second=%+v", firstDecision, secondDecision)
	}
}

func TestPrincipalAndPolicyCopyCallerOwnedMaps(t *testing.T) {
	overrides := map[Permission]Override{PermissionCatalogRead: OverrideDeny}
	principal := mustPrincipal(t, PrincipalInput{UserID: "user-1", RoleID: "cashier", State: ActorActive, Overrides: overrides})
	overrides[PermissionCatalogRead] = OverrideAllow
	grants := map[RoleID][]Permission{"cashier": {PermissionCatalogRead}}
	policy := mustPolicy(t, PolicyInput{RoleGrants: grants})
	grants["cashier"][0] = PermissionCatalogCreate
	decision := Evaluate(policy, principal, PermissionCatalogRead)
	if decision.Allowed || decision.Reason != ReasonUserDeny {
		t.Fatalf("caller mutation changed evaluated authorization: %+v", decision)
	}
	decision = Evaluate(policy, principal, PermissionCatalogCreate)
	if decision.Allowed || decision.Reason != ReasonDefaultDeny {
		t.Fatalf("caller mutation changed copied role grants: %+v", decision)
	}
}

func mustPrincipal(t *testing.T, input PrincipalInput) *Principal {
	t.Helper()
	principal, err := NewPrincipal(input)
	if err != nil {
		t.Fatalf("NewPrincipal() error = %v", err)
	}
	return &principal
}

func mustPolicy(t *testing.T, input PolicyInput) Policy {
	t.Helper()
	policy, err := NewPolicy(input)
	if err != nil {
		t.Fatalf("NewPolicy() error = %v", err)
	}
	return policy
}
