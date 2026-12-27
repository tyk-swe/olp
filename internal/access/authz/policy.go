package authz

import (
	"slices"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

type Operation uint8

const (
	Read Operation = iota + 1
	Usage
	Keys
	Playground
	Configure
	Settings
	AccessRead
	Access
	Self
	SelfKeys
	ManageSessions
	ManageTokens
	ManageProjects
	LocalLogin
	ManagePlugins
	ManageOrganization
	ReadPayloads
	operationCount
)

const (
	RoleOwner     = "owner"
	RoleOperator  = "operator"
	RoleDeveloper = "developer"
	RoleViewer    = "viewer"
)

type roleSet uint8

const (
	owner roleSet = 1 << iota
	operator
	developer
	viewer
	everyone = owner | operator | developer | viewer
)

func (s roleSet) has(role string) bool {
	switch role {
	case RoleOwner:
		return s&owner != 0
	case RoleOperator:
		return s&operator != 0
	case RoleDeveloper:
		return s&developer != 0
	case RoleViewer:
		return s&viewer != 0
	}
	return false
}

type rule struct {
	name         string
	roles        roleSet
	installation bool
	delegable    bool
}

var policy = [operationCount]rule{
	ManageOrganization: {name: "manage_organization", roles: owner | operator | developer, delegable: true},
	ReadPayloads:       {name: "read_payloads", roles: owner | operator | developer, delegable: true},
	Read:               {name: "read", roles: everyone, delegable: true},
	Usage:              {name: "usage", roles: everyone, delegable: true},
	Keys:               {name: "keys", roles: owner | operator | developer, delegable: true},
	Playground:         {name: "playground", roles: owner | operator | developer, delegable: true},
	Configure:          {name: "configure", roles: owner | operator, delegable: true},
	Settings:           {name: "settings", roles: owner | operator, installation: true, delegable: true},
	AccessRead:         {name: "access_read", roles: owner | operator, installation: true, delegable: true},
	Access:             {name: "access", roles: owner, installation: true, delegable: true},
	Self:               {name: "self", roles: everyone},
	SelfKeys:           {name: "self_keys", roles: everyone},
	ManageSessions:     {name: "manage_sessions", roles: owner, installation: true},
	ManageTokens:       {name: "manage_tokens", roles: owner, installation: true},
	ManageProjects:     {name: "manage_projects", roles: owner, installation: true, delegable: true},
	LocalLogin:         {name: "local_login", roles: owner, installation: true},
	ManagePlugins:      {name: "manage_plugins", roles: owner, installation: true},
}

func (op Operation) rule() (rule, bool) {
	if op == 0 || op >= operationCount {
		return rule{}, false
	}
	return policy[op], true
}

func (op Operation) String() string {
	if r, ok := op.rule(); ok {
		return r.name
	}
	return "unknown"
}

func ParseOperation(name string) (Operation, bool) {
	for op := Read; op < operationCount; op++ {
		if policy[op].name == name {
			return op, true
		}
	}
	return 0, false
}

func Operations() []Operation {
	ops := make([]Operation, 0, operationCount-1)
	for op := Read; op < operationCount; op++ {
		ops = append(ops, op)
	}
	return ops
}

func TokenScopes() []Operation {
	var ops []Operation
	for _, op := range Operations() {
		if policy[op].delegable {
			ops = append(ops, op)
		}
	}
	return ops
}

func ValidRole(role string) bool { return everyone.has(role) }

func (op Operation) Delegable() bool {
	r, ok := op.rule()
	return ok && r.delegable
}

func (op Operation) InstallationWide() bool {
	r, ok := op.rule()
	return ok && r.installation
}

type operationSet uint32

func (s operationSet) has(op Operation) bool { return s&(1<<op) != 0 }

func (p Principal) Authorize(op Operation) error {
	if p.Kind == "key" {
		if op == Read && p.KeyAuthority != nil && slices.Contains(p.KeyAuthority.Policy.Scopes, "models_read") {
			return nil
		}
		return problem.Forbidden()
	}
	r, ok := op.rule()
	if !ok {
		return problem.Forbidden()
	}
	role := p.Role
	if p.Kind == "machine" {
		if !r.delegable || !p.scopes.has(op) {
			return problem.Forbidden()
		}
		role = p.creatorRole
	}
	if !r.roles.has(role) || r.installation && !p.AllProjects {
		return problem.Forbidden()
	}
	return nil
}

func (p Principal) Delegated(scopes []Operation, creatorRole string) Principal {
	p.creatorRole = creatorRole
	p.scopes = 0
	for _, op := range scopes {
		p.scopes |= 1 << op
	}
	return p
}

func (p Principal) Operations() []Operation {
	var ops []Operation
	for _, op := range Operations() {
		if p.Authorize(op) == nil {
			ops = append(ops, op)
		}
	}
	return ops
}

type Actor struct {
	user, token string
}

var System Actor

func UserActor(id string) Actor { return Actor{user: id} }

func (a Actor) Subject() (user, token string) { return a.user, a.token }

func (p Principal) Actor() Actor {
	if p.Kind == "machine" {
		return Actor{token: p.ID}
	}
	return Actor{user: p.ID}
}
