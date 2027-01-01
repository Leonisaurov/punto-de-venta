package authorization

import (
	"errors"
	"strings"
)

var (
	ErrInvalidPrincipal  = errors.New("authorization principal is invalid")
	ErrInvalidPolicy     = errors.New("authorization policy is invalid")
	ErrUnknownPermission = errors.New("authorization permission is unknown")
)

type UserID string
type RoleID string
type DeviceID string
type Permission string

const (
	PermissionCatalogRead             Permission = "catalog.read"
	PermissionCatalogCreate           Permission = "catalog.create"
	PermissionCatalogEdit             Permission = "catalog.edit"
	PermissionCatalogPriceModify      Permission = "catalog.price.modify"
	PermissionCatalogArchive          Permission = "catalog.archive"
	PermissionOrdersRead              Permission = "orders.read"
	PermissionOrdersDraftEdit         Permission = "orders.draft.edit"
	PermissionOrdersConfirm           Permission = "orders.confirm"
	PermissionOrdersTableManage       Permission = "orders.table.manage"
	PermissionOrdersTableAssign       Permission = "orders.table.assign"
	PermissionOrdersConfirmedLineMove Permission = "orders.confirmed_line.move"
	PermissionOrdersPreparationWork   Permission = "orders.preparation.work"
	PermissionOrdersPreparationRead   Permission = "orders.preparation.read"
	PermissionInventoryManage         Permission = "inventory.manage"
)

type ActorState uint8

const (
	ActorActive ActorState = iota + 1
	ActorDisabled
)

type Override uint8

const (
	OverrideInherit Override = iota
	OverrideAllow
	OverrideDeny
)

type PrincipalInput struct {
	UserID    UserID
	RoleID    RoleID
	DeviceID  DeviceID
	State     ActorState
	Overrides map[Permission]Override
	// OwnerAuthority is a trusted server-side assertion, never a client claim.
	OwnerAuthority bool
}

// Principal is an immutable server-side identity and assigned-permission
// snapshot. NewPrincipal trusts its caller to supply server-resolved claims;
// client input, role labels, and device preferences are never proof of those
// claims. OwnerAuthority must be set only by a trusted owner-identity resolver.
type Principal struct {
	userID         UserID
	roleID         RoleID
	deviceID       DeviceID
	state          ActorState
	ownerAuthority bool
	overrides      map[Permission]Override
	valid          bool
}

func NewPrincipal(input PrincipalInput) (Principal, error) {
	if !validIdentifier(string(input.UserID)) || !validIdentifier(string(input.RoleID)) ||
		(input.DeviceID != "" && !validIdentifier(string(input.DeviceID))) ||
		(input.State != ActorActive && input.State != ActorDisabled) {
		return Principal{}, ErrInvalidPrincipal
	}
	overrides := make(map[Permission]Override, len(input.Overrides))
	for permission, override := range input.Overrides {
		if !knownPermission(permission) || override > OverrideDeny {
			return Principal{}, ErrInvalidPrincipal
		}
		if override != OverrideInherit {
			overrides[permission] = override
		}
	}
	return Principal{
		userID:         input.UserID,
		roleID:         input.RoleID,
		deviceID:       input.DeviceID,
		state:          input.State,
		ownerAuthority: input.OwnerAuthority,
		overrides:      overrides,
		valid:          true,
	}, nil
}

func (principal Principal) UserID() UserID {
	return principal.userID
}

func (principal Principal) RoleID() RoleID {
	return principal.roleID
}

func (principal Principal) DeviceID() DeviceID {
	return principal.deviceID
}

// OwnerAuthority reports a trusted installation-owner assertion supplied by
// the server-side identity resolver. It is not derived from role or grants.
func (principal Principal) OwnerAuthority() bool {
	return principal.valid && principal.ownerAuthority
}

type PolicyInput struct {
	RoleGrants    map[RoleID][]Permission
	OwnerReserved []Permission
}

// Policy is an immutable in-memory permission policy. Role definitions remain
// configurable; this package does not prescribe restaurant roles or defaults.
type Policy struct {
	roleGrants    map[RoleID]map[Permission]struct{}
	ownerReserved map[Permission]struct{}
	valid         bool
}

func NewPolicy(input PolicyInput) (Policy, error) {
	policy := Policy{
		roleGrants:    make(map[RoleID]map[Permission]struct{}, len(input.RoleGrants)),
		ownerReserved: make(map[Permission]struct{}, len(input.OwnerReserved)),
		valid:         true,
	}
	for role, permissions := range input.RoleGrants {
		if !validIdentifier(string(role)) {
			return Policy{}, ErrInvalidPolicy
		}
		grants := make(map[Permission]struct{}, len(permissions))
		for _, permission := range permissions {
			if !knownPermission(permission) {
				return Policy{}, ErrUnknownPermission
			}
			grants[permission] = struct{}{}
		}
		policy.roleGrants[role] = grants
	}
	for _, permission := range input.OwnerReserved {
		if !knownPermission(permission) {
			return Policy{}, ErrUnknownPermission
		}
		policy.ownerReserved[permission] = struct{}{}
	}
	return policy, nil
}

type DecisionReason string

const (
	ReasonOwnerAuthority    DecisionReason = "allowed_owner_authority"
	ReasonRoleGrant         DecisionReason = "allowed_role_grant"
	ReasonUserAllow         DecisionReason = "allowed_user_override"
	ReasonMissingPrincipal  DecisionReason = "denied_missing_principal"
	ReasonInvalidPrincipal  DecisionReason = "denied_invalid_principal"
	ReasonDisabledPrincipal DecisionReason = "denied_disabled_principal"
	ReasonInvalidPolicy     DecisionReason = "denied_invalid_policy"
	ReasonUnknownPermission DecisionReason = "denied_unknown_permission"
	ReasonUserDeny          DecisionReason = "denied_user_override"
	ReasonOwnerReserved     DecisionReason = "denied_owner_reserved"
	ReasonDefaultDeny       DecisionReason = "denied_no_grant"
)

// Decision is an authorization explanation and carries no credentials or
// mutable policy data. Callers remain responsible for identity-aware logging.
type Decision struct {
	Permission Permission
	Allowed    bool
	Reason     DecisionReason
	UserID     UserID
	RoleID     RoleID
}

func Evaluate(policy Policy, principal *Principal, permission Permission) Decision {
	decision := Decision{Permission: permission}
	if principal == nil {
		decision.Reason = ReasonMissingPrincipal
		return decision
	}
	if !principal.valid || !validIdentifier(string(principal.userID)) || !validIdentifier(string(principal.roleID)) ||
		(principal.deviceID != "" && !validIdentifier(string(principal.deviceID))) ||
		(principal.state != ActorActive && principal.state != ActorDisabled) {
		decision.Reason = ReasonInvalidPrincipal
		return decision
	}
	decision.UserID = principal.userID
	decision.RoleID = principal.roleID
	if principal.state != ActorActive {
		decision.Reason = ReasonDisabledPrincipal
		return decision
	}
	if !policy.valid {
		decision.Reason = ReasonInvalidPolicy
		return decision
	}
	if !knownPermission(permission) {
		decision.Reason = ReasonUnknownPermission
		return decision
	}

	override := principal.overrides[permission]
	if override == OverrideDeny {
		decision.Reason = ReasonUserDeny
		return decision
	}
	if _, reserved := policy.ownerReserved[permission]; reserved {
		if principal.ownerAuthority {
			decision.Allowed = true
			decision.Reason = ReasonOwnerAuthority
			return decision
		}
		decision.Reason = ReasonOwnerReserved
		return decision
	}
	if override == OverrideAllow {
		decision.Allowed = true
		decision.Reason = ReasonUserAllow
		return decision
	}
	if _, granted := policy.roleGrants[principal.roleID][permission]; granted {
		decision.Allowed = true
		decision.Reason = ReasonRoleGrant
		return decision
	}
	decision.Reason = ReasonDefaultDeny
	return decision
}

func knownPermission(permission Permission) bool {
	switch permission {
	case PermissionCatalogRead, PermissionCatalogCreate, PermissionCatalogEdit,
		PermissionCatalogPriceModify, PermissionCatalogArchive, PermissionOrdersRead, PermissionOrdersDraftEdit,
		PermissionOrdersConfirm, PermissionOrdersTableManage, PermissionOrdersTableAssign, PermissionOrdersConfirmedLineMove,
		PermissionOrdersPreparationWork, PermissionOrdersPreparationRead, PermissionInventoryManage:
		return true
	default:
		return false
	}
}

func validIdentifier(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsRune(value, '\x00')
}
