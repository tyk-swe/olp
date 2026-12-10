package identity

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const (
	maxFederatedReturnLen = 2048
	ExpiredCleanupLimit   = 100
)

type RoleMapping struct {
	ClaimValue string `json:"claim_value"`
	Role       string `json:"role"`
}

type RoleMappingPolicy struct {
	DefaultRole   *string
	EmailMappings []RoleMapping
	GroupMappings []RoleMapping
}

type AuthorizationURLResponse struct {
	AuthorizationURL string `json:"authorization_url"`
}

type FederatedBeginInput struct {
	ReturnTo   string `json:"return_to"`
	Purpose    string `json:"purpose"`
	ResourceID string `json:"resource_id"`
}

func ValidateRoleMappings(emailMappings, groupMappings []RoleMapping, emailField, groupField, invalidDetail string) error {
	type mappingGroup struct {
		field           string
		entries         []RoleMapping
		caseInsensitive bool
	}
	groups := []mappingGroup{
		{field: emailField, entries: emailMappings, caseInsensitive: true},
		{field: groupField, entries: groupMappings, caseInsensitive: false},
	}
	for _, g := range groups {
		if len(g.entries) > 500 {
			return problem.Invalid(g.field, "Use at most 500 mappings.")
		}
		for i, m := range g.entries {
			duplicate := slices.ContainsFunc(g.entries[:i], func(prev RoleMapping) bool {
				return prev.ClaimValue == m.ClaimValue || (g.caseInsensitive && strings.EqualFold(prev.ClaimValue, m.ClaimValue))
			})
			if !authz.ValidRole(m.Role) || problem.ValidateText(g.field, m.ClaimValue, 254) != nil || duplicate {
				return problem.Invalid(g.field, invalidDetail)
			}
		}
	}
	return nil
}

func ResolveMappedRole(policy RoleMappingPolicy, address string, groups []string) string {
	for _, m := range policy.EmailMappings {
		if strings.EqualFold(m.ClaimValue, address) {
			return m.Role
		}
	}
	selected := ""
	rank := map[string]int{"viewer": 1, "developer": 2, "operator": 3, "owner": 4}
	for _, m := range policy.GroupMappings {
		if slices.Contains(groups, m.ClaimValue) && rank[m.Role] > rank[selected] {
			selected = m.Role
		}
	}
	if selected != "" {
		return selected
	}
	if policy.DefaultRole != nil {
		return *policy.DefaultRole
	}
	return ""
}

func ParseFederatedBeginInput(r *http.Request, kind string, allowQuery bool) (FederatedBeginInput, error) {
	var input FederatedBeginInput
	if allowQuery && r.Method == http.MethodGet {
		input.ReturnTo = r.URL.Query().Get("return_to")
	} else if r.ContentLength != 0 {
		if err := httpkit.Decode(r, &input); err != nil {
			return FederatedBeginInput{}, err
		}
	}
	if !SafeReturn(input.ReturnTo) || len(input.ReturnTo) > maxFederatedReturnLen {
		return FederatedBeginInput{}, problem.Invalid("return_to", "Use a local console path.")
	}
	if input.ReturnTo == "" {
		input.ReturnTo = "/"
		if kind == "link" {
			input.ReturnTo = "/settings/profile"
		}
	}
	if kind == "reauthenticate" {
		if err := ValidatePurpose(input.Purpose, input.ResourceID); err != nil {
			return FederatedBeginInput{}, err
		}
	} else if input.Purpose != "" || input.ResourceID != "" {
		return FederatedBeginInput{}, problem.Invalid("purpose", "This flow has no recent-authentication purpose.")
	}
	return input, nil
}

func reauthenticatedAt(purpose string) string {
	if purpose == "mcp_executable_permit" {
		return "/mcp-servers"
	}
	if purpose == "agent_delegation" {
		return "/agents/grants"
	}
	return "/settings/profile"
}

func ReauthenticatedLocation(purpose, resourceID string) string {
	location := reauthenticatedAt(purpose) + "?reauthenticated=" + url.QueryEscape(purpose)
	if resourceID != "" {
		location += "&resource_id=" + url.QueryEscape(resourceID)
	}
	return location
}

func AuthenticateFlowSession(s *access.Server, r *http.Request, tx pgx.Tx, expectedUserID, expectedSessionID, mismatchCode, mismatchMsg string) (authz.Principal, error) {
	p, err := s.Authenticate(r, tx)
	if err != nil {
		return authz.Principal{}, err
	}
	if err = p.Authorize(authz.Self); err != nil {
		return authz.Principal{}, err
	}
	if p.ID != expectedUserID || p.SessionID != expectedSessionID {
		return authz.Principal{}, problem.Fail(403, mismatchCode, mismatchMsg)
	}
	return p, nil
}

func SyncFederatedAuthority(r *http.Request, tx pgx.Tx, userID, mapped, source string) (changed, allowed bool, err error) {
	var management, role string
	var authorized bool
	err = tx.QueryRow(r.Context(), "SELECT role_management,role,oidc_authorized FROM olp.users WHERE id=$1", userID).Scan(&management, &role, &authorized)
	if err != nil {
		return false, false, err
	}
	if management != source {
		return false, true, nil
	}
	allowed = mapped != ""
	if allowed == authorized && (!allowed || mapped == role) {
		return false, allowed, nil
	}
	effectiveRole := mapped
	if !allowed {
		effectiveRole = role
	}
	if _, err = tx.Exec(r.Context(), "UPDATE olp.users SET role=$2,oidc_authorized=$3,etag=$4,updated_at=now() WHERE id=$1", userID, effectiveRole, allowed, ids.New()); err != nil {
		return false, false, err
	}
	if _, err = tx.Exec(r.Context(), "DELETE FROM olp.sessions WHERE user_id=$1", userID); err != nil {
		return false, false, err
	}
	if !allowed || effectiveRole != "owner" {
		if err = RetireIssuedInvitations(r.Context(), tx, r, userID, authz.System, ""); err != nil {
			return false, false, err
		}
	}
	if _, err = database.AdvanceAuthority(r.Context(), tx); err != nil {
		return false, false, err
	}
	err = access.Audit(r.Context(), tx, r, authz.System, "user.role_sync_"+source, "user", userID, "success")
	return true, allowed, err
}

func NonNilRoleMappings(entries []RoleMapping) []RoleMapping {
	if entries == nil {
		return []RoleMapping{}
	}
	return entries
}
