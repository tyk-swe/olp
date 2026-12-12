package publication

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const revisionColumns = "v.id::text,g.id::text,COALESCE(g.project_id::text,'installation'),g.name,g.type,v.configuration,v.timeout_ms,v.on_error,v.revision"

type NamedPolicyRevision struct {
	ID     string
	Name   string
	Active bool
}

func columns(d *guardrails.Revision) []any {
	return []any{&d.ID, &d.GuardrailID, &d.ProjectID, &d.Name, &d.Type, &d.Configuration, &d.TimeoutMS, &d.OnError, &d.Revision}
}

func scanRevision(row pgx.CollectableRow) (guardrails.Revision, error) {
	var d guardrails.Revision
	return d, row.Scan(columns(&d)...)
}

func collect[T any](ctx context.Context, q database.Queryer, sql string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

func index[T, V any](values []T, entry func(T) (string, V)) map[string]V {
	out := make(map[string]V, len(values))
	for _, value := range values {
		key, v := entry(value)
		out[key] = v
	}
	return out
}

func revisionEntry(d guardrails.Revision) (string, guardrails.Revision) { return d.ID, d }

func ReadRevisions(ctx context.Context, q database.Queryer, ids []string) (map[string]guardrails.Revision, error) {
	revisions, err := collect(ctx, q, "SELECT "+revisionColumns+" FROM olp.guardrails g JOIN olp.guardrail_revisions v ON v.guardrail_id=g.id WHERE v.id=ANY($1::uuid[])", scanRevision, ids)
	if err != nil {
		return nil, err
	}
	return index(revisions, revisionEntry), nil
}

func ReadActiveRevisions(ctx context.Context, q database.Queryer) ([]guardrails.Revision, error) {
	return collect(ctx, q, "SELECT "+revisionColumns+" FROM olp.guardrails g JOIN olp.guardrail_revisions v ON v.id=g.active_revision_id WHERE g.retired_at IS NULL", scanRevision)
}

func ReadNamedPolicyRevisions(ctx context.Context, q database.Queryer) ([]NamedPolicyRevision, error) {
	return collect(ctx, q, `SELECT v.id::text,p.name,(v.id=p.active_revision_id) FROM olp.guardrail_policies p JOIN olp.guardrail_policy_revisions v ON v.policy_id=p.id
 WHERE (p.retired_at IS NULL AND v.id=p.active_revision_id) OR v.id IN(SELECT policy_revision_id FROM olp.guardrail_attachments UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments)`, pgx.RowToStructByPos[NamedPolicyRevision])
}

func ReadRegistry(ctx context.Context, q database.Queryer) (*guardrails.Registry, error) {
	var unactivated bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM olp.guardrail_attachments a LEFT JOIN olp.guardrail_policy_revision_activations v ON v.revision_id=a.policy_revision_id WHERE v.revision_id IS NULL
 UNION ALL
 SELECT 1 FROM olp.guardrail_draft_attachments d LEFT JOIN olp.guardrail_policy_revision_activations v ON v.revision_id=d.policy_revision_id WHERE v.revision_id IS NULL
 UNION ALL
 SELECT 1 FROM olp.guardrail_policy_revisions p CROSS JOIN LATERAL jsonb_array_elements(p.entries) e LEFT JOIN olp.guardrail_revision_activations a ON a.revision_id=(e->>'revision_id')::uuid
 WHERE a.revision_id IS NULL AND (p.id IN(SELECT active_revision_id FROM olp.guardrail_policies) OR p.id IN(SELECT policy_revision_id FROM olp.guardrail_attachments UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments))
 )`).Scan(&unactivated); err != nil {
		return nil, err
	}
	if unactivated {
		return nil, &Incompatibility{Cause: errors.New("activate referenced guardrail and policy revisions before publication")}
	}
	definitions, err := collect(ctx, q, "SELECT "+revisionColumns+` FROM olp.guardrails g JOIN olp.guardrail_revisions v ON v.guardrail_id=g.id
 WHERE v.id=g.active_revision_id OR v.id IN (SELECT (entry->>'revision_id')::uuid FROM olp.guardrail_policy_revisions p,
 jsonb_array_elements(p.entries) entry WHERE p.id IN (SELECT active_revision_id FROM olp.guardrail_policies UNION SELECT policy_revision_id FROM olp.guardrail_attachments UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments))`, scanRevision)
	if err != nil {
		return nil, err
	}
	if err = requirePublishable(ctx, q, definitions); err != nil {
		return nil, err
	}
	policies, err := collect(ctx, q, `SELECT v.id::text,p.id::text,COALESCE(p.project_id::text,'installation'),p.name,v.revision,v.entries FROM olp.guardrail_policies p JOIN olp.guardrail_policy_revisions v ON v.policy_id=p.id
 WHERE v.id=p.active_revision_id OR v.id IN (SELECT policy_revision_id FROM olp.guardrail_attachments UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments)`, pgx.RowToStructByPos[guardrails.PolicyRevision])
	if err != nil {
		return nil, err
	}
	attachments, err := collect(ctx, q, "SELECT id::text,scope,COALESCE(scope_id::text,'installation'),policy_revision_id::text,position FROM olp.guardrail_attachments ORDER BY position,id", pgx.RowToStructByPos[guardrails.Attachment])
	if err != nil {
		return nil, err
	}
	organizations, err := collect(ctx, q, "SELECT id::text,organization_id::text FROM olp.projects WHERE organization_id IS NOT NULL", pgx.RowToStructByPos[projectOrganization])
	if err != nil {
		return nil, err
	}
	window, err := streamWindow(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(definitions) == 0 && len(policies) == 0 && len(attachments) == 0 {
		return nil, nil
	}
	r := &guardrails.Registry{
		Definitions:          index(definitions, revisionEntry),
		Policies:             index(policies, func(p guardrails.PolicyRevision) (string, guardrails.PolicyRevision) { return p.ID, p }),
		Attachments:          attachments,
		ProjectOrganizations: index(organizations, func(o projectOrganization) (string, string) { return o.Project, o.Organization }),
		WindowBytes:          window,
	}
	return r, nil
}

type projectOrganization struct{ Project, Organization string }

func requirePublishable(ctx context.Context, q database.Queryer, definitions []guardrails.Revision) error {
	var credentials, owners, digests, plugins []string
	for _, d := range definitions {
		if strings.HasPrefix(string(d.Type), "builtin.") {
			continue
		}
		spec, err := guardrails.ParseRevision(d)
		if err != nil {
			return &Incompatibility{Cause: err}
		}
		for _, id := range spec.References().IDs() {
			credentials, owners = append(credentials, id), append(owners, d.ProjectID)
		}
		if plugin, ok := spec.(guardrails.PluginSpec); ok {
			digests, plugins = append(digests, plugin.Version), append(plugins, plugin.ID)
		}
	}
	if len(credentials) == 0 && len(digests) == 0 {
		return nil
	}
	var stray, unapproved bool
	if err := q.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM unnest($1::text[],$2::text[]) r(id,owner) WHERE NOT EXISTS(SELECT 1 FROM olp.guardrail_credentials c WHERE c.id::text=r.id AND COALESCE(c.project_id::text,'installation')=r.owner)),
 EXISTS(SELECT 1 FROM unnest($3::text[],$4::text[]) r(digest,name) WHERE NOT EXISTS(SELECT 1 FROM olp.plugins p WHERE p.digest=r.digest AND p.approved_at IS NOT NULL AND p.manifest->>'name'=r.name AND p.manifest->'capabilities'->>'guardrail'='true'))`,
		credentials, owners, digests, plugins).Scan(&stray, &unapproved); err != nil {
		return err
	}
	if stray {
		return &Incompatibility{Cause: errors.New("guardrail credential boundary mismatch")}
	}
	if unapproved {
		return &Incompatibility{Cause: errors.New("guardrail requires its approved confined plugin build")}
	}
	return nil
}

func streamWindow(ctx context.Context, q database.Queryer) (int, error) {
	var raw string
	if err := q.QueryRow(ctx, "SELECT COALESCE((SELECT value FROM olp.settings WHERE key='guardrails.stream_window_bytes'),'65536')").Scan(&raw); err != nil {
		return 0, err
	}
	var number int
	if json.Unmarshal([]byte(raw), &number) == nil {
		return number, nil
	}
	if parsed, err := strconv.Atoi(raw); err == nil {
		return parsed, nil
	}
	return 0, nil
}
