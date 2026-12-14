package adapter_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/connectors"
)

func TestRunnerConnection(t *testing.T) {
	t.Parallel()
	const family = "0123456789abcdef0123456789abcdef"
	id, ok := adapter.RunnerID(family, code.ProtocolResponses)
	if !ok || id != "magpie-responses-"+family || !adapter.IsRunner(id) {
		t.Fatalf("runner ID = %q", id)
	}
	vendor, ok := adapter.ForConnection("code_plugin", "runner", string(id))
	if !ok || vendor.Adapter != id {
		t.Fatalf("connection adapter = %q", vendor.Adapter)
	}
	for _, pair := range []struct {
		kind connectors.Kind
		auth connectors.AuthMode
	}{
		{connectors.KindPlugin, connectors.AuthGrant},
		{adapter.RunnerKind, connectors.AuthGrant},
		{connectors.KindPlugin, adapter.RunnerAuth},
	} {
		if _, ok := adapter.ForConnection(pair.kind, pair.auth, string(id)); ok {
			t.Fatalf("accepted %s/%s", pair.kind, pair.auth)
		}
	}
	for _, bad := range []string{family[:31], family + "0", strings.ToUpper(family), family[:31] + "g", family + "\n"} {
		if _, ok := adapter.RunnerID(bad, code.ProtocolChat); ok {
			t.Fatalf("accepted family %q", bad)
		}
	}
	if _, ok := adapter.RunnerID(family, "other"); ok {
		t.Fatal("accepted unknown protocol")
	}
	for _, bad := range []string{"magpie-other-" + family, string(id) + "\n", "magpie-chat-" + strings.ToUpper(family), "x" + string(id)} {
		_, found := adapter.Lookup(code.Adapter(bad))
		_, connected := adapter.ForConnection(adapter.RunnerKind, adapter.RunnerAuth, bad)
		if found || connected || adapter.IsRunner(code.Adapter(bad)) {
			t.Fatalf("accepted profile %q", bad)
		}
	}
	for _, mapping := range adapter.ProfileAdapters() {
		if _, ok := adapter.ForConnection(adapter.RunnerKind, adapter.RunnerAuth, mapping.ProfileID); ok || adapter.Compare(mapping.Adapter, id) >= 0 {
			t.Fatalf("runner overlaps plugin %q", mapping.ProfileID)
		}
	}
	other, _ := adapter.RunnerID(strings.Repeat("f", 32), code.ProtocolResponses)
	if adapter.Compare(id, other) >= 0 || adapter.Compare(other, id) <= 0 {
		t.Fatal("runner families do not sort by ID")
	}
}

func TestRunnerHasNoNativeAuthorizationOrRecovery(t *testing.T) {
	t.Parallel()
	id, _ := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolResponses)
	v, ok := adapter.Lookup(id)
	if !ok || len(v.Manifest().Profiles) != 0 || v.AllowanceSignal(string(id)).Signal != adapter.AllowanceSignalNone || v.CompatibilityOriginator(code.Route{CodexCLIIdentity: true}) != "" {
		t.Fatalf("unexpected runner policies for %q", id)
	}
	e, ok := v.Endpoint("responses")
	if !ok || e.Identity != adapter.IdentityClient || e.CredentialHeader != "" || e.Path(true) == "" {
		t.Fatalf("runner endpoint = %+v", e)
	}
	dispatch := code.Dispatch{Adapter: id, ClientPath: e.ClientPath, Protocol: e.Protocol}
	if _, err := v.Authorize(nil, string(id), "principal", dispatch, time.Time{}); err == nil {
		t.Fatal("runner issued native credentials")
	}
	_, native := codexVendor(t)
	auth := code.Authorization{Principal: "principal", Headers: http.Header{native.CredentialHeader: {"Bearer value"}}}
	if err := v.ValidateAuthorization(native, auth, auth.Principal); err == nil {
		t.Fatal("runner accepted another adapter's credentials")
	}
	if _, ok := v.InitialRejection(e, 429, []byte(`{"error":{"type":"usage_limit_reached"}}`), nil, time.Time{}); ok {
		t.Fatal("runner classified a native rate limit")
	}
	if _, ok := v.Classify(e, 403, nil, http.Header{"Cf-Mitigated": {"challenge"}}, time.Time{}); ok {
		t.Fatal("runner classified an edge rejection")
	}
}

func TestGeminiRunnerRequiresTranslation(t *testing.T) {
	t.Parallel()
	id, ok := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolGemini)
	if !ok || adapter.RunnerProtocol(id) != code.ProtocolGemini {
		t.Fatal(id)
	}
	vendor, found := adapter.Lookup(id)
	if !found || len(adapter.RouteClients(code.Route{}, vendor)) != 0 {
		t.Fatal(vendor)
	}
	for _, tc := range []struct {
		client, path string
		protocol     code.Protocol
	}{
		{adapter.ClientOpenCode, "v1/chat/completions", code.ProtocolChat},
		{adapter.ClientClaudeCode, "v1/messages", code.ProtocolMessages},
		{adapter.ClientCodex, "responses", code.ProtocolResponses},
	} {
		if _, enabled := adapter.RouteEndpoint(code.Route{}, vendor, tc.path, "native"); enabled {
			t.Fatalf("served %s without translation", tc.path)
		}
		route := code.Route{Translation: true}
		protocol, available := adapter.RouteClientProtocol(route, vendor, tc.client, "native")
		endpoint, served := adapter.RouteEndpoint(route, vendor, tc.path, "native")
		if !available || protocol != tc.protocol || !served || endpoint.Protocol != code.ProtocolChat || !endpoint.Supports(adapter.HTTP) || endpoint.Supports(adapter.WebSocket) {
			t.Fatalf("%s got %s %+v", tc.client, protocol, endpoint)
		}
	}
}
