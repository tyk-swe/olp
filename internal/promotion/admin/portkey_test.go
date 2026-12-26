package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestImportPortkeyEndpointTranslatesAndEnforcesEgress(t *testing.T) {
	t.Parallel()

	api := NewAPI(Deps{Egress: &egress.Policy{Strict: true}})

	call := func(jsonBody string) (contract.PortkeyImportResponse, error) {
		payload, err := json.Marshal(contract.PortkeyImportRequest{Json: jsonBody})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/configuration/import/portkey", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		reply, err := api.importPortkey(req, authz.Principal{})
		if err != nil {
			return contract.PortkeyImportResponse{}, err
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("status = %d, want 200", reply.Status)
		}
		res, ok := reply.Body.(contract.PortkeyImportResponse)
		if !ok {
			t.Fatalf("unexpected reply body type %T", reply.Body)
		}
		return res, nil
	}

	t.Run("valid portkey json", func(t *testing.T) {
		t.Parallel()
		res, err := call(`{
			"strategy": { "mode": "fallback" },
			"cache": { "mode": "semantic" },
			"targets": [
				{
					"provider": "openai",
					"api_key": "sk-openai-inline-secret",
					"override_params": { "model": "gpt-4o" }
				},
				{
					"provider": "anthropic",
					"virtual_key": "vk-anthropic-inline-secret",
					"override_params": { "model": "claude-3-5-sonnet-20241022" }
				}
			]
		}`)
		if err != nil {
			t.Fatalf("importPortkey() error = %v", err)
		}
		if len(res.Document.Providers) != 2 || len(res.Document.Routes) != 2 {
			t.Fatalf("providers=%d routes=%d", len(res.Document.Providers), len(res.Document.Routes))
		}
		encoded, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "sk-openai-inline-secret") || strings.Contains(string(encoded), "vk-anthropic-inline-secret") {
			t.Errorf("response leaked raw secret: %s", encoded)
		}
	})

	t.Run("blocks loopback custom_host via egress policy", func(t *testing.T) {
		t.Parallel()
		_, err := call(`{
			"provider": "openai",
			"custom_host": "http://127.0.0.1:8080/v1",
			"override_params": { "model": "gpt-4o" }
		}`)
		if err == nil {
			t.Fatal("expected egress validation error for loopback custom_host")
		}
	})

	t.Run("invalid json returns error", func(t *testing.T) {
		t.Parallel()
		_, err := call("{invalid")
		if err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}
