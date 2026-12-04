package codeforward

import (
	"cmp"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
)

type codeTarget struct {
	config   routing.Configuration
	adapter  codeadapter.Vendor
	endpoint codeadapter.Endpoint
}

func resolveCodeTarget(snapshot *routing.View, route codemode.Route, providerID string, inbound codeIngress, transport codeadapter.Transport) (codeTarget, error) {
	config, exists := snapshot.CodeConnection(route, providerID)
	if !exists {
		return codeTarget{}, codemode.Refuse(503, "code_connection_unpublished")
	}
	adapter, known := codeadapter.ForConnection(config.Kind, config.AuthMode, config.ProfileID)
	endpoint, served := codeadapter.RouteEndpoint(route, adapter, inbound.path)
	if !known || !served || !endpoint.Supports(transport) {
		return codeTarget{}, codemode.Refuse(503, "code_configuration_unsupported")
	}
	return codeTarget{config: config, adapter: adapter, endpoint: endpoint}, nil
}

func (t codeTarget) dispatchDescriptor() codemode.Dispatch {
	return codemode.Dispatch{Adapter: t.adapter.Adapter, Protocol: t.endpoint.Protocol, ClientPath: t.endpoint.ClientPath}
}

func (t codeTarget) rateDemand(req codeRequest, model string, keyTokenLimited bool) (quota.TokenDemand, int64, error) {
	observation := req.observation
	if t.adapter.Adapter != codemode.AdapterCodex || t.endpoint.Protocol == req.inbound.protocol {
		return codeProviderDemand(observation), observation.Estimate, nil
	}
	input := observation.Estimate - observation.OutputCap
	limits := t.config.Options.Limits
	if !keyTokenLimited && (limits == nil || limits.TokensPerMinute == nil && limits.OutputTokensPerMinute == nil) {
		return quota.CombinedDemand(input), input, nil
	}
	metadata, valid := (routing.Provider{Options: t.config.Options.Options}).Metadata(model)
	output := cmp.Or(ptr.Value(metadata.MaxOutputTokens), ptr.Value(metadata.ContextLength))
	if !valid || output < 1 {
		return quota.TokenDemand{}, 0, codemode.Refuse(503, "code_output_limit_unavailable")
	}
	demand := quota.GenerationDemand(input, output, 1)
	return demand, demand.Total, nil
}
