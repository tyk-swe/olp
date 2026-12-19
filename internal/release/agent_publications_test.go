package release

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
)

func TestAgentLiveAuthority(t *testing.T) {
	project := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	resource := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"
	a := authority.Authority{ID: project, ProjectID: &project, Policy: authority.KeyPolicy{Scopes: []string{"tools"}, AllowedToolsets: []string{resource}}}
	var m Manager
	m.authority.Store(&authorityState{loaded: true, readAt: time.Now(), agentPrincipals: map[string]authority.Authority{a.ID: a}, agentResources: map[string]agentResourceAuthority{resource: {ProjectID: project, Kind: "toolset", Revisions: map[string]bool{resource: true}}}})
	if err := m.AuthorizeAgentResource(a, "tools", resource, resource, project); err != nil {
		t.Fatal(err)
	}
	delete(m.currentAuthority().agentResources, resource)
	if m.AuthorizeAgentResource(a, "tools", resource, resource, project) == nil {
		t.Fatal("installed revision overrode live retirement")
	}
	m.currentAuthority().agentResources[resource] = agentResourceAuthority{ProjectID: project, Kind: "toolset", Revisions: map[string]bool{resource: true}}
	live := a
	live.Policy.AllowedToolsets = nil
	m.currentAuthority().agentPrincipals[a.ID] = live
	if m.AuthorizeAgentResource(a, "tools", resource, resource, project) == nil {
		t.Fatal("captured key authority overrode live revocation")
	}
	pausedAt := time.Now()
	paused := a
	paused.PausedAt = &pausedAt
	m.currentAuthority().agentPrincipals[a.ID] = paused
	if m.AuthorizeAgentResource(a, "tools", resource, resource, project) == nil {
		t.Fatal("captured key authority overrode live pause")
	}
	m.currentAuthority().agentPrincipals[a.ID] = a
	m.currentAuthority().readAt = time.Now().Add(-AuthorityStaleAfter - time.Second)
	if m.AuthorizeAgentResource(a, "tools", resource, resource, project) == nil {
		t.Fatal("stale live authority accepted")
	}
}

func TestAgentWorkloadLiveAuthority(t *testing.T) {
	project, resource, issuerID := "project", "resource", "issuer"
	for _, scope := range []string{"tools", "agents"} {
		t.Run(scope, func(t *testing.T) {
			a := authority.Authority{ID: "principal", ProjectID: &project, WorkloadIssuerID: &issuerID, WorkloadDigest: "digest", WorkloadMapping: "worker", WorkloadRevision: "revision", Policy: authority.KeyPolicy{Scopes: []string{scope}, AllowedToolsets: []string{resource}, AllowedAgents: []string{resource}}}
			kind := "toolset"
			if scope == "agents" {
				kind = "agent"
			}
			for _, scenario := range []string{"allowed", "new principal", "disabled issuer", "removed issuer", "changed revision", "removed mapping", "reduced permissions", "revoked principal", "paused principal", "changed project"} {
				t.Run(scenario, func(t *testing.T) {
					principal := a
					issuer := workloadIssuer{ID: issuerID, Revision: a.WorkloadRevision, Config: workload.Config{Enabled: true}, bindings: map[string]authority.Authority{a.WorkloadMapping: a}}
					switch scenario {
					case "new principal":
						principal.Policy = authority.KeyPolicy{} // Enrollment caches revocation metadata only.
					case "disabled issuer":
						issuer.Config.Enabled = false
					case "changed revision":
						issuer.Revision = "new revision"
					case "removed mapping":
						delete(issuer.bindings, a.WorkloadMapping)
					case "reduced permissions":
						live := a
						live.Policy = authority.KeyPolicy{Scopes: []string{scope}}
						issuer.bindings[a.WorkloadMapping] = live
					case "revoked principal":
						now := time.Now()
						principal.RevokedAt = &now
					case "paused principal":
						now := time.Now()
						principal.PausedAt = &now
					case "changed project":
						other := "other project"
						live := a
						live.ProjectID = &other
						issuer.bindings[a.WorkloadMapping] = live
					}
					var m Manager
					m.authority.Store(&authorityState{loaded: true, readAt: time.Now(), workloadPrincipals: map[string]authority.Authority{a.WorkloadDigest: principal}, workloadIssuers: map[string]workloadIssuer{"issuer": issuer}, agentResources: map[string]agentResourceAuthority{resource: {ProjectID: project, Kind: kind, Revisions: map[string]bool{resource: true}}}})
					if scenario == "removed issuer" {
						delete(m.currentAuthority().workloadIssuers, "issuer")
					}
					err := m.AuthorizeAgentResource(a, scope, resource, resource, project)
					wantAllowed := scenario == "allowed" || scenario == "new principal"
					if (err == nil) != wantAllowed {
						t.Fatalf("allowed=%t, want %t: %v", err == nil, wantAllowed, err)
					}
				})
			}
		})
	}
}

func TestDelegatedToolAuthorityRechecksAgent(t *testing.T) {
	project := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	toolset := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"
	issuerID := "issuer"
	digest := "workload"
	agent := authority.Authority{ID: "agent", AgentPrincipal: true, ProjectID: &project, WorkloadIssuerID: &issuerID, WorkloadDigest: digest, WorkloadRevision: "revision", WorkloadMapping: "mapping", Policy: authority.KeyPolicy{Scopes: []string{"tools"}, AllowedToolsets: []string{toolset}}}
	key := authority.Authority{ID: "key", ProjectID: &project, Policy: authority.KeyPolicy{Scopes: []string{"tools"}, AllowedToolsets: []string{toolset}}}
	delegated := *key.Delegated(authority.DelegationDerivation{
		Scopes:      []string{"tools"},
		Toolsets:    []string{toolset},
		Agent:       agent,
		PairDigest:  "pair",
		TokenDigest: "grant",
		ExpiresAt:   time.Now().Add(time.Minute),
	})
	for _, test := range []struct {
		name     string
		agent    authority.Authority
		enabled  bool
		revision string
		allowed  bool
	}{
		{name: "allowed", agent: agent, enabled: true, revision: "revision", allowed: true},
		{name: "issuer disabled", agent: agent, revision: "revision"},
		{name: "issuer revised", agent: agent, enabled: true, revision: "other"},
		{name: "agent loses toolset", agent: authority.Authority{ID: agent.ID, ProjectID: &project, WorkloadIssuerID: &issuerID, WorkloadMapping: "mapping", Policy: authority.KeyPolicy{Scopes: []string{"tools"}}}, enabled: true, revision: "revision"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var manager Manager
			manager.authority.Store(&authorityState{loaded: true, readAt: time.Now(), agentPrincipals: map[string]authority.Authority{key.ID: key}, workloadPrincipals: map[string]authority.Authority{digest: agent}, workloadIssuers: map[string]workloadIssuer{"issuer": {ID: issuerID, Revision: test.revision, Config: workload.Config{Enabled: test.enabled}, bindings: map[string]authority.Authority{"mapping": test.agent}}}, mcpTools: map[string]mcpToolAuthority{toolset: {PublicationID: toolset, ProjectID: project}}})
			err := manager.AuthorizeMCPTool(delegated, toolset, toolset, project, "", "")
			if (err == nil) != test.allowed {
				t.Fatalf("authorization allowed = %t, want %t: %v", err == nil, test.allowed, err)
			}
		})
	}
}
