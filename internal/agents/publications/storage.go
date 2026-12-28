package publications

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

func Load(ctx context.Context, q database.Queryer, id, kind string, lock bool) (*agent.Publication, error) {
	query := `SELECT id::text,kind,project_id::text,name,etag::text,draft,latest_revision_id::text,retired FROM olp.agent_publications WHERE id=$1 AND kind=$2`
	if lock {
		query += " FOR UPDATE"
	}
	p := &agent.Publication{}
	err := q.QueryRow(ctx, query, id, kind).Scan(&p.ID, &p.Kind, &p.ProjectID, &p.Name, &p.ETag, &p.Draft, &p.RevisionID, &p.Retired)
	return p, err
}

func LoadPromptLabels(ctx context.Context, q database.Queryer, publicationID string) (map[string][]agent.PromptLabelTarget, error) {
	rows, err := q.Query(ctx, `SELECT label,revision_id::text,weight FROM olp.prompt_labels WHERE publication_id=$1 ORDER BY label,weight DESC,revision_id`, publicationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]agent.PromptLabelTarget)
	for rows.Next() {
		var label, revID string
		var weight int
		if err := rows.Scan(&label, &revID, &weight); err != nil {
			return nil, err
		}
		out[label] = append(out[label], agent.PromptLabelTarget{RevisionID: revID, Weight: weight})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func validateEndpoint(d agent.Draft, policy *egress.Policy) error {
	if d.Agent == nil {
		return nil
	}
	if policy == nil {
		return problem.Fail(503, "egress_policy_unavailable", "Agent registration requires an egress policy.")
	}
	u, err := policy.ValidateEndpoint(d.Agent.Endpoint)
	if err != nil || u.String() != d.Agent.Endpoint {
		return problem.Invalid("endpoint", "Use a canonical endpoint permitted by provider egress policy.")
	}
	return nil
}

func SaveDraft(ctx context.Context, tx pgx.Tx, actor string, current *agent.Publication, kind string, input agent.Draft, policy *egress.Policy) (agent.Publication, error) {
	draft := agent.NormalizeDraft(input)
	if err := draft.Validate(kind); err != nil {
		return agent.Publication{}, problem.Invalid("draft", err.Error())
	}
	if err := validateEndpoint(draft, policy); err != nil {
		return agent.Publication{}, err
	}
	if kind == "prompt" {
		selfID := ""
		if current != nil {
			selfID = current.ID
		}
		if err := ValidatePromptPartials(ctx, tx, selfID, draft); err != nil {
			return agent.Publication{}, err
		}
	}
	if current == nil {
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM olp.agent_publications WHERE project_id=$1 AND NOT retired`, draft.ProjectID).Scan(&count); err != nil {
			return agent.Publication{}, err
		}
		if count >= 256 {
			return agent.Publication{}, problem.Invalid("name", "This project has reached its publication limit.")
		}
		next := agent.Publication{ID: ids.New(), ProjectID: draft.ProjectID, Kind: kind, Name: draft.Name, Draft: draft, ETag: ids.New()}
		_, err := tx.Exec(ctx, `INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES($1,$2,$3,$4,$5,$6,$7)`, next.ID, next.ProjectID, next.Kind, next.Name, next.Draft, next.ETag, actor)
		return next, err
	}
	if current.ProjectID != draft.ProjectID || current.Kind != kind || current.Retired {
		return agent.Publication{}, problem.Fail(409, "publication_immutable", "Ownership and retired history cannot be changed.")
	}
	if current.Draft.Agent != nil && draft.Agent != nil && current.Draft.Agent.Endpoint != draft.Agent.Endpoint {
		before, after := current.Draft.Agent, draft.Agent
		if before.CredentialID != nil && after.CredentialID != nil && *before.CredentialID == *after.CredentialID {
			return agent.Publication{}, problem.Invalid("credential_id", "Replace or remove the credential when changing the endpoint.")
		}
		if before.OAuth != nil && after.OAuth != nil {
			return agent.Publication{}, problem.Invalid("oauth", "Remove the OAuth credential before changing the endpoint, then enroll a new grant.")
		}
	}
	next := agent.Publication{ID: current.ID, ProjectID: draft.ProjectID, Kind: kind, Name: draft.Name, Draft: draft, ETag: ids.New(), RevisionID: current.RevisionID, Labels: current.Labels}
	_, err := tx.Exec(ctx, `UPDATE olp.agent_publications SET name=$2,draft=$3,etag=$4 WHERE id=$1`, next.ID, next.Name, next.Draft, next.ETag)
	return next, err
}

// ValidateReferences rechecks immutable pins and live registration ownership
// inside the publication transaction. It never contacts a provider or MCP peer.
func ValidateReferences(ctx context.Context, tx database.Queryer, kind string, d agent.Draft) error {
	if err := d.Validate(kind); err != nil {
		return problem.Invalid("draft", err.Error())
	}
	if kind == "prompt" {
		if err := ValidatePromptPartials(ctx, tx, "", d); err != nil {
			return err
		}
	}
	if d.Toolset != nil {
		for _, tool := range d.Toolset.Tools {
			var tools []routing.MCPTool
			var digest string
			err := tx.QueryRow(ctx, `SELECT v.tools,v.digest FROM olp.mcp_server_revisions v JOIN olp.mcp_servers s ON s.id=v.server_id WHERE v.id=$1 AND s.id=$2 AND s.project_id=$3 AND s.enabled AND s.retired_at IS NULL AND s.latest_revision_id=v.id FOR SHARE OF s`, tool.RevisionID, tool.ServerID, d.ProjectID).Scan(&tools, &digest)
			if err != nil || digest != tool.CatalogDigest {
				return problem.Invalid("toolset", "A pinned server revision is unavailable in this project.")
			}
			found := false
			for _, t := range tools {
				if t.Name == tool.Name {
					found = true
					break
				}
			}
			if !found {
				return problem.Invalid("toolset", "A selected tool is not in its pinned catalog.")
			}
		}
	}
	if d.Agent != nil {
		for _, id := range d.Agent.ToolsetRevisions {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.id=$1 AND p.project_id=$2 AND v.kind='toolset' AND NOT p.retired)`, id, d.ProjectID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return problem.Invalid("toolset_revisions", "Use published toolsets in this project.")
			}
		}
		for _, id := range d.Agent.RouteRevisions {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.route_revisions v JOIN olp.routes r ON r.id=v.route_id WHERE v.id=$1 AND r.project_id=$2 AND r.retired_at IS NULL)`, id, d.ProjectID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return problem.Invalid("route_revisions", "Use published route revisions in this project.")
			}
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.pricing_revisions WHERE id=$1)`, d.Agent.PricingRevisionID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return problem.Invalid("pricing_revision_id", "Use an installed immutable pricing revision.")
		}
		if d.Agent.CredentialID != nil {
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.secrets s JOIN olp.agent_credentials c ON c.id=s.id WHERE s.id=$1 AND s.purpose=$2 AND c.project_id=$3 AND c.entra_client=$4)`, *d.Agent.CredentialID, secrets.AgentCredential, d.ProjectID, d.Agent.OAuth != nil && d.Agent.OAuth.EntraOBO != nil).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return problem.Invalid("credential_id", "The agent credential is unavailable.")
			}
		}
	}
	return nil
}

func Publish(ctx context.Context, tx pgx.Tx, actor string, publication agent.Publication) (agent.Publication, error) {
	draft := agent.NormalizeDraft(publication.Draft)
	if err := validatePublication(ctx, tx, publication, draft); err != nil {
		return agent.Publication{}, err
	}
	revision, err := publishRevision(ctx, tx, actor, publication, draft)
	if err != nil {
		return agent.Publication{}, err
	}
	next := selectedRevision(publication, draft, revision, ids.New())
	_, updateErr := tx.Exec(ctx, `UPDATE olp.agent_publications SET latest_revision_id=$2,etag=$3 WHERE id=$1`, next.ID, revision, next.ETag)
	return next, updateErr
}

func EnsureRetainedRevision(ctx context.Context, tx pgx.Tx, actor string, publication agent.Publication) (agent.Publication, error) {
	draft := agent.NormalizeDraft(publication.Draft)
	if publication.Retired {
		return agent.Publication{}, problem.Fail(409, "publication_retired", "Retired publications cannot be promoted.")
	}
	existing, found, err := RevisionIDByDigest(ctx, tx, publication.ID, agent.DraftDigest(draft))
	if err != nil {
		return agent.Publication{}, err
	}
	if found {
		return selectedRevision(publication, draft, existing, publication.ETag), nil
	}
	if err := validatePublication(ctx, tx, publication, draft); err != nil {
		return agent.Publication{}, err
	}
	revision, err := insertRevision(ctx, tx, actor, publication, draft)
	if err != nil {
		return agent.Publication{}, err
	}
	return selectedRevision(publication, draft, revision, publication.ETag), nil
}

func selectedRevision(publication agent.Publication, draft agent.Draft, revision, etag string) agent.Publication {
	return agent.Publication{ID: publication.ID, Kind: publication.Kind, ProjectID: publication.ProjectID, Name: publication.Name, Draft: draft, ETag: etag, RevisionID: &revision, Retired: publication.Retired, Labels: publication.Labels}
}

func validatePublication(ctx context.Context, tx pgx.Tx, publication agent.Publication, draft agent.Draft) error {
	if publication.Retired {
		return problem.Fail(409, "publication_retired", "Retired publications cannot be promoted.")
	}
	if draft.Agent != nil && draft.Agent.OAuth != nil && draft.Agent.OAuth.EntraOBO != nil && draft.Agent.CredentialID == nil {
		return problem.Invalid("entra_client_secret", "Supply the Entra client secret before publishing.")
	}
	if publication.Kind == "prompt" {
		if err := ValidatePromptPartials(ctx, tx, publication.ID, draft); err != nil {
			return err
		}
	}
	return ValidateReferences(ctx, tx, publication.Kind, draft)
}

// ValidatePromptPartials verifies that all {{> publication_id@revision_id}} and
// {{> publication_id@label}} partial references resolve to active prompts in the
// same project, form an acyclic graph, and stay within prompts.MaxPartialDepth.
func ValidatePromptPartials(ctx context.Context, tx database.Queryer, selfPublicationID string, d agent.Draft) error {
	if d.Prompt == nil {
		return nil
	}
	refs, err := prompts.ExtractPartialRefs(d.Prompt.Messages)
	if err != nil {
		return problem.Invalid("prompt", err.Error())
	}
	if len(refs) == 0 {
		return nil
	}
	stack := make(map[string]bool)
	if selfPublicationID != "" {
		stack[selfPublicationID] = true
	}
	return validatePartialGraph(ctx, tx, d.ProjectID, refs, 1, stack)
}

func validatePartialGraph(ctx context.Context, tx database.Queryer, projectID string, refs []prompts.PartialRef, depth int, stack map[string]bool) error {
	if depth > prompts.MaxPartialDepth {
		return problem.Invalid("prompt", "Partial include depth exceeds the maximum of 3 levels.")
	}
	for _, ref := range refs {
		if stack[ref.PublicationID] {
			return problem.Invalid("prompt", "Circular partial reference detected for "+ref.PublicationID+".")
		}
		targets, err := loadPartialTargets(ctx, tx, projectID, ref)
		if err != nil {
			return err
		}
		stack[ref.PublicationID] = true
		for _, target := range targets {
			if target.Prompt == nil {
				delete(stack, ref.PublicationID)
				return problem.Invalid("prompt", "Referenced partial "+ref.String()+" is not a valid prompt.")
			}
			childRefs, err := prompts.ExtractPartialRefs(target.Prompt.Messages)
			if err != nil {
				delete(stack, ref.PublicationID)
				return problem.Invalid("prompt", err.Error())
			}
			if len(childRefs) > 0 {
				if err := validatePartialGraph(ctx, tx, projectID, childRefs, depth+1, stack); err != nil {
					delete(stack, ref.PublicationID)
					return err
				}
			}
		}
		delete(stack, ref.PublicationID)
	}
	return nil
}

func loadPartialTargets(ctx context.Context, tx database.Queryer, projectID string, ref prompts.PartialRef) ([]agent.Draft, error) {
	if ref.RevisionID != "" {
		var draft agent.Draft
		err := tx.QueryRow(ctx, `SELECT v.definition FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.id=$1 AND v.publication_id=$2 AND p.project_id=$3 AND v.kind='prompt' AND NOT p.retired`, ref.RevisionID, ref.PublicationID, projectID).Scan(&draft)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, problem.Invalid("prompt", "Referenced partial "+ref.String()+" was not found in this project.")
			}
			return nil, err
		}
		return []agent.Draft{draft}, nil
	}
	rows, err := tx.Query(ctx, `SELECT v.definition FROM olp.prompt_labels l JOIN olp.agent_publication_revisions v ON v.id=l.revision_id JOIN olp.agent_publications p ON p.id=v.publication_id WHERE l.publication_id=$1 AND l.label=$2 AND p.project_id=$3 AND v.kind='prompt' AND NOT p.retired`, ref.PublicationID, ref.Label, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []agent.Draft
	for rows.Next() {
		var draft agent.Draft
		if err := rows.Scan(&draft); err != nil {
			return nil, err
		}
		targets = append(targets, draft)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, problem.Invalid("prompt", "Referenced partial "+ref.String()+" was not found in this project.")
	}
	return targets, nil
}

func publishRevision(ctx context.Context, tx pgx.Tx, actor string, p agent.Publication, draft agent.Draft) (string, error) {
	digest := agent.DraftDigest(draft)
	existing, found, err := RevisionIDByDigest(ctx, tx, p.ID, digest)
	if err != nil || found {
		return existing, err
	}
	return insertRevision(ctx, tx, actor, p, draft)
}

func insertRevision(ctx context.Context, tx pgx.Tx, actor string, p agent.Publication, draft agent.Draft) (string, error) {
	digest := agent.DraftDigest(draft)
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM olp.agent_publication_revisions WHERE publication_id=$1`, p.ID).Scan(&count); err != nil {
		return "", err
	}
	if count >= 32 {
		return "", problem.Invalid("revision", "This publication has reached its immutable revision limit.")
	}
	var created string
	insertErr := tx.QueryRow(ctx, `INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(publication_id,digest) DO NOTHING RETURNING id::text`, ids.New(), p.ID, p.ProjectID, p.Kind, draft, digest, actor).Scan(&created)
	if !errors.Is(insertErr, pgx.ErrNoRows) {
		return created, insertErr
	}
	var concurrent string
	lookupErr := tx.QueryRow(ctx, `SELECT id::text FROM olp.agent_publication_revisions WHERE publication_id=$1 AND digest=$2`, p.ID, digest).Scan(&concurrent)
	return concurrent, lookupErr
}

func LoadRevision(ctx context.Context, q database.Queryer, publication, id string) (agent.Revision, error) {
	var v agent.Revision
	var weights map[string]int
	err := q.QueryRow(ctx, `SELECT v.id::text,v.publication_id::text,v.project_id::text,v.kind,v.digest,v.definition,COALESCE(p.latest_revision_id=v.id,false),COALESCE((SELECT array_agg(label ORDER BY label) FROM olp.prompt_labels WHERE publication_id=p.id AND revision_id=v.id),'{}'::text[]),COALESCE((SELECT jsonb_object_agg(label,weight) FROM olp.prompt_labels WHERE publication_id=p.id AND revision_id=v.id),'{}'::jsonb) FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.publication_id=$1 AND v.id=$2`, publication, id).Scan(&v.ID, &v.PublicationID, &v.ProjectID, &v.Kind, &v.Digest, &v.Definition, &v.Current, &v.Labels, &weights)
	if len(weights) > 0 {
		v.LabelWeights = weights
	}
	return v, err
}

func SetLabel(ctx context.Context, tx pgx.Tx, p agent.Publication, label, revision, etag string) error {
	return SetLabelTargets(ctx, tx, p, label, []agent.PromptLabelTarget{{RevisionID: revision, Weight: 100}}, false, etag)
}

func SetLabelTargets(ctx context.Context, tx pgx.Tx, p agent.Publication, label string, targets []agent.PromptLabelTarget, allowIncompatibleVariables bool, etag string) error {
	if p.Kind != "prompt" || p.Retired || (label != "staging" && label != "production") {
		return problem.Invalid("label", "Use production or staging on an active prompt.")
	}
	if len(targets) == 0 || len(targets) > 10 {
		return problem.Invalid("targets", "Provide between 1 and 10 target revisions.")
	}
	seen := make(map[string]bool, len(targets))
	totalWeight := 0
	revisions := make([]agent.Revision, 0, len(targets))
	for _, target := range targets {
		if !ids.Valid(target.RevisionID) || seen[target.RevisionID] {
			return problem.Invalid("targets", "Each target must reference a unique published revision UUID.")
		}
		if target.Weight < 1 || target.Weight > 100 {
			return problem.Invalid("targets", "Each target weight must be an integer between 1 and 100.")
		}
		seen[target.RevisionID] = true
		totalWeight += target.Weight
		rev, err := LoadRevision(ctx, tx, p.ID, target.RevisionID)
		if err != nil {
			return problem.Invalid("revision_id", "Use a revision of this prompt.")
		}
		revisions = append(revisions, rev)
	}
	if totalWeight != 100 {
		return problem.Invalid("targets", "Target weights must sum to 100.")
	}
	if len(revisions) > 1 && !allowIncompatibleVariables {
		if err := agent.ValidatePromptVariableCompatibility(revisions); err != nil {
			return problem.Fail(422, "incompatible_variable_schema", "Candidate revisions have incompatible variable schemas: "+err.Error()+". Pass allow_incompatible_variables=true to acknowledge.")
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM olp.prompt_labels WHERE publication_id=$1 AND label=$2`, p.ID, label); err != nil {
		return err
	}
	for _, target := range targets {
		if _, err := tx.Exec(ctx, `INSERT INTO olp.prompt_labels(publication_id,label,revision_id,weight,etag) VALUES($1,$2,$3,$4,$5)`, p.ID, label, target.RevisionID, target.Weight, etag); err != nil {
			return err
		}
	}
	return nil
}

type LabelSelection struct {
	Label      string
	RevisionID string
}

func ReplaceLabels(ctx context.Context, tx pgx.Tx, publication agent.Publication, labels []LabelSelection) error {
	if err := ClearLabels(ctx, tx, publication.ID); err != nil {
		return err
	}
	for _, label := range labels {
		if err := SetLabel(ctx, tx, publication, label.Label, label.RevisionID, ids.New()); err != nil {
			return err
		}
	}
	return nil
}

func ClearLabels(ctx context.Context, tx pgx.Tx, publication string) error {
	_, err := tx.Exec(ctx, `DELETE FROM olp.prompt_labels WHERE publication_id=$1`, publication)
	return err
}

func SetLatestRevision(ctx context.Context, tx pgx.Tx, publication string, revision *string) error {
	_, err := tx.Exec(ctx, `UPDATE olp.agent_publications SET latest_revision_id=$2 WHERE id=$1`, publication, revision)
	return err
}

func mapConflict(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.Fail(404, "not_found", "The requested resource was not found.")
	}
	return err
}

func ToolsetName(ctx context.Context, q database.Queryer, id string) (string, error) {
	var name string
	err := q.QueryRow(ctx, "SELECT name FROM olp.agent_publications WHERE id=$1 AND kind='toolset'", id).Scan(&name)
	return name, err
}
