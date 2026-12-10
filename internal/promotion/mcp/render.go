package mcp

import (
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/routing"
)

type wire struct {
	transport  routing.MCPTransport
	endpoint   string
	stdio      *routing.MCPStdioBinding
	oauth      *routing.MCPOAuth
	delegation *routing.MCPDelegation
	bearer     *promotion.Ref
}

func transportOf(flat wire) Transport {
	if flat.transport == routing.MCPStdio {
		return Stdio{Binding: ptr.Value(flat.stdio)}
	}
	return HTTP{Endpoint: flat.endpoint, OAuth: flat.oauth, Delegation: flat.delegation, Bearer: flat.bearer}
}

func flatten(transport Transport) wire {
	switch transport := transport.(type) {
	case Stdio:
		return wire{transport: routing.MCPStdio, stdio: &transport.Binding}
	case HTTP:
		return wire{transport: routing.MCPStreamableHTTP, endpoint: transport.Endpoint, oauth: transport.OAuth, delegation: transport.Delegation, bearer: transport.Bearer}
	}
	return wire{}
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
		ToolPrices:           promotion.OptionalMap(maps.Clone(server.ToolPrices)),
		CallsPerMinute:       narrow(server.Limits.CallsPerMinute),
		MaxConcurrency:       narrow(server.Limits.MaxConcurrency),
		PerKeyCallsPerMinute: narrow(server.Limits.PerKeyCallsPerMinute),
		PerKeyMaxConcurrency: narrow(server.Limits.PerKeyMaxConcurrency),
	}, nil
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
