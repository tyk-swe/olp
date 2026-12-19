package release

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/identity/authority"
)

func delegationPrincipals(project, issuer string) (authority.Authority, authority.Authority) {
	return authority.Authority{
		ID: "agent", ProjectID: &project, AgentPrincipal: true, WorkloadIssuerID: &issuer, SnapshotID: "snapshot",
		Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowedRoutes: []string{"shared"}},
	}, authority.Authority{
		ID: "key", ProjectID: &project, SnapshotID: "snapshot",
		Policy: authority.KeyPolicy{Scopes: []string{"delegate", "inference"}, AllowedRoutes: []string{"shared"}},
	}
}

func TestMemberConsentRejectsInvalidAgent(t *testing.T) {
	project, issuer := "project", "issuer"
	now := time.Now()
	active, expired := now.Add(time.Minute), now.Add(-time.Minute)
	agent, _ := delegationPrincipals(project, issuer)
	for _, test := range []struct {
		name  string
		agent authority.Authority
		want  error
	}{
		{name: "missing agent", want: ErrInvalidKey},
		{name: "missing expiry", agent: agent, want: ErrInvalidKey},
		{name: "expired", agent: authority.Authority{ProjectID: &project, AgentPrincipal: true, WorkloadIssuerID: &issuer, ExpiresAt: &expired}, want: ErrInvalidKey},
		{name: "revoked", agent: authority.Authority{ProjectID: &project, AgentPrincipal: true, WorkloadIssuerID: &issuer, ExpiresAt: &active, RevokedAt: &now}, want: ErrInvalidKey},
		{name: "active requires current authority", agent: authority.Authority{ProjectID: &project, AgentPrincipal: true, WorkloadIssuerID: &issuer, SnapshotID: "snapshot", ExpiresAt: &active}, want: ErrStaleAuthority},
	} {
		t.Run(test.name, func(t *testing.T) {
			grant, err := (&Manager{}).ExchangeMemberConsent(context.Background(), test.agent, "consent", DelegationBounds{Scopes: []string{"inference"}, AllowedRoutes: []string{"shared"}})
			if grant.Token != "" || !errors.Is(err, test.want) {
				t.Fatalf("consent exchange returned grant %+v and error %v, want %v", grant, err, test.want)
			}
		})
	}
}
