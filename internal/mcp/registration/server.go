package registration

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type Server struct {
	executables      *Executables
	access           *access.Server
	egress           *egress.Policy
	secrets          secrets.SecretStore
	runtimePublisher func(context.Context, pgx.Tx, string) error
	dialer           upstream.Dial
}

func New(a *access.Server, policy *egress.Policy, executables *Executables, store secrets.SecretStore, publish func(context.Context, pgx.Tx, string) error) *Server {
	return &Server{executables: executables, access: a, egress: policy, secrets: store, runtimePublisher: publish}
}

func (s *Server) Toolset(ctx context.Context, id string) (string, routing.MCPToolsetTool, error) {
	server, err := Load(ctx, s.access.Pool, id, false)
	if err != nil {
		return "", routing.MCPToolsetTool{}, err
	}
	return server.ProjectID, routing.MCPToolsetTool{ServerID: id, Endpoint: server.Endpoint, OAuth: server.OAuth}, nil
}

type Definition struct {
	EntraClientSecretID  *string                    `json:"-"`
	Delegation           *routing.MCPDelegation     `json:"delegation"`
	DelegationKeyID      *string                    `json:"-"`
	Stdio                *routing.MCPStdioBinding   `json:"stdio,omitempty"`
	OpenAPI              *routing.MCPOpenAPIBinding `json:"openapi,omitempty"`
	OAuth                *routing.MCPOAuth          `json:"oauth"`
	ID                   string                     `json:"id"`
	ProjectID            string                     `json:"project_id"`
	Name                 string                     `json:"name"`
	Transport            string                     `json:"transport"`
	Endpoint             string                     `json:"endpoint"`
	Enabled              bool                       `json:"enabled"`
	HasCredential        bool                       `json:"has_credential"`
	ETag                 string                     `json:"etag"`
	RevisionID           string                     `json:"revision_id"`
	Revision             int64                      `json:"revision"`
	Catalog              *upstream.Catalog          `json:"catalog"`
	CertifiedAt          time.Time                  `json:"certified_at"`
	RetiredAt            *time.Time                 `json:"retired_at"`
	UnitPrice            *string                    `json:"unit_price"`
	ToolPrices           map[string]string          `json:"tool_prices"`
	CallsPerMinute       int64                      `json:"calls_per_minute"`
	MaxConcurrency       int64                      `json:"max_concurrency"`
	PerKeyCallsPerMinute int64                      `json:"per_key_calls_per_minute"`
	PerKeyMaxConcurrency int64                      `json:"per_key_max_concurrency"`
	CredentialID         *string                    `json:"-"`
}
type Input struct {
	EntraClientSecret    *string                    `json:"entra_client_secret,omitempty"`
	Delegation           *routing.MCPDelegation     `json:"delegation"`
	DelegationPrivateKey *string                    `json:"delegation_private_key,omitempty"`
	Stdio                *routing.MCPStdioBinding   `json:"stdio,omitempty"`
	OpenAPI              *OpenAPIInput              `json:"openapi,omitempty"`
	OAuth                *routing.MCPOAuth          `json:"oauth"`
	present              map[string]json.RawMessage `json:"-"`
	ProjectID            *string                    `json:"project_id,omitempty"`
	Name                 string                     `json:"name"`
	Transport            string                     `json:"transport,omitempty"`
	Endpoint             string                     `json:"endpoint"`
	Enabled              *bool                      `json:"enabled"`
	Credential           json.RawMessage            `json:"credential,omitempty"`
	UnitPrice            *string                    `json:"unit_price"`
	ToolPrices           map[string]string          `json:"tool_prices,omitempty"`
	CallsPerMinute       *int64                     `json:"calls_per_minute"`
	MaxConcurrency       *int64                     `json:"max_concurrency"`
	PerKeyCallsPerMinute *int64                     `json:"per_key_calls_per_minute"`
	PerKeyMaxConcurrency *int64                     `json:"per_key_max_concurrency"`
}

func (in *Input) UnmarshalJSON(data []byte) error {
	type inputJSON Input
	var decoded inputJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	decoded.present = raw
	*in = Input(decoded)
	return nil
}

func (in Input) Present(field string) bool {
	_, present := in.present[field]
	return present
}

func (s *Server) Register(mux *http.ServeMux) {
	s.registerExecutables(mux)
	a := s.access
	a.Route(mux, "GET /api/v1/mcp-servers", s.list)
	a.Route(mux, "GET /api/v1/mcp-servers/catalog", s.listCatalog)
	a.Route(mux, "POST /api/v1/mcp-servers", s.create, access.MaxBody(8<<20), access.Deadline(20*time.Second))
	a.Route(mux, "POST /api/v1/mcp-servers/openapi-preview", s.previewOpenAPISpec, access.MaxBody(8<<20), access.Deadline(20*time.Second))
	a.Route(mux, "GET /api/v1/mcp-servers/{server_id}", s.get)
	a.Route(mux, "GET /api/v1/mcp-servers/{server_id}/revisions/{revision_id}", s.revision)
	a.Route(mux, "PUT /api/v1/mcp-servers/{server_id}", s.update, access.MaxBody(8<<20), access.Deadline(20*time.Second))
	a.Route(mux, "POST /api/v1/mcp-servers/{server_id}/catalog-preview", s.previewCatalog, access.Deadline(20*time.Second))
	a.Route(mux, "POST /api/v1/mcp-servers/{server_id}/catalog-approval", s.approveCatalog, access.Deadline(20*time.Second))
	a.Route(mux, "POST /api/v1/mcp-servers/{server_id}/tool-tests", s.testTool, access.Deadline(20*time.Second))
	a.Route(mux, "DELETE /api/v1/mcp-servers/{server_id}", s.retire)
}
func (s *Server) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.access.Pool.Query(r.Context(), "SELECT "+summaryColumns+joined+" WHERE s.retired_at IS NULL AND s.id<$1 AND ($2 OR s.project_id=ANY($3::uuid[])) ORDER BY s.id DESC LIMIT $4", page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := pgx.CollectRows(rows, scanSummary)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item serverSummary) string { return item.ID }), nil
}
func (s *Server) loadAuthorized(ctx context.Context, p authz.Principal, id string, need authz.Need) (*Definition, error) {
	d, err := Load(ctx, s.access.Pool, id, false)
	if err != nil {
		return nil, err
	}
	if err := p.Project(&d.ProjectID, need); err != nil {
		return nil, err
	}
	return d, nil
}

func (s *Server) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := s.loadAuthorized(r.Context(), p, id, authz.View)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(d, d.ETag), nil
}

type revisionResponse struct {
	Delegation           *routing.MCPDelegation     `json:"delegation"`
	Stdio                *routing.MCPStdioBinding   `json:"stdio"`
	OpenAPI              *routing.MCPOpenAPIBinding `json:"openapi,omitempty"`
	OAuth                *routing.MCPOAuth          `json:"oauth"`
	ID                   string                     `json:"id"`
	ServerID             string                     `json:"server_id"`
	Revision             int64                      `json:"revision"`
	Endpoint             string                     `json:"endpoint"`
	Catalog              upstream.Catalog           `json:"catalog"`
	CertifiedAt          time.Time                  `json:"certified_at"`
	UnitPrice            *string                    `json:"unit_price"`
	ToolPrices           map[string]string          `json:"tool_prices"`
	CallsPerMinute       int64                      `json:"calls_per_minute"`
	MaxConcurrency       int64                      `json:"max_concurrency"`
	PerKeyCallsPerMinute int64                      `json:"per_key_calls_per_minute"`
	PerKeyMaxConcurrency int64                      `json:"per_key_max_concurrency"`
}

func (s *Server) revision(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	revision, err := httpkit.IDParam(r, "revision_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := s.loadAuthorized(r.Context(), p, id, authz.View)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var version int64
	catalog := upstream.Catalog{}
	var endpoint string
	var certified time.Time
	var unitPrice *string
	var oauth *routing.MCPOAuth
	var delegation *routing.MCPDelegation
	var stdio *routing.MCPStdioBinding
	var openAPI *routing.MCPOpenAPIBinding
	toolPrices := map[string]string{}
	err = s.access.Pool.QueryRow(r.Context(), "SELECT revision,endpoint,protocol_version,tools,digest,certified_at,unit_price::text,tool_prices,oauth,stdio,delegation,openapi FROM olp.mcp_server_revisions WHERE server_id=$1 AND id=$2", id, revision).Scan(&version, &endpoint, &catalog.Protocol, &catalog.Tools, &catalog.Digest, &certified, &unitPrice, &toolPrices, &oauth, &stdio, &delegation, &openAPI)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if toolPrices == nil {
		toolPrices = map[string]string{}
	}
	return httpkit.Detail(revisionResponse{Delegation: delegation, Stdio: stdio, OpenAPI: openAPI, OAuth: oauth, ID: revision, ServerID: id, Revision: version, Endpoint: endpoint, Catalog: catalog, CertifiedAt: certified, UnitPrice: unitPrice, ToolPrices: toolPrices, CallsPerMinute: d.CallsPerMinute, MaxConcurrency: d.MaxConcurrency, PerKeyCallsPerMinute: d.PerKeyCallsPerMinute, PerKeyMaxConcurrency: d.PerKeyMaxConcurrency}, revision), nil
}
func supportedTransport(t routing.MCPTransport) bool {
	return t == routing.MCPStreamableHTTP || t == routing.MCPStdio || t == routing.MCPOpenAPI
}

func (s *Server) create(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return s.write(r, p, "")
}
func (s *Server) update(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.write(r, p, id)
}
func (s *Server) retire(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ctx := r.Context()
	return access.Remove(s.access, r, access.ProjectRow("mcp_servers", id).Authority().Publish(), id, func(tx pgx.Tx, principal authz.Principal) (*Definition, error) {
		return s.loadForWrite(ctx, tx, principal, Input{}, id)
	}, func(tx pgx.Tx, principal authz.Principal, current *Definition) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if current.RetiredAt != nil {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "mcp_server_retired", "Create a new registration instead of changing retained history.")
		}
		change := registrationChange{id: current.ID, etag: ids.New(), action: "mcp_server.retire"}
		if _, err := tx.Exec(ctx, "UPDATE olp.mcp_servers SET enabled=false,retired_at=now(),credential_id=NULL,delegation_key_id=NULL,entra_client_secret_id=NULL,etag=$2 WHERE id=$1", change.id, change.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := s.publishChange(ctx, tx, principal, change, current, Replaced{Credential: true, Delegation: true, EntraClient: true}, true)
		return reply, access.Event{Action: change.action, Resource: "mcp_server", ID: change.id, Project: &current.ProjectID}, err
	})
}

func (s *Server) preflight(r *http.Request, in Input, id string) (*Definition, *httpkit.Reply, error) {
	d, replayed, err := access.Preflight(s.access, r, serverPlan(id, in), in, func(tx pgx.Tx, p authz.Principal) (*Definition, error) {
		if id == "" && (in.ProjectID == nil || !supportedTransport(routing.MCPTransport(in.Transport))) {
			return nil, problem.Invalid("project_id", "Choose an owning project and a supported MCP transport.")
		}
		return s.loadForWrite(r.Context(), tx, p, in, id)
	})
	if err != nil || replayed != nil || d == nil {
		return d, replayed, err
	}
	if err = httpkit.Match(r, d.ETag); err != nil {
		return nil, nil, err
	}
	if d.RetiredAt != nil {
		return nil, nil, problem.Fail(409, "mcp_server_retired", "Create a new registration instead of changing retained history.")
	}
	if in.Present("stdio") && !reflect.DeepEqual(in.Stdio, d.Stdio) {
		return nil, nil, problem.Invalid("stdio", "The executable binding is immutable.")
	}
	if in.Present("project_id") && ptr.Value(in.ProjectID) != d.ProjectID || in.Present("transport") && in.Transport != d.Transport {
		return nil, nil, problem.Invalid("project_id", "Project and transport are immutable.")
	}
	return d, nil, nil
}
func definitionTransport(in Input, previous *Definition) routing.MCPTransport {
	if previous != nil {
		return routing.MCPTransport(previous.Transport)
	}
	return routing.MCPTransport(in.Transport)
}

func inheritedInputField[T any](in Input, field string, supplied, current T) T {
	if in.Present(field) {
		return supplied
	}
	return current
}

func mergeAbsentPricingAndLimits(in Input, previous *Definition) Input {
	limit := func(field string, value *int64, current, fallback int64) *int64 {
		if !in.Present(field) {
			return &current
		}
		if value == nil {
			return &fallback
		}
		return value
	}
	return Input{
		Delegation:           inheritedInputField(in, "delegation", in.Delegation, previous.Delegation).Clone(),
		OAuth:                inheritedInputField(in, "oauth", in.OAuth, previous.OAuth).Clone(),
		UnitPrice:            ptr.Clone(inheritedInputField(in, "unit_price", in.UnitPrice, previous.UnitPrice)),
		ToolPrices:           ptr.NonNilMap(maps.Clone(inheritedInputField(in, "tool_prices", in.ToolPrices, previous.ToolPrices))),
		CallsPerMinute:       limit("calls_per_minute", in.CallsPerMinute, previous.CallsPerMinute, routing.DefaultToolCallsPerMinute),
		MaxConcurrency:       limit("max_concurrency", in.MaxConcurrency, previous.MaxConcurrency, routing.DefaultToolMaxConcurrency),
		PerKeyCallsPerMinute: limit("per_key_calls_per_minute", in.PerKeyCallsPerMinute, previous.PerKeyCallsPerMinute, routing.DefaultToolCallsPerMinute),
		PerKeyMaxConcurrency: limit("per_key_max_concurrency", in.PerKeyMaxConcurrency, previous.PerKeyMaxConcurrency, routing.DefaultToolMaxConcurrency),
		DelegationPrivateKey: in.DelegationPrivateKey,
		EntraClientSecret:    in.EntraClientSecret,
		Stdio:                inheritedInputField(in, "stdio", in.Stdio, previous.Stdio),
		OpenAPI:              in.OpenAPI.Clone(),
		present:              in.present,
		ProjectID:            in.ProjectID,
		Name:                 inheritedInputField(in, "name", in.Name, previous.Name),
		Transport:            inheritedInputField(in, "transport", in.Transport, previous.Transport),
		Endpoint:             inheritedInputField(in, "endpoint", in.Endpoint, previous.Endpoint),
		Enabled:              inheritedInputField(in, "enabled", in.Enabled, new(previous.Enabled)),
		Credential:           in.Credential,
	}
}

func samePrice(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func limitsOnlyUpdate(in Input, previous *Definition) bool {
	if previous == nil || in.Enabled == nil || in.OpenAPI != nil {
		return false
	}
	if in.Name != previous.Name || in.Endpoint != previous.Endpoint || *in.Enabled != previous.Enabled {
		return false
	}
	if !reflect.DeepEqual(in.Delegation, previous.Delegation) || in.DelegationPrivateKey != nil || in.EntraClientSecret != nil || !reflect.DeepEqual(in.OAuth, previous.OAuth) || len(in.Credential) != 0 || !samePrice(in.UnitPrice, previous.UnitPrice) {
		return false
	}
	if !maps.Equal(in.ToolPrices, previous.ToolPrices) {
		return false
	}
	effective := routing.EffectiveToolLimits(
		ptr.Or(in.CallsPerMinute, routing.DefaultToolCallsPerMinute),
		ptr.Or(in.MaxConcurrency, routing.DefaultToolMaxConcurrency),
		ptr.Or(in.PerKeyCallsPerMinute, routing.DefaultToolCallsPerMinute),
		ptr.Or(in.PerKeyMaxConcurrency, routing.DefaultToolMaxConcurrency))
	return effective != routing.EffectiveToolLimits(previous.CallsPerMinute, previous.MaxConcurrency, previous.PerKeyCallsPerMinute, previous.PerKeyMaxConcurrency)
}

func (s *Server) write(r *http.Request, _ authz.Principal, id string) (httpkit.Reply, error) {
	in, err := s.prepareWrite(r, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	previous, replayed, err := s.preflight(r, in, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if replayed != nil {
		return *replayed, nil
	}
	if definitionTransport(in, previous) == routing.MCPStdio && (in.Endpoint != "" || in.OAuth != nil || len(in.Credential) != 0 || !definitionStdio(in, previous).Valid()) {
		return httpkit.Reply{}, problem.Invalid("stdio", "Use only the immutable approved executable binding for stdio.")
	}
	limitsOnly := limitsOnlyUpdate(in, previous)
	material, err := secrets.ParseBearer(in.Credential)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("credential", err.Error())
	}
	defer clear(material)

	// A resolved spec URL can differ from the submitted endpoint. Keep the
	// idempotency input identical to preflight, before remote discovery.
	requestInput := in
	catalog := SavedCatalog(previous)
	var openAPIBinding *routing.MCPOpenAPIBinding
	if previous != nil {
		openAPIBinding = previous.OpenAPI.Clone()
	}
	if definitionTransport(in, previous) == routing.MCPOpenAPI {
		effectiveCredential := material
		if len(in.Credential) == 0 && previous != nil && previous.CredentialID != nil {
			stored, credErr := s.storedCredential(r.Context(), previous)
			if credErr != nil {
				return httpkit.Reply{}, credErr
			}
			defer clear(stored)
			effectiveCredential = stored
		}
		endpoint, compiledBinding, certifiedCatalog, compileErr := s.compileOpenAPIForWrite(r.Context(), in, previous, effectiveCredential)
		if compileErr != nil {
			return httpkit.Reply{}, compileErr
		}
		in.Endpoint = endpoint
		openAPIBinding = compiledBinding
		catalog = certifiedCatalog
	}

	return access.Mutate(s.access, r, serverPlan(id, in).Authority().Publish(), requestInput, func(tx pgx.Tx, principal authz.Principal) (*Definition, error) {
		return s.loadForWrite(r.Context(), tx, principal, in, id)
	}, func(tx pgx.Tx, principal authz.Principal, current *Definition) (httpkit.Reply, access.Event, error) {
		if current != nil {
			if err := httpkit.Match(r, current.ETag); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if current.ETag != previous.ETag {
				return httpkit.Reply{}, access.Event{}, problem.Fail(412, "etag_mismatch", "The MCP registration changed during the update.")
			}
		}
		change, err := s.saveChange(r.Context(), tx, principal.UserID(), in, current, catalog, openAPIBinding, material, limitsOnly)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		project := in.ProjectID
		if current != nil {
			project = &current.ProjectID
		}
		reply, err := s.publishChange(r.Context(), tx, principal, change, current, replacedBy(in), false)
		return reply, access.Event{Action: change.action, Resource: "mcp_server", ID: change.id, Project: project}, err
	})
}

func (s *Server) publishChange(ctx context.Context, tx pgx.Tx, principal authz.Principal, change registrationChange, current *Definition, replaced Replaced, retire bool) (httpkit.Reply, error) {
	if err := DeleteReplacedCredentials(ctx, tx, current, replaced); err != nil {
		return httpkit.Reply{}, err
	}
	reply, err := changeReply(ctx, tx, change, retire, current == nil)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := release.AdvanceAuthority(ctx, tx); err != nil {
		return httpkit.Reply{}, err
	}
	if s.runtimePublisher == nil {
		return reply, nil
	}
	return reply, s.runtimePublisher(ctx, tx, principal.UserID())
}

func definitionStdio(in Input, previous *Definition) *routing.MCPStdioBinding {
	if previous != nil {
		return previous.Stdio.Clone()
	}
	return in.Stdio.Clone()
}

func serverPlan(id string, in Input) access.WritePlan {
	if id == "" {
		return access.Named("mcp_servers", in.ProjectID, in.Name)
	}
	return access.ProjectRow("mcp_servers", id)
}
