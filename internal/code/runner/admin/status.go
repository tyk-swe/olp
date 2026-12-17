package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
)

type registryItem struct {
	Package     string   `json:"package"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"`
	Providers   []string `json:"providers"`
	AuthTypes   []string `json:"auth_types"`
	Origins     []string `json:"suggested_origins"`
}

func registryHints(pkg string) ([]string, []string) {
	key := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(pkg, "@magpie-community/"), "magpie-provider-"), "provider-")
	switch key {
	case "litellm":
		return []string{"api_key"}, []string{}
	case "openrouter":
		return []string{"api_key"}, []string{"https://openrouter.ai"}
	case "openai":
		return []string{"api_key"}, []string{"https://api.openai.com"}
	default:
		return []string{}, []string{}
	}
}

func registryItems(entries protocol.Registry) []registryItem {
	items := make([]registryItem, len(entries))
	for i, entry := range entries {
		authTypes, origins := registryHints(entry.Package)
		items[i] = registryItem{
			Package:     entry.Package,
			Name:        cmp.Or(entry.Name, entry.Package),
			Description: cmp.Or(entry.Summary.En, "Community provider"),
			Source:      "community:" + entry.Package,
			Providers:   append([]string{}, entry.Providers...), AuthTypes: authTypes, Origins: origins,
		}
	}
	return items
}

func (a *API) runtimeInfo(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	info := a.Orchestrator.RuntimeInfo(r.Context())
	return httpkit.OK(struct {
		Driver  string `json:"driver"`
		Enabled bool   `json:"enabled"`
		Healthy bool   `json:"healthy"`
		Idle    int64  `json:"idle_timeout_seconds"`
		Max     int    `json:"max_bundle_bytes"`
	}{cmp.Or(info.Kind, "none"), info.Enabled, info.Healthy, int64(info.IdleTimeout / time.Second), info.MaxBundleBytes}), nil
}

func (a *API) blocked(ctx context.Context, id string) []protocol.BlockedOriginEvent {
	if a.Proxy != nil {
		if events := a.Proxy.BlockedOrigins(ctx, id); events != nil {
			return events
		}
	}
	return []protocol.BlockedOriginEvent{}
}

type runnerState struct {
	state            protocol.RuntimeState
	online, signedIn bool
}

func (a *API) state(ctx context.Context, p authz.Principal, id string) (runnerState, error) {
	var project string
	var s runnerState
	err := a.server.Pool.QueryRow(ctx, `SELECT r.project_id::text,r.runtime_state,v.online,r.signed_in
 FROM olp.code_plugin_runners r JOIN olp.code_plugin_authority v ON v.id=r.id
 WHERE r.id=$1 AND r.owner_id=$2 AND v.authorized AND r.placement='managed' AND r.execution_mode='container'`, id, p.UserID()).Scan(&project, &s.state, &s.online, &s.signedIn)
	if err != nil {
		return runnerState{}, err
	}
	return s, p.Project(&project, authz.View)
}

func (a *API) logs(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := a.state(r.Context(), p, id); err != nil {
		return httpkit.Reply{}, err
	}
	logs, err := a.Orchestrator.Logs(r.Context(), id, 200)
	if err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(struct {
		runtime.Logs
		Blocked []protocol.BlockedOriginEvent `json:"blocked_origins"`
	}{logs, a.blocked(r.Context(), id)}), nil
}

func (a *API) events(w http.ResponseWriter, r *http.Request, p authz.Principal) error {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if _, err := a.state(ctx, p, id); err != nil {
		return err
	}
	events := a.Orchestrator.SubscribeEvents(ctx, id)
	w.Header().Set("Content-Type", "text/event-stream")
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for event := "initial"; ; {
		s, err := a.state(ctx, p, id)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: state\ndata: %q\n\nevent: online\ndata: %t\n\nevent: signed_in\ndata: %t\n\n", s.state, s.online, s.signedIn); err != nil {
			return err
		}
		if raw, ok := strings.CutPrefix(event, "blocked_origin:"); ok && json.Valid([]byte(raw)) {
			if _, err := fmt.Fprintf(w, "event: blocked_origin\ndata: %s\n\n", raw); err != nil {
				return err
			}
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			event = "refresh"
		case next, ok := <-events:
			if !ok {
				return nil
			}
			event = next
		}
	}
}
