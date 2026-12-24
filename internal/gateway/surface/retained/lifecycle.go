package retained

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s surface) registerRetainedLifecycle(mux *http.ServeMux) {
	for _, endpoint := range retained.Endpoints() {
		if endpoint.Operation != "agent_resource" || !retained.Supports("gemini", endpoint.Operation, endpoint.Surface, "unary") {
			continue
		}
		mux.HandleFunc(endpoint.Method+" "+endpoint.Pattern, func(w http.ResponseWriter, r *http.Request) { s.retainedLifecycle(w, r, endpoint) })
	}
}

func retainedAgentInput(source oif.Document) *fault.Error {
	if err := retainedAgentEnvironment(source); err != nil {
		return err
	}
	for _, field := range source.Root().Members() {
		if field.Value.Kind() == oif.Null {
			continue
		}
		var expected oif.Kind
		switch field.Name {
		case "agent_config", "base_environment":
			expected = oif.Object
		case "tools":
			expected = oif.Array
		case "base_agent", "description", "system_instruction":
			expected = oif.String
		default:
			continue
		}
		if field.Value.Kind() != expected {
			return fault.InvalidRequest("invalid_parameter", "Invalid value type for agent field: "+field.Name, nil)
		}
	}
	return nil
}

func prepareRetainedAgent(body []byte) (retained.PreparedRewrite, error) {
	source, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	if err != nil {
		return retained.PreparedRewrite{}, err
	}
	if contractErr := retainedAgentEnvironment(source); contractErr != nil {
		return retained.PreparedRewrite{}, resources.ErrContract
	}
	source, err = normalizeRetainedAgent(source)
	if err != nil {
		return retained.PreparedRewrite{}, err
	}
	return retained.PrepareRewrite(source, map[string]string{"/id": "agent_resource", "base_agent": "agent_resource"})
}

func (s surface) projectRetainedAgent(ctx context.Context, resource *resources.Resource, rewrite retained.PreparedRewrite) ([]byte, error) {
	projected, err := rewrite.Bind(func(kind, id string) (string, error) {
		if id == resource.UpstreamID {
			return resource.ID, nil
		}
		identity := resource.NativeIdentity()
		identity.Kind = kind
		identity.UpstreamID = id
		bound, findErr := s.store.GetByUpstreamIncludingDeleted(ctx, identity)
		if findErr != nil {
			return "", bindingStoreError(findErr)
		}
		return bound.ID, nil
	})
	if err != nil {
		return nil, err
	}
	return projected.Bytes(), nil
}

type agentProjectionInput struct {
	resource *resources.Resource
	rewrite  retained.PreparedRewrite
}

type nativeIdentityKey struct {
	kind, apiKeyID, routeSlug, providerID, providerRevisionID, routeRevisionID, targetID, slotID, upstreamID string
	hasCred                                                                                                  bool
	credID                                                                                                   string
	hasParent                                                                                                bool
	parentID                                                                                                 [16]byte
}

func makeNativeIdentityKey(identity resources.NativeIdentity) nativeIdentityKey {
	key := nativeIdentityKey{
		kind: identity.Kind, apiKeyID: identity.APIKeyID, routeSlug: identity.RouteSlug,
		providerID: identity.ProviderID, providerRevisionID: identity.ProviderRevisionID,
		routeRevisionID: identity.RouteRevisionID, targetID: identity.TargetID,
		slotID: identity.SlotID, upstreamID: identity.UpstreamID,
	}
	if identity.CredentialID != nil {
		key.hasCred, key.credID = true, *identity.CredentialID
	}
	if identity.ParentID != nil {
		key.hasParent, key.parentID = true, *identity.ParentID
	}
	return key
}

// projectRetainedAgents pre-fetches all unique base_agent references across a
// page in a single batched PostgreSQL round trip before binding each agent.
func (s surface) projectRetainedAgents(ctx context.Context, items []agentProjectionInput) ([][]byte, int, error) {
	if len(items) == 0 {
		return nil, -1, nil
	}
	seen := make(map[nativeIdentityKey]int)
	var identities []resources.NativeIdentity
	for _, item := range items {
		item.rewrite.Visit(func(kind, id string) {
			if id == item.resource.UpstreamID {
				return
			}
			identity := item.resource.NativeIdentity()
			identity.Kind = kind
			identity.UpstreamID = id
			key := makeNativeIdentityKey(identity)
			if _, ok := seen[key]; !ok {
				seen[key] = len(identities)
				identities = append(identities, identity)
			}
		})
	}
	var resolved []*resources.Resource
	var resolveErrs []error
	if len(identities) > 0 {
		var batchErr error
		resolved, resolveErrs, batchErr = s.store.GetByUpstreamsIncludingDeleted(ctx, identities)
		if batchErr != nil {
			return nil, 0, bindingStoreError(batchErr)
		}
	}
	projected := make([][]byte, len(items))
	for i, item := range items {
		doc, err := item.rewrite.Bind(func(kind, id string) (string, error) {
			if id == item.resource.UpstreamID {
				return item.resource.ID, nil
			}
			identity := item.resource.NativeIdentity()
			identity.Kind = kind
			identity.UpstreamID = id
			idx := seen[makeNativeIdentityKey(identity)]
			if resolveErrs[idx] != nil {
				return "", bindingStoreError(resolveErrs[idx])
			}
			return resolved[idx].ID, nil
		})
		if err != nil {
			return nil, i, err
		}
		projected[i] = doc.Bytes()
	}
	return projected, -1, nil
}

func encodeRetainedPage(response map[string]any) ([]byte, *fault.Error) {
	body, err := json.Marshal(response)
	if err != nil {
		return nil, fault.ServerError(500, "internal_error", "The resource list could not be encoded.")
	}
	if len(body) > pinned.RetainedBodyLimit {
		return nil, fault.ServerError(502, "provider_protocol_error", "The resource page exceeds the supported response size; request a smaller page.")
	}
	return body, nil
}

// Environment and credential references require their own owner-scoped
// contracts. Inline environment values may pass without provider references.
func retainedAgentEnvironment(source oif.Document) *fault.Error {
	v, present := source.Root().Lookup("base_environment")
	if present && v.Kind() != oif.Null && v.Kind() != oif.Object {
		return fault.PolicyUnavailable("unsupported_stateful_reference", "Native environment references are not supported by this agent resource contract.")
	}
	var bindings []oif.Value
	if env, ok := v.Lookup("env"); ok {
		for _, variable := range env.Members() {
			bindings = append(bindings, variable.Value)
		}
	}
	if network, ok := v.Lookup("network"); ok {
		if allowlist, ok := network.Lookup("allowlist"); ok {
			bindings = append(bindings, allowlist.Elements()...)
		}
	}
	for _, binding := range bindings {
		if credential, ok := binding.Lookup("credential"); ok && credential.Kind() != oif.Null {
			return fault.PolicyUnavailable("unsupported_stateful_reference", "Native credential references are not supported by this agent resource contract.")
		}
	}
	return nil
}

// The native SDK represents a standalone agent with an empty optional base.
func normalizeRetainedAgent(source oif.Document) (oif.Document, error) {
	if value, present := source.Root().Lookup("base_agent"); present {
		if id, text := value.Text(); text && id == "" {
			return oif.Apply(source, []oif.Change{{Pointer: "/base_agent", Remove: true, Origin: oif.ResourceBinding, Reason: "empty optional base agent"}})
		}
	}
	return source, nil
}
