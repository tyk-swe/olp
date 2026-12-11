package adapter

import (
	"cmp"
	"slices"

	"github.com/tyk-swe/olp/internal/code"
)

type ProfileAdapter struct {
	ProfileID string
	Adapter   code.Adapter
}

func ProfileAdapters() []ProfileAdapter {
	return slices.Collect(func(yield func(ProfileAdapter) bool) {
		for _, v := range vendors {
			for _, profile := range v.profiles {
				if !yield(ProfileAdapter{ProfileID: profile, Adapter: v.Adapter}) {
					return
				}
			}
		}
	})
}

var clientPathProtocols = map[string]code.Protocol{
	"responses":           code.ProtocolResponses,
	"v1/responses":        code.ProtocolResponses,
	"v1/messages":         code.ProtocolMessages,
	"v1/chat/completions": code.ProtocolChat,
}

func RouteEndpoint(route code.Route, adapter Vendor, path, model string) (Endpoint, bool) {
	eligible := func(e Endpoint) bool {
		return e.Target.Enabled(route) && (model == "" || adapter.ServesModel(e.Protocol, model))
	}
	if e, ok := adapter.Endpoint(path); ok && eligible(e) {
		return e, true
	}
	protocol, translatable := clientPathProtocols[path]
	if !route.Translates() || !translatable {
		return Endpoint{}, false
	}
	candidates := slices.DeleteFunc(slices.Clone(adapter.endpoints), func(e Endpoint) bool {
		return !eligible(e) || !e.Supports(HTTP) || e.Operation == "responses/compact"
	})
	if len(candidates) == 0 {
		return Endpoint{}, false
	}
	return slices.MinFunc(candidates, func(a, b Endpoint) int {
		return cmp.Compare(endpointRank(a, protocol), endpointRank(b, protocol))
	}), true
}

func endpointRank(e Endpoint, client code.Protocol) int {
	switch {
	case e.Target == TargetAntigravity:
		return 4
	case e.Protocol == client:
		return 0
	case e.Protocol == code.ProtocolMessages:
		return 1
	case e.Protocol == code.ProtocolResponses:
		return 2
	default:
		return 3
	}
}

func translatedClient(adapter Vendor, id string) (Client, string, code.Protocol) {
	switch id {
	case ClientCodex:
		return Client{ID: id}, "responses", code.ProtocolResponses
	case ClientClaudeCode:
		return Client{ID: id}, "v1/messages", code.ProtocolMessages
	case ClientOpenCode:
		return Client{ID: id, Provider: "olp-" + string(adapter.Adapter), URLSuffix: "/v1", Protocol: code.ProtocolChat}, "v1/chat/completions", code.ProtocolChat
	default:
		return Client{}, "", ""
	}
}

func RouteClientProtocol(route code.Route, adapter Vendor, client, model string) (code.Protocol, bool) {
	if _, native := adapter.Client(client); native {
		protocol, ok := adapter.Protocol(client, model)
		if ok && slices.ContainsFunc(adapter.endpoints, func(e Endpoint) bool { return e.Protocol == protocol && e.Target.Enabled(route) }) {
			return protocol, true
		}
	}
	if !route.Translates() {
		return "", false
	}
	_, path, protocol := translatedClient(adapter, client)
	_, ok := RouteEndpoint(route, adapter, path, model)
	return protocol, ok
}

func RouteClient(route code.Route, adapter Vendor, client string) (Client, bool) {
	if native, ok := adapter.Client(client); ok {
		return native, slices.ContainsFunc(adapter.endpoints, func(e Endpoint) bool {
			return e.Target.Enabled(route) && (native.Protocol == "" || e.Protocol == native.Protocol)
		})
	}
	if !route.Translates() {
		return Client{}, false
	}
	translated, path, _ := translatedClient(adapter, client)
	_, ok := RouteEndpoint(route, adapter, path, "")
	return translated, ok
}

func RouteClients(route code.Route, adapter Vendor) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, client := range adapter.clients {
			if _, ok := RouteClient(route, adapter, client.ID); ok && !yield(client.ID) {
				return
			}
		}
		if !route.Translates() {
			return
		}
		for _, client := range []string{ClientCodex, ClientClaudeCode, ClientOpenCode} {
			if _, native := adapter.Client(client); !native && !yield(client) {
				return
			}
		}
	})
}
