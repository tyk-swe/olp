package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/openapi"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

// requestMapping contains the REST dispatch fields covered by the catalog
// digest. Keep the schemas in the tool diff and never include credentials.
type requestMapping struct {
	OperationID   string                        `json:"operation_id,omitempty"`
	Method        string                        `json:"method"`
	Path          string                        `json:"path"`
	Parameters    []routing.MCPOpenAPIParameter `json:"parameters,omitempty"`
	BodyMediaType string                        `json:"body_media_type,omitempty"`
	BodyProperty  string                        `json:"body_property,omitempty"`
	BodyIsRoot    bool                          `json:"body_is_root,omitempty"`
}

type mappingChange struct {
	ToolName   string          `json:"tool_name"`
	Saved      *requestMapping `json:"saved,omitempty"`
	Discovered *requestMapping `json:"discovered,omitempty"`
}

type modifiedTool struct {
	Name                  string          `json:"name"`
	ChangedFields         []string        `json:"changed_fields"`
	SavedDescription      string          `json:"saved_description"`
	DiscoveredDescription string          `json:"discovered_description"`
	SavedInputSchema      json.RawMessage `json:"saved_input_schema"`
	DiscoveredInputSchema json.RawMessage `json:"discovered_input_schema"`
}

type toolsetReference struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	RevisionID string   `json:"revision_id"`
	Tools      []string `json:"tools"`
}

type catalogPreview struct {
	MappingChanges     []mappingChange    `json:"mapping_changes,omitempty"`
	ServerID           string             `json:"server_id"`
	ETag               string             `json:"etag"`
	RevisionID         string             `json:"revision_id"`
	SavedProtocol      string             `json:"saved_protocol_version"`
	SavedDigest        string             `json:"saved_digest"`
	DiscoveredProtocol string             `json:"discovered_protocol_version"`
	DiscoveredDigest   string             `json:"discovered_digest"`
	Added              []routing.MCPTool  `json:"added"`
	Removed            []routing.MCPTool  `json:"removed"`
	Modified           []modifiedTool     `json:"modified"`
	Toolsets           []toolsetReference `json:"toolsets"`
	Revision           int64              `json:"revision"`
}

type catalogApproval struct {
	ProtocolVersion string `json:"protocol_version"`
	Digest          string `json:"digest"`
}

func (a catalogApproval) validate() error {
	if a.ProtocolVersion == "" {
		return problem.Invalid("protocol_version", "Supply the protocol version from the reviewed catalog preview.")
	}
	if !ids.ValidToolCatalogDigest(a.Digest) {
		return problem.Invalid("digest", "Supply the catalog digest from the reviewed catalog preview.")
	}
	return nil
}

func cloneTool(tool routing.MCPTool) routing.MCPTool {
	return routing.MCPTool{Name: tool.Name, Description: tool.Description, InputSchema: slices.Clone(tool.InputSchema)}
}

func jsonEqual(left, right json.RawMessage) bool {
	leftValue, leftErr := jsonschema.UnmarshalJSON(bytes.NewReader(left))
	rightValue, rightErr := jsonschema.UnmarshalJSON(bytes.NewReader(right))
	if leftErr != nil || rightErr != nil {
		return bytes.Equal(left, right)
	}
	return reflect.DeepEqual(leftValue, rightValue) || (&jsonschema.Schema{Const: &leftValue}).Validate(rightValue) == nil
}

func toolsByName(tools []routing.MCPTool) map[string]routing.MCPTool {
	return maps.Collect(func(yield func(string, routing.MCPTool) bool) {
		for _, tool := range tools {
			if !yield(tool.Name, tool) {
				return
			}
		}
	})
}

func missingTools(tools []routing.MCPTool, present map[string]routing.MCPTool) []routing.MCPTool {
	return slices.AppendSeq([]routing.MCPTool{}, func(yield func(routing.MCPTool) bool) {
		for _, tool := range tools {
			if _, found := present[tool.Name]; !found && !yield(cloneTool(tool)) {
				return
			}
		}
	})
}

func changedFields(saved, discovered routing.MCPTool) []string {
	fields := []string{}
	if saved.Description != discovered.Description {
		fields = append(fields, "description")
	}
	if !jsonEqual(saved.InputSchema, discovered.InputSchema) {
		fields = append(fields, "input_schema")
	}
	return fields
}

func requestMappings(binding *routing.MCPOpenAPIBinding) map[string]*requestMapping {
	if binding == nil {
		return nil
	}
	mappings := make(map[string]*requestMapping, len(binding.Operations))
	for _, op := range binding.Operations {
		mappings[op.ToolName] = &requestMapping{
			OperationID: op.OperationID, Method: op.Method, Path: op.Path,
			Parameters:    append([]routing.MCPOpenAPIParameter(nil), op.Parameters...),
			BodyMediaType: op.BodyMediaType, BodyProperty: op.BodyProperty, BodyIsRoot: op.BodyIsRoot,
		}
	}
	return mappings
}

func diffMappings(saved, discovered *routing.MCPOpenAPIBinding) []mappingChange {
	if saved == nil && discovered == nil {
		return nil
	}
	before, after := requestMappings(saved), requestMappings(discovered)
	names := slices.AppendSeq(slices.Collect(maps.Keys(before)), maps.Keys(after))
	slices.Sort(names)
	var changes []mappingChange
	for _, name := range slices.Compact(names) {
		if !reflect.DeepEqual(before[name], after[name]) {
			changes = append(changes, mappingChange{ToolName: name, Saved: before[name], Discovered: after[name]})
		}
	}
	return changes
}

func modifiedTools(saved map[string]routing.MCPTool, discovered []routing.MCPTool, mappings []mappingChange) []modifiedTool {
	remapped := make(map[string]bool, len(mappings))
	for _, change := range mappings {
		remapped[change.ToolName] = true
	}
	return slices.AppendSeq([]modifiedTool{}, func(yield func(modifiedTool) bool) {
		for _, tool := range discovered {
			previous, found := saved[tool.Name]
			if !found {
				continue
			}
			fields := changedFields(previous, tool)
			if remapped[tool.Name] {
				fields = append(fields, "request_mapping")
			}
			if len(fields) != 0 && !yield(modifiedTool{
				Name: tool.Name, ChangedFields: fields,
				SavedDescription: previous.Description, DiscoveredDescription: tool.Description,
				SavedInputSchema: slices.Clone(previous.InputSchema), DiscoveredInputSchema: slices.Clone(tool.InputSchema),
			}) {
				return
			}
		}
	})
}

func diffCatalogs(saved, discovered []routing.MCPTool, mappings []mappingChange) ([]routing.MCPTool, []routing.MCPTool, []modifiedTool) {
	savedByName := toolsByName(saved)
	return missingTools(discovered, savedByName), missingTools(saved, toolsByName(discovered)), modifiedTools(savedByName, discovered, mappings)
}

func (s *Server) storedCredential(ctx context.Context, saved *Definition) ([]byte, error) {
	if saved.CredentialID == nil {
		return nil, nil
	}
	material, err := s.secrets.Keys.Read(ctx, s.access.Pool, s.secrets.Installation, *saved.CredentialID, secrets.MCPCredential)
	if err != nil {
		return nil, problem.Fail(422, "mcp_credential_unavailable", "The registered credential is unavailable.")
	}
	return material, nil
}

func (s *Server) discoverSaved(ctx context.Context, saved *Definition) (*upstream.Catalog, *routing.MCPOpenAPIBinding, string, error) {
	if s.egress == nil {
		return nil, nil, "", problem.Fail(503, "egress_policy_unavailable", "Certification requires provider egress policy.")
	}
	material, err := s.storedCredential(ctx, saved)
	if err != nil {
		return nil, nil, "", err
	}
	defer clear(material)

	endpoint := saved.Endpoint
	openAPI := saved.OpenAPI.Clone()
	if saved.Transport == string(routing.MCPOpenAPI) && openAPI != nil && openAPI.SpecURL != "" {
		compiled, compileErr := openapi.LoadAndCompile(ctx, s.egress, openapi.Options{
			SpecURL:         openAPI.SpecURL,
			BaseURL:         saved.Endpoint, // Catalog approval must never move credentials to a new origin.
			AllowOperations: openAPI.AllowOperations,
			BlockOperations: openAPI.BlockOperations,
			ToolOverrides:   openAPI.ToolOverrides,
			Credential:      material,
		})
		if compileErr != nil {
			return nil, nil, "", mapCompileError(compileErr)
		}
		endpoint = compiled.BaseURL
		openAPI = compiled.Binding
	}

	catalog, err := upstream.CertifyOptions(ctx, s.egress, endpoint, material, upstream.TransportOptions{
		Transport:   routing.MCPTransport(saved.Transport),
		Stdio:       saved.Stdio.Clone(),
		OpenAPI:     openAPI,
		Executables: s.executables,
	})
	if err != nil {
		return nil, nil, "", problem.Fail(422, "mcp_certification_failed", "The bounded MCP handshake or tool-schema certification failed.")
	}
	return catalog, openAPI, endpoint, nil
}

func (s *Server) referencingToolsets(ctx context.Context, p authz.Principal, saved *Definition) ([]toolsetReference, error) {
	rows, err := s.access.Pool.Query(ctx, "SELECT p.id::text,p.name,p.latest_revision_id::text,v.definition FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.id=p.latest_revision_id WHERE p.kind='toolset' AND NOT p.retired AND p.project_id=$1 AND ($2 OR p.project_id=ANY($3::uuid[])) ORDER BY p.name,p.id", saved.ProjectID, p.AllProjects, p.ProjectIDs())
	if err != nil {
		return nil, err
	}
	type published struct {
		definition         agent.Draft
		id, name, revision string
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (published, error) {
		var item published
		scanErr := row.Scan(&item.id, &item.name, &item.revision, &item.definition)
		return item, scanErr
	})
	if err != nil {
		return nil, err
	}
	return slices.AppendSeq([]toolsetReference{}, func(yield func(toolsetReference) bool) {
		for _, item := range items {
			tools := pinnedTools(item.definition, saved.ID)
			if len(tools) != 0 && !yield(toolsetReference{ID: item.id, Name: item.name, RevisionID: item.revision, Tools: tools}) {
				return
			}
		}
	}), nil
}

func pinnedTools(definition agent.Draft, serverID string) []string {
	if definition.Toolset == nil {
		return []string{}
	}
	return slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for _, tool := range definition.Toolset.Tools {
			if tool.ServerID == serverID && !yield(tool.Name) {
				return
			}
		}
	}))
}

func retired() error {
	return problem.Fail(409, "mcp_server_retired", "Create a new registration instead of changing retained history.")
}

func (s *Server) previewCatalog(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	saved, err := s.loadAuthorized(r.Context(), p, id, authz.Change)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if saved.RetiredAt != nil {
		return httpkit.Reply{}, retired()
	}
	catalog, discovered, _, err := s.discoverSaved(r.Context(), saved)
	if err != nil {
		return httpkit.Reply{}, err
	}
	mappings := diffMappings(saved.OpenAPI, discovered)
	added, removed, modified := diffCatalogs(saved.Catalog.Tools, catalog.Tools, mappings)
	toolsets, err := s.referencingToolsets(r.Context(), p, saved)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(catalogPreview{
		ServerID: saved.ID, ETag: saved.ETag, RevisionID: saved.RevisionID, Revision: saved.Revision,
		SavedProtocol: saved.Catalog.Protocol, SavedDigest: saved.Catalog.Digest,
		DiscoveredProtocol: catalog.Protocol, DiscoveredDigest: catalog.Digest,
		Added: added, Removed: removed, Modified: modified, MappingChanges: mappings, Toolsets: toolsets,
	}, saved.ETag), nil
}

func retainedToolPrices(prices map[string]string, catalog *upstream.Catalog) map[string]string {
	return maps.Collect(func(yield func(string, string) bool) {
		for _, tool := range catalog.Tools {
			if price, found := prices[tool.Name]; found && !yield(tool.Name, price) {
				return
			}
		}
	})
}

func catalogCandidate(current *Definition, catalog *upstream.Catalog, openAPI *routing.MCPOpenAPIBinding, endpoint string) Definition {
	if endpoint == "" {
		endpoint = current.Endpoint
	}
	return Definition{
		ProjectID: current.ProjectID, Name: current.Name, Endpoint: endpoint, Transport: current.Transport,
		Enabled: current.Enabled, Stdio: current.Stdio.Clone(), OpenAPI: openAPI.Clone(), Catalog: catalog,
		CredentialID: current.CredentialID, DelegationKeyID: current.DelegationKeyID, EntraClientSecretID: current.EntraClientSecretID,
		Delegation: current.Delegation.Clone(), OAuth: current.OAuth.Clone(),
		UnitPrice: ptr.Clone(current.UnitPrice), ToolPrices: retainedToolPrices(current.ToolPrices, catalog),
		CallsPerMinute: current.CallsPerMinute, MaxConcurrency: current.MaxConcurrency,
		PerKeyCallsPerMinute: current.PerKeyCallsPerMinute, PerKeyMaxConcurrency: current.PerKeyMaxConcurrency,
	}
}

func (s *Server) approveCatalog(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "server_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var in catalogApproval
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.validate(); err != nil {
		return httpkit.Reply{}, err
	}
	previous, replayed, err := access.Preflight(s.access, r, access.ProjectRow("mcp_servers", id), in, func(tx pgx.Tx, principal authz.Principal) (*Definition, error) {
		return s.loadForWrite(r.Context(), tx, principal, Input{}, id)
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	if replayed != nil {
		return *replayed, nil
	}
	if err := httpkit.Match(r, previous.ETag); err != nil {
		return httpkit.Reply{}, err
	}
	if previous.RetiredAt != nil {
		return httpkit.Reply{}, retired()
	}
	catalog, openAPI, endpoint, err := s.discoverSaved(r.Context(), previous)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if catalog.Protocol != in.ProtocolVersion || catalog.Digest != in.Digest {
		return httpkit.Reply{}, problem.Fail(409, "mcp_catalog_changed", "The live MCP catalog changed since it was reviewed. Preview it again before approving.")
	}
	if catalog.Protocol == previous.Catalog.Protocol && catalog.Digest == previous.Catalog.Digest {
		return httpkit.Detail(previous, previous.ETag), nil
	}
	return access.Mutate(s.access, r, access.ProjectRow("mcp_servers", id).Authority().Publish(), in, func(tx pgx.Tx, principal authz.Principal) (*Definition, error) {
		return s.loadForWrite(r.Context(), tx, principal, Input{}, id)
	}, func(tx pgx.Tx, principal authz.Principal, current *Definition) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		saved, saveErr := Save(r.Context(), tx, principal.UserID(), current, catalogCandidate(current, catalog, openAPI, endpoint))
		if saveErr != nil {
			return httpkit.Reply{}, access.Event{}, saveErr
		}
		change := registrationChange{id: saved.ID, etag: saved.ETag, action: "mcp_server.certify"}
		reply, publishErr := s.publishChange(r.Context(), tx, principal, change, current, Replaced{}, false)
		return reply, access.Event{Action: change.action, Resource: "mcp_server", ID: change.id, Project: &current.ProjectID}, publishErr
	})
}
