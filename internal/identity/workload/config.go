// Package workload verifies bounded workload JWTs against operator-declared
// issuers. Unverified claims never select network destinations or permissions.
package workload

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

const MaxTokenBytes = 32768

var ErrToken = errors.New("workload token is invalid")
var ErrKeys = errors.New("workload verification keys are unavailable")
var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)

func supportedAlgorithms() []string {
	return []string{string(jose.RS256), string(jose.RS384), string(jose.RS512), string(jose.ES256), string(jose.ES384), string(jose.PS256), string(jose.EdDSA)}
}

type Mapping struct {
	AgentPrincipal     bool              `json:"agent_principal,omitempty"`
	Name               string            `json:"name"`
	Match              map[string]string `json:"match"`
	ProjectID          string            `json:"project_id"`
	LimitTemplate      string            `json:"limit_template,omitempty"`
	RouteGroups        []string          `json:"route_groups"`
	AllowedToolsets    []string          `json:"allowed_toolsets,omitempty"`
	AllowedAgents      []string          `json:"allowed_agents,omitempty"`
	Scopes             []string          `json:"scopes"`
	EndUserClaim       *string           `json:"end_user_claim"`
	AllowProviderState bool              `json:"allow_provider_state"`
}

type Config struct {
	Name               string    `json:"name"`
	Issuer             string    `json:"issuer"`
	JWKSURL            string    `json:"jwks_url"`
	Enabled            bool      `json:"enabled"`
	Audiences          []string  `json:"audiences"`
	Algorithms         []string  `json:"algorithms"`
	MaxLifetimeSeconds int64     `json:"max_lifetime_seconds"`
	DisabledKeyIDs     []string  `json:"disabled_key_ids"`
	Mappings           []Mapping `json:"mappings"`
}

func (c Config) Normalized() Config {
	result := c
	result.DisabledKeyIDs = ptr.NonNil(c.DisabledKeyIDs)
	result.Mappings = slices.Clone(c.Mappings)
	for i, m := range c.Mappings {
		result.Mappings[i].Match = ptr.NonNilMap(m.Match)
	}
	return result
}

func (c Config) Validate() error {
	if err := problem.ValidateText("name", strings.TrimSpace(c.Name), 100); err != nil {
		return err
	}
	if c.MaxLifetimeSeconds < 60 || c.MaxLifetimeSeconds > 86400 {
		return problem.Invalid("max_lifetime_seconds", "Use a lifetime between 60 and 86400 seconds.")
	}
	for _, endpoint := range []struct{ field, raw string }{{"issuer", c.Issuer}, {"jwks_url", c.JWKSURL}} {
		u, err := url.Parse(endpoint.raw)
		if err != nil || len(endpoint.raw) > 2048 || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return problem.Invalid(endpoint.field, "Use an absolute HTTP or HTTPS URL without credentials or a fragment.")
		}
	}
	if !unique(c.Audiences, 1, 32, 256) {
		return problem.Invalid("audiences", "Supply 1 to 32 distinct audiences of up to 256 bytes each.")
	}
	algorithms := supportedAlgorithms()
	if !unique(c.Algorithms, 1, len(algorithms), 16) || slices.ContainsFunc(c.Algorithms, func(a string) bool { return !slices.Contains(algorithms, a) }) {
		return problem.Invalid("algorithms", "Choose distinct algorithms from "+strings.Join(algorithms, ", ")+".")
	}
	if !unique(c.DisabledKeyIDs, 0, 64, 128) {
		return problem.Invalid("disabled_key_ids", "Use up to 64 distinct key IDs of at most 128 bytes each.")
	}
	if len(c.Mappings) < 1 || len(c.Mappings) > 32 {
		return problem.Invalid("mappings", "Supply 1 to 32 mappings.")
	}
	for i, m := range c.Mappings {
		prefix := fmt.Sprintf("mappings[%d].", i)
		if !name.MatchString(m.Name) || slices.ContainsFunc(c.Mappings[:i], func(other Mapping) bool { return other.Name == m.Name }) {
			return problem.Invalid(prefix+"name", "Use a unique name of up to 128 characters starting with a letter or digit.")
		}
		if err := m.validate(prefix); err != nil {
			return err
		}
	}
	return nil
}

func (m Mapping) validate(prefix string) error {
	if m.LimitTemplate != "" && !ids.ValidRouteSlug(m.LimitTemplate) {
		return problem.Invalid(prefix+"limit_template", "Use a valid template name.")
	}
	if len(m.Match) > 16 {
		return problem.Invalid(prefix+"match", "Use at most 16 claim matches.")
	}
	if m.AgentPrincipal && (m.Match["/sub"] == "" || (m.Match["/client_id"] == "" && m.Match["/azp"] == "" && m.Match["/appid"] == "")) {
		return problem.Invalid(prefix+"match", "Match the agent subject and client identifier.")
	}
	if !ids.ValidOrNil(m.ProjectID) {
		return problem.Invalid(prefix+"project_id", "Use a valid project ID.")
	}
	scopes := ConsumerScopes()
	if !unique(m.Scopes, 1, len(scopes), 32) || slices.ContainsFunc(m.Scopes, func(scope string) bool { return !slices.Contains(scopes, scope) }) {
		return problem.Invalid(prefix+"scopes", "Choose distinct supported scopes.")
	}
	if !unique(m.RouteGroups, 0, 64, 256) || slices.ContainsFunc(m.RouteGroups, func(group string) bool { return !ids.ValidRouteSlug(group) }) {
		return problem.Invalid(prefix+"route_groups", "Choose up to 64 distinct route groups.")
	}
	if len(m.RouteGroups) == 0 && (slices.Contains(m.Scopes, "inference") || slices.Contains(m.Scopes, "models_read")) {
		return problem.Invalid(prefix+"route_groups", "Choose a route group for inference or model reads.")
	}
	for _, allowed := range []struct {
		field  string
		values []string
	}{{"allowed_toolsets", m.AllowedToolsets}, {"allowed_agents", m.AllowedAgents}} {
		if !unique(allowed.values, 0, 100, 36) || slices.ContainsFunc(allowed.values, func(id string) bool { return !ids.Valid(id) }) {
			return problem.Invalid(prefix+allowed.field, "Choose up to 100 distinct resource IDs.")
		}
	}
	for pointer, value := range m.Match {
		if !claimPointer(pointer) || len(value) == 0 || len(value) > 1024 || !utf8.ValidString(value) {
			return problem.Invalid(prefix+"match", "Supply claim pointers and values of 1 to 1024 bytes.")
		}
	}
	if m.EndUserClaim != nil && !claimPointer(*m.EndUserClaim) {
		return problem.Invalid(prefix+"end_user_claim", "Use a claim pointer.")
	}
	return nil
}
func claimPointer(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 256 && utf8.ValidString(p)
}
func unique(values []string, min, max, width int) bool {
	if len(values) < min || len(values) > max {
		return false
	}
	seen := map[string]bool{}
	for _, s := range values {
		if s == "" || len(s) > width || !utf8.ValidString(s) || seen[s] || strings.ContainsAny(s, "\r\n\x00") {
			return false
		}
		seen[s] = true
	}
	return true
}

func ConsumerScopes() []string {
	return []string{"inference", "models_read", "guardrails", "tools", "agents", "traces_write", "logs_write", "delegate"}
}
