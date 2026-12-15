package client

import (
	"slices"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
)

func Catalog(route code.Route, offers Offers) []code.Model {
	if !route.Enabled || route.RevisionID == "" {
		return []code.Model{}
	}
	publicModels := route.PublicModels()
	models := make([]code.Model, 0, len(publicModels))
	for _, id := range publicModels {
		resolved, err := route.ResolveModel(code.Operation{Model: id})
		if err != nil {
			continue
		}
		if _, mapped := route.PaidTargets[resolved.Model]; mapped {
			if protocol, streaming, ok := offers.nativePaidProtocol(route, id); ok {
				capability, clients := paidCapability(protocol, streaming)
				models = append(models, code.Model{ID: id, Object: "model", Paid: true, Capabilities: []code.ModelCapability{capability}, Clients: clients})
			}
			continue
		}
		var declarations []codeadapter.Vendor
		for _, adapter := range offers.adapters(route, id) {
			if declaration, ok := codeadapter.Lookup(adapter); ok {
				declarations = append(declarations, declaration)
			}
		}
		protocol, streaming, paid := offers.nativePaidProtocol(route, id)
		var fallbackCaps []code.ModelCapability
		var fallbackClients []string
		if paid {
			capability, clients := paidCapability(protocol, streaming)
			fallbackCaps, fallbackClients = []code.ModelCapability{capability}, clients
		}
		capabilities := modelCapabilities(route, resolved.Model, declarations, fallbackCaps...)
		if len(capabilities) > 0 {
			models = append(models, code.Model{
				ModelPool:    slices.Clone(route.ModelPools[id]),
				ID:           id,
				Object:       "model",
				Paid:         paid,
				Capabilities: capabilities,
				Clients:      modelClients(route, resolved.Model, declarations, fallbackClients...),
			})
		}
	}
	return models
}

func modelCapabilities(route code.Route, id string, declarations []codeadapter.Vendor, extra ...code.ModelCapability) []code.ModelCapability {
	translatedPaths := [...]struct {
		path     string
		protocol code.Protocol
	}{{"responses", code.ProtocolResponses}, {"v1/messages", code.ProtocolMessages}, {"v1/chat/completions", code.ProtocolChat}}
	out := make([]code.ModelCapability, 0, len(extra)+len(declarations))
	addUnique := func(c code.ModelCapability) {
		for _, prev := range out {
			if prev.Protocol == c.Protocol && prev.Path == c.Path && slices.Equal(prev.Transports, c.Transports) {
				return
			}
		}
		out = append(out, c)
	}
	for _, c := range extra {
		addUnique(c)
	}
	for _, declaration := range declarations {
		for _, t := range translatedPaths {
			if target, ok := codeadapter.RouteEndpoint(route, declaration, t.path, id); ok && target.ClientPath != t.path {
				addUnique(code.ModelCapability{Protocol: t.protocol, Path: t.path, Transports: []string{"http"}})
			}
		}
		for _, endpoint := range declaration.Endpoints() {
			if !endpoint.Target.Enabled(route) || !declaration.ServesModel(endpoint.Protocol, id) {
				continue
			}
			var transports []string
			if endpoint.Supports(codeadapter.HTTP) {
				transports = append(transports, "http")
			}
			if endpoint.Supports(codeadapter.WebSocket) {
				transports = append(transports, "websocket")
			}
			addUnique(code.ModelCapability{Protocol: endpoint.Protocol, Path: endpoint.ClientPath, Transports: transports})
		}
	}
	return out
}

func modelClients(route code.Route, id string, declarations []codeadapter.Vendor, extra ...string) []string {
	out := make([]string, 0, len(extra)+len(declarations))
	seen := make(map[string]struct{}, len(extra)+len(declarations))
	add := func(client string) {
		if _, dup := seen[client]; !dup {
			seen[client] = struct{}{}
			out = append(out, client)
		}
	}
	for _, client := range extra {
		add(client)
	}
	for _, declaration := range declarations {
		for _, client := range codeadapter.RouteClients(route, declaration) {
			if _, ok := codeadapter.RouteClientProtocol(route, declaration, client, id); ok {
				add(client)
			}
		}
	}
	return out
}

func (offers Offers) nativePaidProtocol(route code.Route, model string) (code.Protocol, bool, bool) {
	resolved, err := route.ResolveModel(code.Operation{Model: model})
	if err != nil || !route.PaidParticipation {
		return "", false, false
	}
	target := ""
	if _, direct := route.PaidTargets[resolved.Model]; direct {
		target = resolved.Model
	} else if route.InitialRecoveryAttempts >= 1 {
		if fallback, err := route.PaidFallbackModel(code.Operation{Model: model}, nil); err == nil && fallback != nil {
			target = fallback.Model
		}
	}
	for _, offer := range offers {
		if offer.PaidProtocol != "" && slices.Contains(offer.Models, target) {
			return offer.PaidProtocol, offer.PaidStreaming, true
		}
	}
	return "", false, false
}

func (offers Offers) paidProtocol(route code.Route, model, client string) (code.Protocol, bool) {
	protocol, streaming, ok := offers.nativePaidProtocol(route, model)
	if !ok {
		return "", false
	}
	_, clients := paidCapability(protocol, streaming)
	if !slices.Contains(clients, client) {
		return "", false
	}
	resolved, _ := route.ResolveModel(code.Operation{Model: model})
	if _, direct := route.PaidTargets[resolved.Model]; !direct {
		for _, adapter := range offers.adapters(route, model) {
			declaration, _ := codeadapter.Lookup(adapter)
			if routeReaches(route, declaration, client, resolved.Model) {
				return "", false
			}
		}
	}
	return protocol, true
}

func paidCapability(protocol code.Protocol, streaming bool) (code.ModelCapability, []string) {
	clients := func(values ...string) []string {
		if !streaming {
			return []string{}
		}
		return values
	}
	switch protocol {
	case code.ProtocolResponses:
		return code.ModelCapability{Protocol: protocol, Path: "v1/responses", Transports: []string{"http"}}, clients(codeadapter.ClientCodex, codeadapter.ClientOpenCode)
	case code.ProtocolMessages:
		return code.ModelCapability{Protocol: protocol, Path: "v1/messages", Transports: []string{"http"}}, clients(codeadapter.ClientClaudeCode, codeadapter.ClientOpenCode)
	default:
		return code.ModelCapability{Protocol: protocol, Path: "v1/chat/completions", Transports: []string{"http"}}, clients(codeadapter.ClientOpenCode)
	}
}

type ModelCompatibility struct {
	Model             string   `json:"model"`
	NativeClients     []string `json:"native_clients"`
	TranslatedClients []string `json:"translated_clients"`
}

type ClientCompatibility struct {
	Models []ModelCompatibility `json:"models"`
}

func Compatibility(vendor codeadapter.Vendor, models []string) ClientCompatibility {
	declarations := []codeadapter.Vendor{vendor}
	out := make([]ModelCompatibility, 0, len(models))
	for _, model := range models {
		out = append(out, ModelCompatibility{
			Model:             model,
			NativeClients:     modelClients(code.Route{}, model, declarations),
			TranslatedClients: modelClients(code.Route{Translation: true}, model, declarations),
		})
	}
	return ClientCompatibility{Models: out}
}
