package authz

import "testing"

func TestPermissionMatrix(t *testing.T) {
	// want[perm] = {user, installer, admin}
	want := map[Permission][3]bool{
		PermModelsUse:            {true, true, true},
		PermAPIKeysManageOwn:     {true, true, true},
		PermUsageReadOwn:         {true, true, true},
		PermCatalogRead:          {false, true, true},
		PermDeploymentsCreate:    {false, true, true},
		PermDeploymentsManageOwn: {false, true, true},
		PermCustomModelsCreate:   {false, true, true},
		PermNodesRead:            {false, true, true},
		PermDeploymentsManageAll: {false, false, true},
		PermNodesManage:          {false, false, true},
		PermUsersManage:          {false, false, true},
		PermAPIKeysManageAll:     {false, false, true},
		PermSettingsManage:       {false, false, true},
		PermAuditRead:            {false, false, true},
		PermUsageReadAll:         {false, false, true},
		PermCatalogReload:        {false, false, true},
	}
	if len(want) != len(minRole) {
		t.Fatalf("matrix covers %d permissions, %d defined", len(want), len(minRole))
	}
	for perm, w := range want {
		for i, r := range Roles {
			if got := RoleHas(r, perm); got != w[i] {
				t.Errorf("RoleHas(%s, %s) = %v, want %v", r, perm, got, w[i])
			}
			// Session principals: Can == RoleHas.
			p := &Principal{UserID: "u", Role: r}
			if got := p.Can(perm); got != w[i] {
				t.Errorf("session %s Can(%s) = %v, want %v", r, perm, got, w[i])
			}
		}
		if RoleHas(Role("root"), perm) || RoleHas("", perm) {
			t.Errorf("unknown role holds %s", perm)
		}
	}
}

func TestRoleOrder(t *testing.T) {
	cases := []struct {
		a, b Role
		want bool
	}{
		{RoleAdmin, RoleInstaller, true}, {RoleInstaller, RoleAdmin, false}, {RoleUser, RoleUser, true},
		{RoleUser, RoleInstaller, false}, {Role("x"), RoleUser, false}, {RoleAdmin, Role("x"), true},
	}
	for _, c := range cases {
		if got := c.a.AtLeast(c.b); got != c.want {
			t.Errorf("%s.AtLeast(%s) = %v", c.a, c.b, got)
		}
	}
}

func TestSurfaces(t *testing.T) {
	key := func(s ...Scope) *Key { return &Key{ID: "k", Scopes: s, AllModels: true} }
	cases := []struct {
		name string
		p    Principal
		want [3]bool // management, inference, mcp
	}{
		{"user session", Principal{Role: RoleUser}, [3]bool{true, true, false}},
		{"admin session", Principal{Role: RoleAdmin}, [3]bool{true, true, false}},
		{"user inference key", Principal{Role: RoleUser, Key: key(ScopeInference)}, [3]bool{false, true, false}},
		{"user mcp key", Principal{Role: RoleUser, Key: key(ScopeMCP)}, [3]bool{false, false, true}},
		{"user manage key (role too low)", Principal{Role: RoleUser, Key: key(ScopeManage)}, [3]bool{false, false, false}},
		{"installer manage key", Principal{Role: RoleInstaller, Key: key(ScopeManage)}, [3]bool{true, false, false}},
		{"admin all scopes", Principal{Role: RoleAdmin, Key: key(ScopeManage, ScopeInference, ScopeMCP)}, [3]bool{true, true, true}},
		{"invalid role", Principal{Role: "ghost"}, [3]bool{false, false, false}},
	}
	for _, c := range cases {
		for i, s := range []Surface{SurfaceManagement, SurfaceInference, SurfaceMCP} {
			if got := c.p.AllowSurface(s); got != c.want[i] {
				t.Errorf("%s: surface %d = %v, want %v", c.name, s, got, c.want[i])
			}
		}
	}
	// A manage key of an installer cannot do admin things.
	p := Principal{Role: RoleInstaller, Key: key(ScopeManage)}
	if p.Can(PermUsersManage) || !p.Can(PermDeploymentsCreate) {
		t.Error("installer manage key permissions wrong")
	}
	// An admin inference key cannot manage.
	p = Principal{Role: RoleAdmin, Key: key(ScopeInference)}
	if p.Can(PermUsersManage) {
		t.Error("inference key must not manage")
	}
}

func TestCanGrantScope(t *testing.T) {
	want := map[Scope][3]bool{
		ScopeInference: {true, true, true},
		ScopeMCP:       {true, true, true},
		ScopeManage:    {false, true, true},
	}
	for s, w := range want {
		for i, r := range Roles {
			if got := CanGrantScope(r, s); got != w[i] {
				t.Errorf("CanGrantScope(%s, %s) = %v", r, s, got)
			}
		}
	}
	if CanGrantScope(RoleAdmin, "root") {
		t.Error("unknown scope granted")
	}
}

// TestModelAccess checks key scope ∩ owner grants.
func TestModelAccess(t *testing.T) {
	const me, other = "me", "other"
	shared := DeploymentRef{ID: "d-all", AvailableToAll: true}
	granted := DeploymentRef{ID: "d-granted", Grants: []string{me}, CreatedBy: other}
	mine := DeploymentRef{ID: "d-mine", CreatedBy: me}
	private := DeploymentRef{ID: "d-private", CreatedBy: other, Grants: []string{"third"}}

	cases := []struct {
		name string
		p    Principal
		want map[string]bool
	}{
		{"user session", Principal{UserID: me, Role: RoleUser},
			map[string]bool{"d-all": true, "d-granted": true, "d-mine": true, "d-private": false}},
		{"admin session", Principal{UserID: me, Role: RoleAdmin},
			map[string]bool{"d-all": true, "d-granted": true, "d-mine": true, "d-private": true}},
		{"user key all models", Principal{UserID: me, Role: RoleUser, Key: &Key{Scopes: []Scope{ScopeInference}, AllModels: true}},
			map[string]bool{"d-all": true, "d-granted": true, "d-mine": true, "d-private": false}},
		{"user key scoped to granted+private", Principal{UserID: me, Role: RoleUser,
			Key: &Key{Scopes: []Scope{ScopeInference}, DeploymentIDs: []string{"d-granted", "d-private"}}},
			// d-private is in the key scope but not granted to the owner → denied.
			map[string]bool{"d-all": false, "d-granted": true, "d-mine": false, "d-private": false}},
		{"admin key scoped", Principal{UserID: me, Role: RoleAdmin, Key: &Key{DeploymentIDs: []string{"d-private"}}},
			map[string]bool{"d-all": false, "d-granted": false, "d-mine": false, "d-private": true}},
		{"downgraded/unknown role", Principal{UserID: me, Role: "", Key: &Key{AllModels: true}},
			map[string]bool{"d-all": false, "d-granted": false, "d-mine": false, "d-private": false}},
	}
	for _, c := range cases {
		for _, d := range []DeploymentRef{shared, granted, mine, private} {
			if got := c.p.CanUseModel(d); got != c.want[d.ID] {
				t.Errorf("%s: CanUseModel(%s) = %v, want %v", c.name, d.ID, got, c.want[d.ID])
			}
		}
	}
	// Grant revoked → access gone immediately (evaluation uses current grants).
	p := Principal{UserID: me, Role: RoleUser, Key: &Key{DeploymentIDs: []string{"d-granted"}}}
	revoked := granted
	revoked.Grants = nil
	if p.CanUseModel(revoked) {
		t.Error("access after grant revocation")
	}
}

func TestDeploymentEditAndVisibility(t *testing.T) {
	const me = "me"
	mine := DeploymentRef{ID: "a", CreatedBy: me}
	theirs := DeploymentRef{ID: "b", CreatedBy: "x"}
	orphan := DeploymentRef{ID: "c"}
	cases := []struct {
		name      string
		p         Principal
		edit, see [3]bool // mine, theirs, orphan
	}{
		{"user", Principal{UserID: me, Role: RoleUser}, [3]bool{false, false, false}, [3]bool{true, false, false}},
		{"installer", Principal{UserID: me, Role: RoleInstaller}, [3]bool{true, false, false}, [3]bool{true, true, true}},
		{"admin", Principal{UserID: me, Role: RoleAdmin}, [3]bool{true, true, true}, [3]bool{true, true, true}},
		{"installer inference key", Principal{UserID: me, Role: RoleInstaller, Key: &Key{Scopes: []Scope{ScopeInference}}},
			[3]bool{false, false, false}, [3]bool{false, false, false}},
		{"installer manage key", Principal{UserID: me, Role: RoleInstaller, Key: &Key{Scopes: []Scope{ScopeManage}}},
			[3]bool{true, false, false}, [3]bool{true, true, true}},
	}
	for _, c := range cases {
		for i, d := range []DeploymentRef{mine, theirs, orphan} {
			if got := c.p.CanEditDeployment(d); got != c.edit[i] {
				t.Errorf("%s: edit %s = %v", c.name, d.ID, got)
			}
			if got := c.p.CanSeeDeployment(d); got != c.see[i] {
				t.Errorf("%s: see %s = %v", c.name, d.ID, got)
			}
		}
	}
}

func TestCanManageKey(t *testing.T) {
	u := Principal{UserID: "me", Role: RoleUser}
	a := Principal{UserID: "adm", Role: RoleAdmin}
	if !u.CanManageKey("me") || u.CanManageKey("x") || !a.CanManageKey("x") {
		t.Error("key management rules wrong")
	}
	k := Principal{UserID: "me", Role: RoleUser, Key: &Key{Scopes: []Scope{ScopeInference}}}
	if k.CanManageKey("me") {
		t.Error("inference key may not manage keys")
	}
}
