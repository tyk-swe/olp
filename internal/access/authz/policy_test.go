package authz

import (
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestOperationMethodsHandleOutOfRangeOperation(t *testing.T) {
	t.Parallel()
	for _, op := range []Operation{0, operationCount, Operation(255)} {
		if op.Delegable() {
			t.Errorf("Operation(%d).Delegable() = true, want false", op)
		}
		if op.InstallationWide() {
			t.Errorf("Operation(%d).InstallationWide() = true, want false", op)
		}
	}
}

func TestRoleAndDelegationMatrix(t *testing.T) {
	t.Parallel()
	roles := []string{RoleOwner, RoleOperator, RoleDeveloper, RoleViewer, "unknown"}
	matrix := []struct {
		op               Operation
		name             string
		roles            int
		global, delegate bool
	}{
		{Read, "read", 4, false, true},
		{Usage, "usage", 4, false, true},
		{Keys, "keys", 3, false, true},
		{Playground, "playground", 3, false, true},
		{Configure, "configure", 2, false, true},
		{Settings, "settings", 2, true, true},
		{AccessRead, "access_read", 2, true, true},
		{Access, "access", 1, true, true},
		{Self, "self", 4, false, false},
		{ManageSessions, "manage_sessions", 1, true, false},
		{ManageTokens, "manage_tokens", 1, true, false},
		{ManageProjects, "manage_projects", 1, true, true},
		{LocalLogin, "local_login", 1, true, false},
		{ManagePlugins, "manage_plugins", 1, true, false},
		{ManageOrganization, "manage_organization", 3, false, true},
	}
	if len(Operations()) != len(matrix) {
		t.Fatal("update permission matrix", Operations())
	}
	for _, tc := range matrix {
		if op, ok := ParseOperation(tc.name); !ok || op != tc.op || op.String() != tc.name ||
			op.InstallationWide() != tc.global || op.Delegable() != tc.delegate ||
			slices.Contains(TokenScopes(), op) != tc.delegate {
			t.Error(tc.name)
		}
		for i, role := range roles {
			for _, global := range []bool{false, true} {
				user := Principal{Kind: "user", User: User{Role: role}, AllProjects: global}
				token := Principal{Kind: "machine", User: User{Role: RoleOwner}, AllProjects: global}
				granted := token.Delegated([]Operation{tc.op}, role)
				for _, other := range Operations() {
					if other != tc.op && granted.Authorize(other) == nil {
						t.Fatalf("%s grant also permitted %s", tc.op, other)
					}
				}
				allowed := i < tc.roles && (!tc.global || global)
				for _, check := range []struct {
					p    Principal
					want bool
				}{
					{user, allowed},
					{granted, allowed && tc.delegate},
					{granted.Delegated(nil, role), false},
				} {
					if (check.p.Authorize(tc.op) == nil) != check.want || slices.Contains(check.p.Operations(), tc.op) != check.want {
						t.Errorf("%s role=%s global=%t %s want %t", check.p.Kind, role, global, tc.op, check.want)
					}
				}
			}
		}
	}
}

func TestConsumerKeyAndAuditSubjects(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"models_read", "inference"} {
		p := Principal{Kind: "key", User: User{Role: RoleOwner}, AllProjects: true, KeyAuthority: &authority.Authority{Policy: authority.KeyPolicy{Scopes: []string{scope}}}}
		for _, op := range Operations() {
			if (p.Authorize(op) == nil) != (op == Read && scope == "models_read") {
				t.Error(scope, op)
			}
		}
	}
	p := Principal{Kind: "machine", Creator: "creator", User: User{ID: "token"}}
	if u, k := p.Actor().Subject(); u != "" || k != "token" || p.UserID() != "creator" {
		t.Fatal(u, k, p.UserID())
	}
	user := Principal{Kind: "user", User: User{ID: "member"}}
	if u, k := user.Actor().Subject(); u != "member" || k != "" || user.UserID() != u {
		t.Fatal(u, k)
	}
}
