package codeadapter

import (
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/connectors"
)

func SQL(config string) string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + config + "->>'kind'='" + string(connectors.KindPlugin) + "' AND " + config + "->>'auth_mode'='" + string(connectors.AuthGrant) + "' THEN CASE " + config + "->>'profile_id'")
	for _, v := range vendors {
		for _, profile := range v.profiles {
			b.WriteString(" WHEN '" + profile + "' THEN '" + string(v.Adapter) + "'")
		}
	}
	b.WriteString(" END END")
	return b.String()
}

func SQLAdapters(connections string) string {
	order := make([]string, len(vendors))
	for i, v := range vendors {
		order[i] = "'" + string(v.Adapter) + "'"
	}
	return "(SELECT coalesce(jsonb_agg(adapter ORDER BY array_position(ARRAY[" + strings.Join(order, ",") + "],adapter)),'[]'::jsonb) FROM (SELECT DISTINCT " + SQL("c.value") +
		" adapter FROM jsonb_each(" + connections + ") c) adapters WHERE adapter IS NOT NULL)"
}

func RouteEndpoint(route codemode.Route, adapter Vendor, path string) (Endpoint, bool) {
	if endpoint, ok := adapter.Endpoint(path); ok {
		return endpoint, endpoint.Target.Enabled(route)
	}
	for _, translation := range adapter.translations {
		if translation.ClientPath == path && translation.Enabled != nil && translation.Enabled(route) {
			return adapter.Endpoint(translation.UpstreamEndpoint)
		}
	}
	return Endpoint{}, false
}

func RouteClientProtocol(route codemode.Route, adapter Vendor, client, model string) (codemode.Protocol, bool) {
	if protocol, ok := adapter.Protocol(client, model); ok {
		return protocol, slices.ContainsFunc(adapter.endpoints, func(endpoint Endpoint) bool { return endpoint.Protocol == protocol && endpoint.Target.Enabled(route) })
	}
	for _, translation := range adapter.translations {
		if translation.Client.ID == client && translation.Enabled != nil && translation.Enabled(route) {
			endpoint, ok := RouteEndpoint(route, adapter, translation.ClientPath)
			return translation.Protocol, ok && adapter.ServesModel(endpoint.Protocol, model)
		}
	}
	return "", false
}

func RouteClient(route codemode.Route, adapter Vendor, client string) (Client, bool) {
	if native, ok := adapter.Client(client); ok {
		return native, true
	}
	for _, translation := range adapter.translations {
		if translation.Client.ID == client && translation.Client.Provider != "" && translation.Enabled != nil && translation.Enabled(route) {
			return translation.Client, true
		}
	}
	return Client{}, false
}

func RouteClients(route codemode.Route, adapter Vendor) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, client := range adapter.Clients() {
			if !yield(client) {
				return
			}
		}
		for _, translation := range adapter.translations {
			if translation.Enabled != nil && translation.Enabled(route) && !yield(translation.Client.ID) {
				return
			}
		}
	})
}
