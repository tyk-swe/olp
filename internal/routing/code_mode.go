package routing

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/surface"
)

func (s *Snapshot) CodeConnection(route code.Route, providerID string) (Configuration, bool) {
	configuration, ok := s.CodeConnections[route.RevisionID+":"+providerID]
	return configuration, ok
}

// codeRevision is what a published revision's frozen connections serve.
type codeRevision struct {
	adapters  []code.Adapter
	providers map[codeCapability][]string
	// vendors restrict models to the protocols their selected account serves.
	vendors map[string]codeadapter.Vendor
}

type codeCapability struct {
	path      string
	transport codeadapter.Transport
}

func (s *Snapshot) HasCodeAdapters(route code.Route) bool {
	return len(s.artifacts.codeRevisions[route.RevisionID].adapters) != 0
}

// CodeProviders returns the providers of a published route's frozen
// connections whose adapter serves a client path over transport, ordered by ID.
func (s *Snapshot) CodeProviders(route code.Route, path string, transport codeadapter.Transport) []string {
	return slices.Clone(s.artifacts.codeRevisions[route.RevisionID].providers[codeCapability{path, transport}])
}

func (s *Snapshot) HasCodeProviders(route code.Route, path string, transport codeadapter.Transport) bool {
	return len(s.artifacts.codeRevisions[route.RevisionID].providers[codeCapability{path, transport}]) != 0
}

func (s *Snapshot) codeProvidersWithTranslation(route code.Route, path string) []string {
	revision := s.artifacts.codeRevisions[route.RevisionID]
	return slices.Sorted(func(yield func(string) bool) {
		for provider, adapter := range revision.vendors {
			if endpoint, ok := codeadapter.RouteEndpoint(route, adapter, path); ok && endpoint.Supports(codeadapter.HTTP) {
				if !yield(provider) {
					return
				}
			}
		}
	})
}

// CodeModelProviders returns the providers of CodeProviders whose adapter
// serves a model on the path's protocol: an adapter that serves each model on
// one endpoint serves a path only for that endpoint's models.
func (s *Snapshot) CodeModelProviders(route code.Route, path string, model string, transport codeadapter.Transport) []string {
	resolved, err := route.ResolveModel(code.Operation{Model: model})
	if err != nil {
		return nil
	}
	revision := s.artifacts.codeRevisions[route.RevisionID]
	providers := s.CodeProviders(route, path, transport)
	return slices.DeleteFunc(providers, func(provider string) bool {
		adapter := revision.vendors[provider]
		endpoint, ok := codeadapter.RouteEndpoint(route, adapter, path)
		return !ok || !adapter.ServesModel(endpoint.Protocol, resolved.Model)
	})
}

func (s *Snapshot) validateCodeMode() error {
	if err := codeadapter.Validate(); err != nil {
		return err
	}
	for slug, route := range s.CodeRoutes {
		if err := route.ValidatePaidTargets(); err != nil {
			return err
		}
		if err := route.ValidateAliases(); err != nil {
			return err
		}
		if route.InitialRecoveryAttempts < 0 || route.InitialRecoveryAttempts > 2 {
			return fmt.Errorf("invalid initial recovery policy for %s", slug)
		}
		if err := route.Tools.Validate(); err != nil {
			return err
		}
		if !surface.ValidBodyLimit(route.MaxBodyBytes) {
			return fmt.Errorf("invalid code route body limit for %s", slug)
		}
		if route.Slug != slug || route.ID == "" || route.ProjectID == "" || route.PoolID == "" || route.RevisionID == "" || route.Revision < 1 || route.PublishedAt == nil {
			return fmt.Errorf("invalid code route %s", slug)
		}
		if err := code.ValidateModels(route.Models); err != nil {
			return err
		}
		if _, exists := s.Routes[slug]; exists {
			return fmt.Errorf("code route slug conflicts with ordinary route %s", slug)
		}
	}
	return nil
}

func (s *Snapshot) compileCodeMode() error {
	// Connections no adapter accepts serve nothing.
	s.artifacts.codeRevisions = make(map[string]codeRevision)
	for key, c := range s.CodeConnections {
		vendor, ok := codeadapter.ForConnection(c.Kind, c.AuthMode, c.ProfileID)
		if !ok {
			continue
		}
		id, provider, _ := strings.Cut(key, ":")
		revision := s.artifacts.codeRevisions[id]
		if !slices.Contains(revision.adapters, vendor.Adapter) {
			revision.adapters = append(revision.adapters, vendor.Adapter)
		}
		if revision.providers == nil {
			revision.providers = make(map[codeCapability][]string)
			revision.vendors = make(map[string]codeadapter.Vendor)
		}
		for _, endpoint := range vendor.Endpoints() {
			for _, transport := range []codeadapter.Transport{codeadapter.HTTP, codeadapter.WebSocket} {
				if endpoint.Target == "" && endpoint.Supports(transport) {
					capability := codeCapability{endpoint.ClientPath, transport}
					revision.providers[capability] = append(revision.providers[capability], provider)
				}
			}
		}
		revision.vendors[provider] = vendor
		s.artifacts.codeRevisions[id] = revision
	}
	for _, revision := range s.artifacts.codeRevisions {
		slices.SortFunc(revision.adapters, codeadapter.Compare)
		for _, providers := range revision.providers {
			slices.Sort(providers)
		}
	}
	for _, route := range s.CodeRoutes {
		revision, ok := s.artifacts.codeRevisions[route.RevisionID]
		if !ok {
			continue
		}
		if route.MessagesToCodex {
			revision.providers[codeCapability{"v1/messages", codeadapter.HTTP}] = s.codeProvidersWithTranslation(route, "v1/messages")
		}
		if route.ChatToAntigravity || route.ChatToCodex {
			revision.providers[codeCapability{"v1/chat/completions", codeadapter.HTTP}] = s.codeProvidersWithTranslation(route, "v1/chat/completions")
		}
	}
	return nil
}

func CodePaidProtocol(provider Provider, model string, modes ...string) (code.Protocol, bool) {
	connector := provider.Connector()
	if connector.CredentialSource == "caller" || len(provider.OperationDefaults) > 0 || len(provider.Models) > 0 || provider.Plugin != nil {
		return "", false
	}
	if connector.EnvelopsMessages() {
		return "", false
	}
	family, err := connector.TargetFamily(wire.Chat)
	if err != nil {
		return "", false
	}
	protocol, known := map[wire.Format]code.Protocol{wire.Responses: code.ProtocolResponses, wire.Anthropic: code.ProtocolMessages, wire.Chat: code.ProtocolChat}[family]
	deliveries := func() []string {
		if len(modes) > 0 {
			return modes
		}
		return []string{"unary", "streaming"}
	}()
	if !known || !slices.ContainsFunc(deliveries, func(mode string) bool { return provider.Supports(model, "generation", family.Surface(), mode) }) {
		return "", false
	}
	return protocol, true
}

func CodePaidLimitsMatch(liveProvider, frozenProvider *Limits, liveSlot, frozenSlot Slot) bool {
	return reflect.DeepEqual(liveProvider, frozenProvider) && reflect.DeepEqual(liveSlot.Limits, frozenSlot.Limits)
}
