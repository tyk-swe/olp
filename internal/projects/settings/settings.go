package settings

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails/publication"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/retention/periods"
)

const (
	SettingHealthFailureThreshold          = "health.failure_threshold"
	SettingHealthFailureWindowSeconds      = "health.failure_window_seconds"
	SettingHealthCircuitOpenSeconds        = "health.circuit_open_seconds"
	SettingHealthRateLimitCooldownSeconds  = "health.rate_limit_cooldown_seconds"
	SettingHealthMaxCooldownSeconds        = "health.max_cooldown_seconds"
	SettingHealthCredentialCooldownSeconds = "health.credential_cooldown_seconds"
)

var defaultInstallationSettings = []struct{ key, value string }{
	{periods.RequestKey, strconv.Itoa(periods.DefaultRequestDays)},
	{"trace_url_template", ""},
	{periods.UsageKey, strconv.Itoa(periods.DefaultUsageDays)},
	{periods.AuditKey, strconv.Itoa(periods.DefaultAuditDays)},
	{"limits.valkey_unavailable", "fail_closed"},
	{"budgets.time_zone", "UTC"},
	{"guardrails.stream_window_bytes", "65536"},
	{SettingHealthFailureThreshold, strconv.Itoa(routing.DefaultHealthFailureThreshold)},
	{SettingHealthFailureWindowSeconds, strconv.FormatInt(routing.DefaultHealthFailureWindowSeconds, 10)},
	{SettingHealthCircuitOpenSeconds, strconv.FormatInt(routing.DefaultHealthCircuitOpenSeconds, 10)},
	{SettingHealthRateLimitCooldownSeconds, strconv.FormatInt(routing.DefaultHealthRateLimitCooldownSeconds, 10)},
	{SettingHealthMaxCooldownSeconds, strconv.FormatInt(routing.DefaultHealthMaxCooldownSeconds, 10)},
	{SettingHealthCredentialCooldownSeconds, strconv.FormatInt(routing.DefaultHealthCredentialCooldownSeconds, 10)},
	{"auth.mfa_required", "false"},
	{"auth.local_login_enabled", "true"},
	{"export.denied_fields", "[]"},
}

func SeedDefaults(ctx context.Context, tx pgx.Tx, userID string) error {
	for _, setting := range defaultInstallationSettings {
		if _, err := tx.Exec(ctx, "INSERT INTO olp.settings(key,value,etag,updated_by) VALUES($1,$2,$3,$4)", setting.key, setting.value, ids.New(), userID); err != nil {
			return err
		}
	}
	return nil
}

func SetLocalMFARequired(ctx context.Context, tx pgx.Tx, p authz.Principal, required bool) error {
	var current string
	if err := tx.QueryRow(ctx, "SELECT value FROM olp.settings WHERE key='auth.mfa_required' FOR UPDATE").Scan(&current); err != nil {
		return err
	}
	desired := strconv.FormatBool(required)
	if current == desired {
		return nil
	}
	if err := p.Authorize(authz.Access); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE olp.settings SET value=$1,etag=$2,updated_by=$3,updated_at=now() WHERE key='auth.mfa_required'", desired, ids.New(), p.UserID())
	return err
}

const settingJSON = `to_jsonb(s)||CASE WHEN s.key='budgets.time_zone' THEN jsonb_build_object('calendar',olp.budget_calendar_status(now())) ELSE '{}'::jsonb END`

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	items, err := database.QueryJSON(r.Context(), a.server.Pool, "SELECT "+settingJSON+" FROM olp.settings s ORDER BY key")
	return httpkit.OK(map[string]any{"items": items}), err
}

func (a *API) get(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var err error
	var data []byte
	var etag string
	err = a.server.Pool.QueryRow(r.Context(), "SELECT "+settingJSON+",etag::text FROM olp.settings s WHERE key=$1", r.PathValue("key")).Scan(&data, &etag)
	return httpkit.Detail(json.RawMessage(data), etag), err
}

func (a *API) update(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input struct {
		Value string `json:"value"`
	}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	key := r.PathValue("key")
	switch key {
	case "trace_url_template":
		if !validTraceURLTemplate(input.Value) {
			return httpkit.Reply{}, problem.Invalid("value", "Use an HTTP or HTTPS URL with {trace_id}, or leave it empty.")
		}
	case periods.RequestKey, periods.UsageKey, periods.AuditKey:
		if _, ok := periods.ParseDays(input.Value); !ok {
			return httpkit.Reply{}, problem.Invalid("value", "Use an integer from 1 to 3650.")
		}
	case "guardrails.stream_window_bytes":
		n, err := strconv.Atoi(input.Value)
		if err != nil || n < 256 || n > 1<<20 {
			return httpkit.Reply{}, problem.Invalid("value", "Use a byte window between 256 and 1048576.")
		}
	case SettingHealthFailureThreshold,
		SettingHealthFailureWindowSeconds,
		SettingHealthCircuitOpenSeconds,
		SettingHealthRateLimitCooldownSeconds,
		SettingHealthMaxCooldownSeconds,
		SettingHealthCredentialCooldownSeconds:
		if err := ValidateHealthSetting(key, input.Value); err != nil {
			return httpkit.Reply{}, err
		}
	case "budgets.time_zone":
		if err := ValidateBudgetTimeZone(input.Value); err != nil {
			return httpkit.Reply{}, problem.Invalid("value", "Use a supported IANA time zone.")
		}
	case "limits.valkey_unavailable":
		if input.Value != "fail_open" && input.Value != "fail_closed" {
			return httpkit.Reply{}, problem.Invalid("value", "Use fail_open or fail_closed.")
		}
	case "auth.local_login_enabled", "auth.mfa_required":
		if input.Value != "true" && input.Value != "false" {
			return httpkit.Reply{}, problem.Invalid("value", "Use true or false.")
		}
	default:
		return httpkit.Reply{}, problem.Fail(404, "not_found", "This setting does not exist.")
	}
	return access.Transact(a.server, r, settingPlan(key), func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, settingChangeable(r, tx, p, key)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		reply, err := a.store(r, tx, p, key, input.Value)
		return reply, access.Event{Action: "setting.update", Resource: "setting", ID: key}, err
	})
}

func settingChangeable(r *http.Request, tx pgx.Tx, p authz.Principal, key string) error {
	needs := map[string]authz.Operation{"auth.local_login_enabled": authz.LocalLogin, "auth.mfa_required": authz.Access}
	if operation, restricted := needs[key]; restricted {
		if err := p.Authorize(operation); err != nil {
			return err
		}
	}
	var etag string
	if err := tx.QueryRow(r.Context(), "SELECT etag::text FROM olp.settings WHERE key=$1 FOR UPDATE", key).Scan(&etag); err != nil {
		return err
	}
	return httpkit.Match(r, etag)
}

func (a *API) store(r *http.Request, tx pgx.Tx, p authz.Principal, key, value string) (httpkit.Reply, error) {
	if key == "budgets.time_zone" {
		if _, err := tx.Exec(r.Context(), "SELECT olp.schedule_budget_zone($1,now())", value); err != nil {
			return httpkit.Reply{}, err
		}
	}
	etag := ids.New()
	if _, err := tx.Exec(r.Context(), "UPDATE olp.settings SET value=$1,etag=$2,updated_by=$3,updated_at=now() WHERE key=$4", value, etag, p.UserID(), key); err != nil {
		return httpkit.Reply{}, err
	}
	if key == "auth.local_login_enabled" {
		if err := a.ownerCheck(r.Context(), tx, a.server.LocalLoginDisabled()); err != nil {
			return httpkit.Reply{}, err
		}
	}
	if key == "guardrails.stream_window_bytes" && a.runtimePublisher != nil {
		if err := a.runtimePublisher(r.Context(), tx, p.UserID()); err != nil {
			return httpkit.Reply{}, publication.FieldError(err, "value", "The window is incompatible with published guardrails.")
		}
	}
	if isHealthSetting(key) && a.runtimePublisher != nil {
		if err := a.runtimePublisher(r.Context(), tx, p.UserID()); err != nil {
			return httpkit.Reply{}, err
		}
	}
	var data []byte
	err := tx.QueryRow(r.Context(), "SELECT "+settingJSON+" FROM olp.settings s WHERE key=$1", key).Scan(&data)
	return httpkit.Detail(json.RawMessage(data), etag), err
}

func validTraceURLTemplate(value string) bool {
	if value == "" {
		return true
	}
	const placeholder = "{trace_id}"
	if !strings.Contains(value, placeholder) {
		return false
	}
	resolved := strings.ReplaceAll(value, placeholder, "0123456789abcdef0123456789abcdef")
	parsed, err := url.Parse(resolved)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(parsed.Path+parsed.Fragment, "{}") || strings.ContainsAny(resolved, "\\ \t\r\n") {
		return false
	}
	if parsed.Port() == "" {
		return true
	}
	_, portErr := strconv.ParseUint(parsed.Port(), 10, 16)
	return portErr == nil
}

func settingPlan(key string) access.WritePlan {
	plan := access.Change("settings", key)
	switch key {
	case "auth.mfa_required", "auth.local_login_enabled":
		return plan.Directory().Owners()
	case "guardrails.stream_window_bytes",
		SettingHealthFailureThreshold,
		SettingHealthFailureWindowSeconds,
		SettingHealthCircuitOpenSeconds,
		SettingHealthRateLimitCooldownSeconds,
		SettingHealthMaxCooldownSeconds,
		SettingHealthCredentialCooldownSeconds:
		return plan.Publish()
	default:
		return plan
	}
}

func isHealthSetting(key string) bool {
	switch key {
	case SettingHealthFailureThreshold,
		SettingHealthFailureWindowSeconds,
		SettingHealthCircuitOpenSeconds,
		SettingHealthRateLimitCooldownSeconds,
		SettingHealthMaxCooldownSeconds,
		SettingHealthCredentialCooldownSeconds:
		return true
	default:
		return false
	}
}

func ValidateHealthSetting(key, value string) error {
	switch key {
	case SettingHealthFailureThreshold:
		n, err := strconv.Atoi(value)
		if err != nil || n < routing.MinHealthFailureThreshold || n > routing.MaxHealthFailureThreshold {
			return problem.Invalid("value", "Use an integer from 1 to 1000.")
		}
		return nil
	case SettingHealthFailureWindowSeconds,
		SettingHealthCircuitOpenSeconds,
		SettingHealthRateLimitCooldownSeconds,
		SettingHealthMaxCooldownSeconds,
		SettingHealthCredentialCooldownSeconds:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < routing.MinHealthDurationSeconds || n > routing.MaxHealthDurationSeconds {
			return problem.Invalid("value", "Use an integer from 1 to 3600 seconds.")
		}
		return nil
	default:
		return problem.Fail(404, "not_found", "This setting does not exist.")
	}
}
