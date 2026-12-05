package codeadapter

import (
	"slices"

	"github.com/tyk-swe/olp/internal/codemode"
)

type ProfileAdapter struct {
	ProfileID string
	Adapter   codemode.Adapter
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
