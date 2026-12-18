package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

const compatibilityProject = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"

func previewClients(project string, id code.Adapter, models string) (httpkit.Reply, error) {
	body := fmt.Sprintf(`{"project_id":%q,"adapter":%q,"models":%s}`, project, id, models)
	r := httptest.NewRequest("POST", "/api/v1/code/client-compatibility", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return codeClientCompatibility(r, authz.Principal{Projects: map[string]string{compatibilityProject: "developer"}})
}

func TestCodeClientCompatibilityMatchesCatalog(t *testing.T) {
	t.Parallel()
	runner, ok := adapter.RunnerID(strings.Repeat("a", 32), code.ProtocolGemini)
	if !ok {
		t.Fatal("invalid runner fixture")
	}
	models := []string{"qwen-test", "chat-test"}
	for _, id := range []code.Adapter{code.AdapterOpenCodeGo, code.AdapterOpenDesignGo, runner} {
		reply, err := previewClients(strings.ToUpper(compatibilityProject), id, `["qwen-test","chat-test"]`)
		if err != nil || reply.Status != 200 {
			t.Fatalf("%s preview = %+v, %v", id, reply, err)
		}
		body, err := json.Marshal(reply.Body)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Models []struct {
				Model      string   `json:"model"`
				Native     []string `json:"native_clients"`
				Translated []string `json:"translated_clients"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &result); err != nil || len(result.Models) != len(models) {
			t.Fatalf("preview = %s, %v", body, err)
		}
		offers := client.Offers{{Adapter: id, Models: models}}
		for i, model := range models {
			row := result.Models[i]
			if row.Model != model || row.Native == nil || row.Translated == nil {
				t.Fatalf("missing or unordered compatibility data in %s", body)
			}
			for translation, got := range map[bool][]string{false: row.Native, true: row.Translated} {
				route := code.Route{Enabled: true, RevisionID: "published", Translation: translation, Models: []string{model}}
				catalog := client.Catalog(route, offers)
				var want []string
				if len(catalog) > 0 {
					want = catalog[0].Clients
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s %s translation=%t: got %v, want %v", id, model, translation, got, want)
				}
			}
		}
	}
}

func TestCodeClientCompatibilityValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		project string
		adapter code.Adapter
		models  string
		status  int
		field   string
	}{
		{"invalid", code.AdapterOpenCodeGo, `["m"]`, 422, "project_id"},
		{"0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602", code.AdapterOpenCodeGo, `["m"]`, 404, ""},
		{compatibilityProject, "magpie-chat-invalid", `["m"]`, 422, "adapter"},
		{compatibilityProject, code.AdapterOpenCodeGo, `[]`, 422, "models"},
		{compatibilityProject, code.AdapterOpenCodeGo, `["m","m"]`, 422, "models"},
		{compatibilityProject, code.AdapterOpenCodeGo, `["bad model"]`, 422, "models"},
	} {
		_, err := previewClients(tc.project, tc.adapter, tc.models)
		if refusal, ok := errors.AsType[*problem.Problem](err); !ok || refusal.Status != tc.status || refusal.Field != tc.field {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}
