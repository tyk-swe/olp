package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	kind       = contract.ConfigurationPlanItemKindMcpServer
	maxServers = registration.MaxServers
)

type Server struct {
	Project       string
	Name          string
	Transport     Transport
	Enabled       bool
	CatalogDigest string
	UnitPrice     *string
	ToolPrices    map[string]string
	Limits        routing.ToolLimits
}

type Transport interface{ transport() }

type Stdio struct{ Binding routing.MCPStdioBinding }

type HTTP struct {
	OpenAPI    bool
	Endpoint   string
	OAuth      *routing.MCPOAuth
	Delegation *routing.MCPDelegation
	Bearer     *promotion.Ref
}

func (Stdio) transport() {}
func (HTTP) transport()  {}

type key [2]string

type wire struct {
	transport  routing.MCPTransport
	endpoint   string
	stdio      *routing.MCPStdioBinding
	oauth      *routing.MCPOAuth
	delegation *routing.MCPDelegation
	bearer     *promotion.Ref
}

func Parse(document contract.ConfigurationDocument, policy *egress.Policy) ([]Server, error) {
	entries := ptr.Value(document.McpServers)
	if len(entries) > maxServers {
		return nil, problem.Invalid("mcp_servers", "Declare at most 1024 MCP servers.")
	}
	seen := make(map[key]struct{}, len(entries))
	servers := make([]Server, len(entries))
	for i, entry := range entries {
		identity := keyOf(entry.Project, entry.Name)
		_, duplicate := seen[identity]
		seen[identity] = struct{}{}
		parsed, err := parseEntry(entry, identity, duplicate, policy)
		if err != nil {
			return nil, err
		}
		servers[i] = parsed
	}
	return slices.SortedFunc(slices.Values(servers), byKey), nil
}

func parseEntry(entry contract.ConfigurationMCPServer, identity key, duplicate bool, policy *egress.Policy) (Server, error) {
	if !promotion.ValidLabel(strings.TrimSpace(entry.Project)) || duplicate ||
		!routing.MCPTransport(entry.Transport).Valid() || !certifiedDigest(entry.CatalogDigest) {
		return Server{}, problem.Invalid("mcp_servers", "Use unique project/name pairs, a supported MCP transport and a certified catalog digest.")
	}
	stdio, err := promotion.ConvertPresent[routing.MCPStdioBinding](entry.Stdio)
	if err != nil {
		return Server{}, err
	}
	delegation, err := promotion.ConvertPresent[routing.MCPDelegation](entry.Delegation)
	if err != nil {
		return Server{}, err
	}
	oauth, err := promotion.ConvertPresent[routing.MCPOAuth](entry.Oauth)
	if err != nil {
		return Server{}, err
	}
	prepared, err := registration.Prepare(registration.Input{
		Delegation: delegation, OAuth: oauth, Stdio: stdio,
		Name: strings.TrimSpace(entry.Name), Transport: string(entry.Transport), Endpoint: ptr.Value(entry.Endpoint), Enabled: &entry.Enabled,
		UnitPrice: httpkit.Pointer(entry.UnitPrice), ToolPrices: ptr.Value(entry.ToolPrices),
		CallsPerMinute: widen(entry.CallsPerMinute), MaxConcurrency: widen(entry.MaxConcurrency),
		PerKeyCallsPerMinute: widen(entry.PerKeyCallsPerMinute), PerKeyMaxConcurrency: widen(entry.PerKeyMaxConcurrency),
	}, policy)
	if err != nil {
		return Server{}, err
	}
	if prepared.Stdio != nil && entry.CredentialRef != nil {
		return Server{}, problem.Invalid("stdio", "Pin an installed executable and digest without HTTP credentials or endpoint.")
	}
	ref := refOf(identity)
	if entry.CredentialRef != nil && promotion.Ref(*entry.CredentialRef) != ref {
		return Server{}, problem.Invalid("mcp_servers.credential_ref", "Use the deterministic exported MCP credential reference.")
	}
	return Server{
		Project: strings.TrimSpace(entry.Project), Name: prepared.Name, Enabled: entry.Enabled, CatalogDigest: entry.CatalogDigest,
		Transport: transportOf(wire{
			transport: routing.MCPTransport(prepared.Transport), endpoint: prepared.Endpoint, stdio: prepared.Stdio,
			oauth: prepared.OAuth, delegation: prepared.Delegation, bearer: bearerOf(entry.CredentialRef != nil, ref),
		}),
		UnitPrice: prepared.UnitPrice, ToolPrices: ptr.NonNilMap(prepared.ToolPrices),
		Limits: routing.ToolLimits{
			CallsPerMinute:       ptr.Or(prepared.CallsPerMinute, routing.DefaultToolCallsPerMinute),
			MaxConcurrency:       ptr.Or(prepared.MaxConcurrency, routing.DefaultToolMaxConcurrency),
			PerKeyCallsPerMinute: ptr.Or(prepared.PerKeyCallsPerMinute, routing.DefaultToolCallsPerMinute),
			PerKeyMaxConcurrency: ptr.Or(prepared.PerKeyMaxConcurrency, routing.DefaultToolMaxConcurrency),
		},
	}, nil
}

func Read(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]Server, error) {
	active, err := registration.ListActive(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.TryMap(active, func(definition registration.Definition) (Server, error) {
		name, ok := directory.Name(definition.ProjectID)
		if !ok {
			return Server{}, fmt.Errorf("mcp server %s belongs to an unknown project", definition.ID)
		}
		return fromDefinition(definition, name), nil
	})
}

func fromDefinition(definition registration.Definition, projectName string) Server {
	ref := refOf(keyOf(projectName, definition.Name))
	return Server{
		Project: projectName, Name: definition.Name, Enabled: definition.Enabled, CatalogDigest: definition.Catalog.Digest,
		Transport: transportOf(wire{
			transport: routing.MCPTransport(definition.Transport), endpoint: definition.Endpoint, stdio: definition.Stdio,
			oauth: definition.OAuth, delegation: definition.Delegation, bearer: bearerOf(definition.HasCredential, ref),
		}),
		UnitPrice: definition.UnitPrice, ToolPrices: ptr.NonNilMap(definition.ToolPrices),
		Limits: routing.ToolLimits{
			CallsPerMinute: definition.CallsPerMinute, MaxConcurrency: definition.MaxConcurrency,
			PerKeyCallsPerMinute: definition.PerKeyCallsPerMinute, PerKeyMaxConcurrency: definition.PerKeyMaxConcurrency,
		},
	}
}

func Render(servers []Server) (*[]contract.ConfigurationMCPServer, error) {
	rendered, err := promotion.TryMap(slices.SortedFunc(slices.Values(servers), byKey), renderServer)
	if err != nil || len(rendered) == 0 {
		return nil, err
	}
	return &rendered, nil
}

func renderServer(server Server) (contract.ConfigurationMCPServer, error) {
	flat := flatten(server.Transport)
	stdio, err := promotion.ConvertNullable[contract.MCPStdioBinding](flat.stdio)
	if err != nil {
		return contract.ConfigurationMCPServer{}, err
	}
	oauth, err := promotion.ConvertNullable[contract.MCPOAuthConfiguration](flat.oauth)
	if err != nil {
		return contract.ConfigurationMCPServer{}, err
	}
	if configured, ok := promotion.Present(oauth); ok {
		configured.AuthorizationEndpoint = ptr.NonZero(ptr.Value(configured.AuthorizationEndpoint))
		configured.DeviceAuthorizationEndpoint = ptr.NonZero(ptr.Value(configured.DeviceAuthorizationEndpoint))
		oauth.Set(configured)
	}
	delegation, err := promotion.ConvertNullable[contract.MCPDelegationConfiguration](flat.delegation)
	if err != nil {
		return contract.ConfigurationMCPServer{}, err
	}
	var toolPrices *map[string]string
	if len(server.ToolPrices) > 0 {
		cloned := maps.Clone(server.ToolPrices)
		toolPrices = &cloned
	}
	return contract.ConfigurationMCPServer{
		Project:              server.Project,
		Name:                 server.Name,
		Transport:            contract.ConfigurationMCPServerTransport(flat.transport),
		Endpoint:             ptr.NonZero(flat.endpoint),
		Stdio:                stdio,
		Oauth:                oauth,
		Delegation:           delegation,
		CredentialRef:        (*string)(flat.bearer),
		Enabled:              server.Enabled,
		CatalogDigest:        server.CatalogDigest,
		UnitPrice:            httpkit.Nullable(server.UnitPrice),
		ToolPrices:           toolPrices,
		CallsPerMinute:       narrow(server.Limits.CallsPerMinute),
		MaxConcurrency:       narrow(server.Limits.MaxConcurrency),
		PerKeyCallsPerMinute: narrow(server.Limits.PerKeyCallsPerMinute),
		PerKeyMaxConcurrency: narrow(server.Limits.PerKeyMaxConcurrency),
	}, nil
}

func transportOf(flat wire) Transport {
	if flat.transport == routing.MCPStdio {
		return Stdio{Binding: ptr.Value(flat.stdio)}
	}
	return HTTP{OpenAPI: flat.transport == routing.MCPOpenAPI, Endpoint: flat.endpoint, OAuth: flat.oauth, Delegation: flat.delegation, Bearer: flat.bearer}
}

func flatten(transport Transport) wire {
	switch transport := transport.(type) {
	case Stdio:
		return wire{transport: routing.MCPStdio, stdio: &transport.Binding}
	case HTTP:
		kind := routing.MCPStreamableHTTP
		if transport.OpenAPI {
			kind = routing.MCPOpenAPI
		}
		return wire{transport: kind, endpoint: transport.Endpoint, oauth: transport.OAuth, delegation: transport.Delegation, bearer: transport.Bearer}
	}
	return wire{}
}

func current(active []registration.Definition, directory promotion.Directory, server Server) *registration.Definition {
	projectID, ok := directory.ID(server.Project)
	if !ok {
		return nil
	}
	for _, definition := range active {
		if definition.ProjectID == projectID && strings.EqualFold(definition.Name, server.Name) {
			return &definition
		}
	}
	return nil
}

func find(ctx context.Context, tx pgx.Tx, projectID string, server Server) (*registration.Definition, error) {
	definition, err := registration.FindActive(ctx, tx, projectID, server.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return definition, err
}

func certifiedDigest(digest string) bool {
	decoded, err := hex.DecodeString(digest)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(digest) == digest
}

func keyOf(project, name string) key {
	return key{strings.ToLower(strings.TrimSpace(project)), strings.ToLower(strings.TrimSpace(name))}
}

func (s Server) key() key { return keyOf(s.Project, s.Name) }

func byKey(a, b Server) int {
	return cmp.Or(cmp.Compare(a.key()[0], b.key()[0]), cmp.Compare(a.key()[1], b.key()[1]))
}

func refOf(identity key) promotion.Ref {
	return promotion.DerivedRef("mcp", identity[:]...)
}

func bearerOf(bound bool, ref promotion.Ref) *promotion.Ref {
	if !bound {
		return nil
	}
	return &ref
}

func widen(value *int) *int64 {
	if value == nil {
		return nil
	}
	wide := int64(*value)
	return &wide
}

func narrow(value int64) *int {
	short := int(value)
	return &short
}
