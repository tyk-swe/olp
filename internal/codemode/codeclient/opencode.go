package codeclient

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
)

type openCodeOptions struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type openCodeModelProvider struct {
	NPM string `json:"npm"`
}

type openCodeModelDefinition struct {
	ID       string                `json:"id"`
	Name     string                `json:"name"`
	Provider openCodeModelProvider `json:"provider"`
}

type openCodeSettings struct {
	Options   openCodeOptions                    `json:"options"`
	Whitelist []string                           `json:"whitelist"`
	Models    map[string]openCodeModelDefinition `json:"models"`
}

type openCodeAgent struct {
	Model string `json:"model"`
}

type openCodeDocument struct {
	Schema           string                      `json:"$schema"`
	Model            string                      `json:"model"`
	SmallModel       string                      `json:"small_model"`
	Agent            map[string]openCodeAgent    `json:"agent"`
	EnabledProviders []string                    `json:"enabled_providers"`
	Provider         map[string]openCodeSettings `json:"provider"`
}

type openCodeProviderEntry struct {
	name     string
	settings openCodeSettings
}

func openCodeConfiguration(route codemode.Route, adapters []codemode.Adapter, offers Offers, through map[string]codemode.Adapter, native []string, baseURL, model, plan, small string) (string, error) {
	whitelists, qualified := openCodeModelMap(route, offers, through, native)
	entries := slices.Concat(
		openCodeAdapterEntries(route, adapters, whitelists, baseURL),
		openCodePaidEntries(route, offers, native, baseURL),
	)
	enabled := make([]string, 0, len(entries))
	providers := make(map[string]openCodeSettings, len(entries))
	for _, entry := range entries {
		enabled = append(enabled, entry.name)
		providers[entry.name] = entry.settings
	}
	document := openCodeDocument{
		Schema:           "https://opencode.ai/config.json",
		Model:            qualified[model],
		SmallModel:       qualified[small],
		Agent:            map[string]openCodeAgent{"plan": {Model: qualified[plan]}},
		EnabledProviders: enabled,
		Provider:         providers,
	}
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err := encoder.Encode(document)
	return b.String(), err
}

func openCodeModelMap(route codemode.Route, offers Offers, through map[string]codemode.Adapter, native []string) (map[codemode.Adapter][]string, map[string]string) {
	whitelists := map[codemode.Adapter][]string{}
	qualified := map[string]string{}
	for _, m := range native {
		if protocol, paid := offers.paidProtocol(route, m, codeadapter.ClientOpenCode); paid {
			qualified[m] = "olp-paid-" + string(protocol) + "/" + m
			continue
		}
		candidates := offers.adapters(route, m)
		if adapter, ok := through[m]; ok {
			candidates = []codemode.Adapter{adapter}
		}
		if adapter, provider, ok := openCodeAdapterForModel(route, candidates, m); ok {
			whitelists[adapter] = append(whitelists[adapter], m)
			qualified[m] = provider + "/" + m
		}
	}
	return whitelists, qualified
}

func openCodeAdapterForModel(route codemode.Route, adapters []codemode.Adapter, model string) (codemode.Adapter, string, bool) {
	for _, adapter := range adapters {
		vendor, _ := codeadapter.Lookup(adapter)
		resolved, err := route.ResolveModel(codemode.Operation{Model: model})
		if err != nil || !routeReaches(route, vendor, codeadapter.ClientOpenCode, resolved.Model) {
			continue
		}
		if client, ok := codeadapter.RouteClient(route, vendor, codeadapter.ClientOpenCode); ok && client.Provider != "" {
			return adapter, client.Provider, true
		}
	}
	return "", "", false
}

func openCodeAdapterEntries(route codemode.Route, adapters []codemode.Adapter, whitelists map[codemode.Adapter][]string, baseURL string) []openCodeProviderEntry {
	return slices.Collect(func(yield func(openCodeProviderEntry) bool) {
		for _, adapter := range adapters {
			models := whitelists[adapter]
			if len(models) == 0 {
				continue
			}
			vendor, _ := codeadapter.Lookup(adapter)
			client, _ := codeadapter.RouteClient(route, vendor, codeadapter.ClientOpenCode)
			definitions := maps.Collect(func(yieldModel func(string, openCodeModelDefinition) bool) {
				for _, model := range models {
					resolved, _ := route.ResolveModel(codemode.Operation{Model: model})
					protocol, _ := codeadapter.RouteClientProtocol(route, vendor, codeadapter.ClientOpenCode, resolved.Model)
					if !yieldModel(model, openCodeModelDefinition{ID: model, Name: model, Provider: openCodeModelProvider{NPM: openCodeSDK(protocol)}}) {
						return
					}
				}
			})
			entry := openCodeProviderEntry{
				name: client.Provider,
				settings: openCodeSettings{
					Options:   openCodeOptions{BaseURL: baseURL + client.URLSuffix, APIKey: "{env:OLP_API_KEY}"},
					Whitelist: models,
					Models:    definitions,
				},
			}
			if !yield(entry) {
				return
			}
		}
	})
}

func openCodePaidEntries(route codemode.Route, offers Offers, native []string, baseURL string) []openCodeProviderEntry {
	return slices.Collect(func(yield func(openCodeProviderEntry) bool) {
		for _, protocol := range []codemode.Protocol{codemode.ProtocolResponses, codemode.ProtocolMessages, codemode.ProtocolChat} {
			models := slices.DeleteFunc(slices.Clone(native), func(model string) bool {
				p, ok := offers.paidProtocol(route, model, codeadapter.ClientOpenCode)
				return !ok || p != protocol
			})
			if len(models) == 0 {
				continue
			}
			sdk := openCodeSDK(protocol)
			definitions := maps.Collect(func(yieldModel func(string, openCodeModelDefinition) bool) {
				for _, model := range models {
					if !yieldModel(model, openCodeModelDefinition{ID: model, Name: model, Provider: openCodeModelProvider{NPM: sdk}}) {
						return
					}
				}
			})
			entry := openCodeProviderEntry{
				name: "olp-paid-" + string(protocol),
				settings: openCodeSettings{
					Options:   openCodeOptions{BaseURL: baseURL + "/v1", APIKey: "{env:OLP_API_KEY}"},
					Whitelist: models,
					Models:    definitions,
				},
			}
			if !yield(entry) {
				return
			}
		}
	})
}

func openCodeSDK(protocol codemode.Protocol) string {
	switch protocol {
	case codemode.ProtocolResponses:
		return "@ai-sdk/openai"
	case codemode.ProtocolMessages:
		return "@ai-sdk/anthropic"
	default:
		return "@ai-sdk/openai-compatible"
	}
}
