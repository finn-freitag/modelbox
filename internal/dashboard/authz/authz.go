// Package authz is the central, pure authorization logic of the dashboard:
// roles, permissions, API key scopes and model access. Handlers never compare
// roles themselves; they ask this package. Everything here is table-driven and
// unit tested.
package authz

import (
	"slices"
	"sort"
)

// Role of a user. Ordered: user < installer < admin.
type Role string

// Roles.
const (
	RoleUser      Role = "user"
	RoleInstaller Role = "installer"
	RoleAdmin     Role = "admin"
)

var roleRank = map[Role]int{RoleUser: 1, RoleInstaller: 2, RoleAdmin: 3}

// Roles lists all roles in ascending order.
var Roles = []Role{RoleUser, RoleInstaller, RoleAdmin}

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return roleRank[r] > 0 }

// AtLeast reports whether r ranks at least o (unknown roles rank below all).
func (r Role) AtLeast(o Role) bool { return roleRank[r] > 0 && roleRank[r] >= roleRank[o] }

// Permission is a coarse capability of a role.
type Permission string

// Permissions (also exposed to the UI via /api/v1/auth/me).
const (
	PermModelsUse            Permission = "models.use"
	PermAPIKeysManageOwn     Permission = "api_keys.manage_own"
	PermUsageReadOwn         Permission = "usage.read_own"
	PermCatalogRead          Permission = "catalog.read"
	PermDeploymentsCreate    Permission = "deployments.create"
	PermDeploymentsManageOwn Permission = "deployments.manage_own"
	PermDeploymentsManageAll Permission = "deployments.manage_all"
	PermCustomModelsCreate   Permission = "custom_models.create"
	PermNodesRead            Permission = "nodes.read"
	PermNodesManage          Permission = "nodes.manage"
	PermUsersManage          Permission = "users.manage"
	PermAPIKeysManageAll     Permission = "api_keys.manage_all"
	PermSettingsManage       Permission = "settings.manage"
	PermAuditRead            Permission = "audit.read"
	PermUsageReadAll         Permission = "usage.read_all"
	PermCatalogReload        Permission = "catalog.reload"
)

// minRole maps each permission to the lowest role holding it.
var minRole = map[Permission]Role{
	PermModelsUse:            RoleUser,
	PermAPIKeysManageOwn:     RoleUser,
	PermUsageReadOwn:         RoleUser,
	PermCatalogRead:          RoleInstaller,
	PermDeploymentsCreate:    RoleInstaller,
	PermDeploymentsManageOwn: RoleInstaller,
	PermCustomModelsCreate:   RoleInstaller,
	PermNodesRead:            RoleInstaller,
	PermDeploymentsManageAll: RoleAdmin,
	PermNodesManage:          RoleAdmin,
	PermUsersManage:          RoleAdmin,
	PermAPIKeysManageAll:     RoleAdmin,
	PermSettingsManage:       RoleAdmin,
	PermAuditRead:            RoleAdmin,
	PermUsageReadAll:         RoleAdmin,
	PermCatalogReload:        RoleAdmin,
}

// RoleHas reports whether role r holds permission p.
func RoleHas(r Role, p Permission) bool {
	min, ok := minRole[p]
	return ok && r.AtLeast(min)
}

// PermissionsOf lists the permissions of r, sorted.
func PermissionsOf(r Role) []Permission {
	var out []Permission
	for p := range minRole {
		if RoleHas(r, p) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Scope of an API key.
type Scope string

// Scopes.
const (
	ScopeInference Scope = "inference" // /v1 and /api/v1/models
	ScopeMCP       Scope = "mcp"       // /mcp
	ScopeManage    Scope = "manage"    // management API
)

// AllScopes lists the valid scopes.
var AllScopes = []Scope{ScopeInference, ScopeMCP, ScopeManage}

// ValidScope reports whether s is known.
func ValidScope(s string) bool { return slices.Contains(AllScopes, Scope(s)) }

// CanGrantScope reports whether a user with role r may create a key with s.
func CanGrantScope(r Role, s Scope) bool {
	switch s {
	case ScopeInference, ScopeMCP:
		return r.AtLeast(RoleUser)
	case ScopeManage:
		return r.AtLeast(RoleInstaller)
	}
	return false
}

// Surface is an API surface with its own authentication rules.
type Surface int

// Surfaces.
const (
	SurfaceManagement Surface = iota // /api/v1 (except models)
	SurfaceInference                 // /v1, /api/v1/models
	SurfaceMCP                       // /mcp
)

// Key is the API key part of a principal.
type Key struct {
	ID            string
	Scopes        []Scope
	AllModels     bool
	DeploymentIDs []string
	// ModelRateLimits are the key's own requests per minute for single
	// deployments (by id).
	ModelRateLimits map[string]int
}

// HasScope reports whether the key carries s.
func (k *Key) HasScope(s Scope) bool { return k != nil && slices.Contains(k.Scopes, s) }

// Principal is an authenticated caller: a user via session (Key == nil) or
// via API key.
type Principal struct {
	UserID string
	Email  string
	Role   Role
	Key    *Key
	// SessionHash is set for session principals (used e.g. to keep the current
	// session on password change).
	SessionHash string
}

// ViaKey reports whether the principal authenticated with an API key.
func (p *Principal) ViaKey() bool { return p.Key != nil }

// AllowSurface reports whether the principal's credential may be used on the
// surface at all (before any permission check):
//   - management: session, or key with scope manage owned by installer/admin
//   - inference: session, or key with scope inference
//   - MCP: key with scope mcp only
func (p *Principal) AllowSurface(s Surface) bool {
	if p == nil || !p.Role.Valid() {
		return false
	}
	switch s {
	case SurfaceManagement:
		return !p.ViaKey() || (p.Key.HasScope(ScopeManage) && p.Role.AtLeast(RoleInstaller))
	case SurfaceInference:
		return !p.ViaKey() || p.Key.HasScope(ScopeInference)
	case SurfaceMCP:
		return p.ViaKey() && p.Key.HasScope(ScopeMCP)
	}
	return false
}

// Can reports whether the principal holds permission perm on the management
// surface.
func (p *Principal) Can(perm Permission) bool {
	return p.AllowSurface(SurfaceManagement) && RoleHas(p.Role, perm)
}

// DeploymentRef is the authorization-relevant view of a deployment.
type DeploymentRef struct {
	ID             string
	CreatedBy      string // "" if unknown / deleted user
	AvailableToAll bool
	Grants         []string
}

// UserCanUse reports whether the user behind p (ignoring the key's model
// scope) may use the deployment: admins always; others if the deployment is
// available to all, granted to them or created by them.
func (p *Principal) UserCanUse(d DeploymentRef) bool {
	if p == nil || !p.Role.Valid() {
		return false
	}
	if p.Role.AtLeast(RoleAdmin) || d.AvailableToAll || slices.Contains(d.Grants, p.UserID) {
		return true
	}
	return d.CreatedBy != "" && d.CreatedBy == p.UserID
}

// CanUseModel is the effective inference access: the owner's current access
// intersected with the key's model scope (re-evaluated per request).
func (p *Principal) CanUseModel(d DeploymentRef) bool {
	if !p.UserCanUse(d) {
		return false
	}
	if !p.ViaKey() {
		return true
	}
	return p.Key.AllModels || slices.Contains(p.Key.DeploymentIDs, d.ID)
}

// CanSeeDeployment reports whether the deployment appears in management
// listings: installers/admins see all, users what they can use.
func (p *Principal) CanSeeDeployment(d DeploymentRef) bool {
	if !p.AllowSurface(SurfaceManagement) {
		return false
	}
	return p.Role.AtLeast(RoleInstaller) || p.UserCanUse(d)
}

// CanEditDeployment reports whether p may edit or delete the deployment:
// admins any, installers those they created.
func (p *Principal) CanEditDeployment(d DeploymentRef) bool {
	if p.Can(PermDeploymentsManageAll) {
		return true
	}
	return p.Can(PermDeploymentsManageOwn) && d.CreatedBy != "" && d.CreatedBy == p.UserID
}

// CanManageKey reports whether p may delete the key owned by ownerID.
func (p *Principal) CanManageKey(ownerID string) bool {
	if p.Can(PermAPIKeysManageAll) {
		return true
	}
	return p.Can(PermAPIKeysManageOwn) && ownerID == p.UserID
}
