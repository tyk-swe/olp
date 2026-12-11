package code

import (
	"cmp"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
)

type codeTarget struct {
	config   routing.Configuration
	adapter  codeadapter.Vendor
	endpoint codeadapter.Endpoint
}

func resolveCodeTarget(snapshot *routing.View, route code.Route, providerID, model string, inbound codeIngress, transport codeadapter.Transport) (codeTarget, error) {
	config, exists := snapshot.CodeConnection(route, providerID)
	if !exists {
		return codeTarget{}, code.Refuse(503, "code_connection_unpublished")
	}
	adapter, known := codeadapter.ForConnection(config.Kind, config.AuthMode, config.ProfileID)
	endpoint, served := codeadapter.RouteEndpoint(route, adapter, inbound.path, model)
	if !known || !served || !endpoint.Supports(transport) {
		return codeTarget{}, code.Refuse(503, "code_configuration_unsupported")
	}
	return codeTarget{config: config, adapter: adapter, endpoint: endpoint}, nil
}

func (t codeTarget) dispatchDescriptor() code.Dispatch {
	return code.Dispatch{Adapter: t.adapter.Adapter, Protocol: t.endpoint.Protocol, ClientPath: t.endpoint.ClientPath}
}

func (t codeTarget) rateDemand(req codeRequest, model string, keyTokenLimited bool) (quota.TokenDemand, int64, error) {
	observation := req.observation
	if t.endpoint.Protocol == req.inbound.protocol && t.endpoint.Target == "" {
		return codeProviderDemand(observation), observation.Estimate, nil
	}
	input := observation.Estimate - observation.OutputCap
	limits := t.config.Options.Limits
	if !keyTokenLimited && (limits == nil || limits.TokensPerMinute == nil && limits.OutputTokensPerMinute == nil) {
		return quota.CombinedDemand(input), input, nil
	}
	output := t.outputReservation(observation.OutputCap, model)
	if output < 1 {
		return quota.TokenDemand{}, 0, code.Refuse(503, "code_output_limit_unavailable")
	}
	demand := quota.GenerationDemand(input, output, 1)
	return demand, demand.Total, nil
}

const defaultMessagesOutputLimit = 32000

func (t codeTarget) outputReservation(requested int64, model string) int64 {
	switch {
	case t.adapter.Adapter == code.AdapterCodex:
		return modelOutputLimit(t.config, model)
	case requested > 0:
		return requested
	case t.endpoint.Protocol == code.ProtocolMessages:
		return messagesOutputLimit(t.config, model)
	default:
		return modelOutputLimit(t.config, model)
	}
}

func messagesOutputLimit(config routing.Configuration, model string) int64 {
	return cmp.Or(modelOutputLimit(config, model), defaultMessagesOutputLimit)
}

func modelOutputLimit(config routing.Configuration, model string) int64 {
	metadata, valid := (routing.Provider{Options: config.Options.Options}).Metadata(model)
	if !valid {
		return 0
	}
	return max(cmp.Or(ptr.Value(metadata.MaxOutputTokens), ptr.Value(metadata.ContextLength)), 0)
}
