//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/identity/keys"
	keysadmin "github.com/tyk-swe/olp/internal/identity/keys/admin"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestBudgetEditsPreserveOtherActiveWindows(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		keysadmin.NewAPI(server, keys.NewOverlapRecorder(pool, slog.New(slog.DiscardHandler)), security.auth).Register(mux)
		budgets.NewAPI(server, security.store.Installation).Register(mux)
	})
	mustExec(t, pool, `UPDATE olp.projects SET limit_templates='{"gold":{"total_cost_limit":"20","budget_duration":"1h"}}' WHERE id=$1`, project)
	create := func(path, params string) (string, string) {
		t.Helper()
		response := expectStatus(t, "create", client.call(t, http.MethodPost, path, "", fmt.Sprintf(`{"name":"Window test","project_id":%q,%s}`, project, params)), http.StatusCreated)
		var body struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(response.body, &body); err != nil || body.ID == "" {
			t.Fatalf("create %s: %v", path, err)
		}
		return body.ID, response.etag
	}
	group, etag := create("/api/v1/budget-groups", `"daily_cost_limit":"5"`)
	groupURL := "/api/v1/budget-groups/" + group
	changed := expectStatus(t, "attach group tier", client.call(t, http.MethodPatch, groupURL, etag, `{"limit_template":"gold"}`), http.StatusOK)
	anchor := func() time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(t.Context(), "SELECT total_anchor_at FROM olp.budget_groups WHERE id=$1", group).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := anchor()
	expectStatus(t, "rename group", client.call(t, http.MethodPatch, groupURL, changed.etag, `{"name":"Renamed"}`), http.StatusOK)
	if !before.Equal(anchor()) {
		t.Fatal("rename moved a template-backed group window")
	}

	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	key, etag := create("/api/v1/api-keys", fmt.Sprintf(`"allow_all_routes":true,"end_user_source":"header","end_user_policy":{"overrides":{%q:{"total_cost_limit":"8"},%q:{"daily_cost_limit":"4"}}}`, a, b))
	mustExec(t, pool, `UPDATE olp.end_user_accounts SET total_anchor_at=now()-interval '2 hours' WHERE api_key_id=$1 AND end_user_digest=$2`, key, a)
	expectStatus(t, "add another user's total", client.call(t, http.MethodPatch, "/api/v1/api-keys/"+key, etag, fmt.Sprintf(`{"end_user_policy":{"overrides":{%q:{"total_cost_limit":"8"},%q:{"total_cost_limit":"12"}}}}`, a, b)), http.StatusOK)
	var correct bool
	if err := pool.QueryRow(t.Context(), `SELECT count(*)=2 AND bool_and(total_anchor_at IS NOT NULL AND
 (total_anchor_at<now()-interval '1 hour')=(end_user_digest=$2)) FROM olp.end_user_accounts WHERE api_key_id=$1`, key, a).Scan(&correct); err != nil || !correct {
		t.Fatalf("expected only the newly budgeted user to receive a fresh window: %v", err)
	}
}
