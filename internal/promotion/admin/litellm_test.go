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

func TestImportLiteLLMEndpointTranslatesAndEnforcesEgress(t *testing.T) {
	t.Parallel()

	api := NewAPI(Deps{Egress: &egress.Policy{Strict: true}})

	call := func(yamlBody string) (contract.LiteLLMImportResponse, error) {
		payload, err := json.Marshal(contract.LiteLLMImportRequest{Yaml: yamlBody})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/configuration/import/litellm", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		reply, err := api.importLiteLLM(req, authz.Principal{})
		if err != nil {
			return contract.LiteLLMImportResponse{}, err
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("status = %d, want 200", reply.Status)
		}
		res, ok := reply.Body.(contract.LiteLLMImportResponse)
		if !ok {
			t.Fatalf("unexpected reply body type %T", reply.Body)
		}
		return res, nil
	}

	t.Run("valid litellm yaml", func(t *testing.T) {
		t.Parallel()
		res, err := call(`
model_list:
  - model_name: gpt-4o
    litellm_params:
      model: openai/gpt-4o
      api_key: os.environ/OPENAI_API_KEY
  - model_name: claude-3-5-sonnet
    litellm_params:
      model: anthropic/claude-3-5-sonnet-20241022
      api_key: sk-ant-inline-secret
general_settings:
  master_key: sk-master-1234
`)
		if err != nil {
			t.Fatalf("importLiteLLM() error = %v", err)
		}
		if len(res.Document.Providers) != 2 || len(res.Document.Routes) != 2 {
			t.Fatalf("providers=%d routes=%d", len(res.Document.Providers), len(res.Document.Routes))
		}
		encoded, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "sk-ant-inline-secret") || strings.Contains(string(encoded), "sk-master-1234") {
			t.Errorf("response leaked raw secret: %s", encoded)
		}
	})

	t.Run("blocks loopback api_base via egress policy", func(t *testing.T) {
		t.Parallel()
		_, err := call(`
model_list:
  - model_name: local-llm
    litellm_params:
      model: openai/gpt-4o
      api_base: http://127.0.0.1:8080/v1
      api_key: os.environ/LOCAL_KEY
`)
		if err == nil {
			t.Fatal("expected egress validation error for loopback api_base")
		}
	})

	t.Run("invalid yaml returns error", func(t *testing.T) {
		t.Parallel()
		_, err := call("model_list:\n  - model_name: [\n")
		if err == nil {
			t.Fatal("expected error for invalid YAML")
		}
	})
}
