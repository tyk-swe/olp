package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	protocol "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/consumerauth"
	"github.com/tyk-swe/olp/internal/domain/agentcontract"
	"github.com/tyk-swe/olp/internal/grants/personal"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/workload"
)

type Runtime interface {
	consumerauth.Authenticator
	ReauthenticateDelegation(context.Context, string, string) (*keyauthority.Authority, error)
	Release() *release.Release
	AuthorizeAgentResource(keyauthority.Authority, string, string, string, string) error
}

type Enrollment interface {
	StartAgent(context.Context, keyauthority.Authority, string, agentcontract.Definition) (personal.Handoff, error)
}
type Options struct {
	Runtime        Runtime
	Executor       *agents.Executor
	Peers          *Peers
	Grants         Enrollment
	TrustedProxies []netip.Prefix
	PublicOrigin   string
}
type Server struct {
	runtime        Runtime
	executor       *agents.Executor
	peers          *Peers
	grants         Enrollment
	trustedProxies []netip.Prefix
	publicOrigin   string
}

func New(o Options) *Server {
	return &Server{runtime: o.Runtime, executor: o.Executor, peers: o.Peers, grants: o.Grants, trustedProxies: slices.Clone(o.TrustedProxies), publicOrigin: o.PublicOrigin}
}

func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /a2a/{agent}/.well-known/agent-card.json", s.getCard)
	mux.HandleFunc("POST /a2a/{agent}/grant-enrollments", s.startGrantEnrollment)
	mux.HandleFunc("POST /a2a/{agent}", s.withAssertion(s.rpc))
}

func (s *Server) withAssertion(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := consumerauth.Bearer(r.Header.Get("Authorization"))
		handler(w, r.WithContext(workload.WithAssertion(r.Context(), raw)))
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message}})
}

func writeStatusError(w http.ResponseWriter, status int) {
	writeJSONError(w, status, strings.ToLower(strings.ReplaceAll(http.StatusText(status), " ", "_")), http.StatusText(status))
}

func (s *Server) startGrantEnrollment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	authority, revision, _, status := s.resolve(r)
	if status != 0 {
		writeStatusError(w, status)
		return
	}
	if authority.WorkloadIssuerID == nil || authority.EndUserDigest == "" {
		writeJSONError(w, http.StatusForbidden, "verified_individual_required", "A verified workload identity with an end user is required")
		return
	}
	if s.grants == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "grant_store_unavailable", "Grant enrollment unavailable")
		return
	}
	if revision.Definition.Agent.OAuth == nil {
		writeJSONError(w, http.StatusBadRequest, "oauth_not_configured", "Agent OAuth is not configured")
		return
	}
	if revision.Definition.Agent.OAuth.EntraOBO != nil {
		writeJSONError(w, http.StatusBadRequest, "entra_obo_uses_assertion", "Entra authorization uses a verified workload assertion")
		return
	}
	handoff, err := s.grants.StartAgent(r.Context(), authority, revision.PublicationID, *revision.Definition.Agent)
	if err != nil {
		writeJSONError(w, http.StatusConflict, "grant_binding_changed", "Agent changed; start enrollment again")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(handoff)
}

func (s *Server) resolve(r *http.Request) (keyauthority.Authority, agentcontract.Revision, *release.Release, int) {
	if s.runtime == nil {
		return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusServiceUnavailable
	}
	token, _ := consumerauth.Bearer(r.Header.Get("Authorization"))
	authority, failure := consumerauth.Authenticate(s.runtime, r, token, "agents", s.trustedProxies, time.Now())
	if failure != nil {
		return keyauthority.Authority{}, agentcontract.Revision{}, nil, failure.Status
	}
	if authority.EndUserDigest == "" {
		if authority.Policy.EndUserSource == nil {
			if authority.ProjectEndUserPolicy != nil || authority.Policy.EndUserPolicy != nil {
				return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusBadRequest
			}
		} else {
			digest, failure := consumerauth.HeaderEndUserDigest(s.runtime, r, authority)
			if failure != nil {
				return keyauthority.Authority{}, agentcontract.Revision{}, nil, failure.Status
			}
			authority.EndUserDigest = digest
		}
	}
	if !authority.AllowsEndUser(authority.EndUserDigest) {
		return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusForbidden
	}
	if authority.ProjectID == nil {
		return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusNotFound
	}
	current := s.runtime.Release()
	if current == nil || current.Snapshot() == nil {
		return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusServiceUnavailable
	}
	for _, revision := range current.Snapshot().AgentPublications() {
		if revision.PublicationID != r.PathValue("agent") || revision.Kind != "agent" || revision.ProjectID != *authority.ProjectID || !revision.Current || revision.Definition.Agent == nil || !supportedProtocol(revision.Definition.Agent.Protocol) {
			continue
		}
		if err := s.runtime.AuthorizeAgentResource(authority, "agents", revision.PublicationID, revision.ID, revision.ProjectID); err != nil {
			if errors.Is(err, release.ErrStaleAuthority) {
				return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusServiceUnavailable
			}
			return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusNotFound
		}
		return authority, revision, current, 0
	}
	return keyauthority.Authority{}, agentcontract.Revision{}, nil, http.StatusNotFound
}

func (s *Server) getCard(w http.ResponseWriter, r *http.Request) {
	_, revision, _, status := s.resolve(r)
	if status != 0 {
		writeStatusError(w, status)
		return
	}
	original, err := s.peers.Card(r.Context(), *revision.Definition.Agent)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "agent_card_unavailable", "Agent card unavailable")
		return
	}
	response := protocol.AgentCard{
		Name: original.Name, Description: original.Description, Version: original.Version,
		SupportedInterfaces: []*protocol.AgentInterface{{URL: strings.TrimRight(s.publicOrigin, "/") + "/a2a/" + revision.PublicationID, ProtocolBinding: protocol.TransportProtocolJSONRPC, ProtocolVersion: protocol.Version}},
		Capabilities:        protocol.AgentCapabilities{Streaming: original.Capabilities.Streaming}, DefaultInputModes: original.DefaultInputModes, DefaultOutputModes: original.DefaultOutputModes,
		Skills:               publicSkills(original.Skills),
		SecuritySchemes:      protocol.NamedSecuritySchemes{"olp": protocol.HTTPAuthSecurityScheme{Scheme: "Bearer"}},
		SecurityRequirements: protocol.SecurityRequirementsOptions{{"olp": {}}},
	}
	w.Header().Set("Content-Type", "application/a2a+json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(response)
}

func publicSkills(skills []protocol.AgentSkill) []protocol.AgentSkill {
	return slices.Collect(func(yield func(protocol.AgentSkill) bool) {
		for _, skill := range skills {
			if !yield(protocol.AgentSkill{ID: skill.ID, Name: skill.Name, Description: skill.Description, Tags: skill.Tags, Examples: skill.Examples, InputModes: skill.InputModes, OutputModes: skill.OutputModes}) {
				return
			}
		}
	})
}

func (s *Server) streamAuthorized(r *http.Request, authority keyauthority.Authority, revision agentcontract.Revision) bool {
	token, _ := consumerauth.Bearer(r.Header.Get("Authorization"))
	current, failure := consumerauth.Authenticate(streamAuthenticator{s.runtime}, r, token, "agents", s.trustedProxies, time.Now())
	return failure == nil && current.ID == authority.ID && current.DelegationAgentID == authority.DelegationAgentID && current.DelegationPairDigest == authority.DelegationPairDigest && current.DelegationTokenDigest == authority.DelegationTokenDigest && s.runtime.AuthorizeAgentResource(current, "agents", revision.PublicationID, revision.ID, revision.ProjectID) == nil
}

type streamAuthenticator struct{ Runtime }

func (a streamAuthenticator) AuthenticateDelegation(ctx context.Context, token, assertion string) (*keyauthority.Authority, error) {
	return a.Runtime.ReauthenticateDelegation(ctx, token, assertion)
}
