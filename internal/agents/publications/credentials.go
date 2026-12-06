package publications

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	agentcontract "github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

// StoreCredential stores only purpose-bound sealed material and project
// ownership. Published definitions contain its UUID, never its bearer value.
func StoreCredential(ctx context.Context, tx pgx.Tx, keys *secrets.KeyRing, installation, project string, material []byte) (string, error) {
	if keys == nil {
		return "", problem.Fail(503, "keys_unavailable", "Credential storage is unavailable.")
	}
	id := ids.New()
	if err := keys.Store(ctx, tx, installation, id, secrets.AgentCredential, material, nil); err != nil {
		return "", err
	}
	_, err := tx.Exec(ctx, `INSERT INTO olp.agent_credentials(id,project_id) VALUES($1,$2)`, id, project)
	return id, err
}

func StoreEntraCredential(ctx context.Context, tx pgx.Tx, keys *secrets.KeyRing, installation, project string, material []byte) (string, error) {
	id, err := StoreCredential(ctx, tx, keys, installation, project, material)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE olp.agent_credentials SET entra_client=true WHERE id=$1`, id); err != nil {
		return "", err
	}
	return id, nil
}

// CredentialMatches lets declarative promotion retain an unchanged credential
// version. It never exposes material or compares credentials from another project.
func CredentialMatches(ctx context.Context, q database.Queryer, keys *secrets.KeyRing, installation, project, id string, material []byte) (bool, error) {
	if keys == nil {
		return false, problem.Fail(503, "keys_unavailable", "Credential storage is unavailable.")
	}
	var owned bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_credentials WHERE id=$1 AND project_id=$2)`, id, project).Scan(&owned); err != nil {
		return false, err
	}
	if !owned {
		return false, nil
	}
	current, err := keys.Read(ctx, q, installation, id, secrets.AgentCredential)
	if err != nil {
		return false, err
	}
	defer clear(current)
	return subtle.ConstantTimeCompare(current, material) == 1, nil
}

func (s *Server) credential(ctx context.Context, tx pgx.Tx, current *agentcontract.Publication, d agentcontract.Draft, raw json.RawMessage, entraSecret *string) (*string, error) {
	if d.Agent == nil {
		if len(raw) != 0 || entraSecret != nil {
			return nil, problem.Invalid("credential", "Only agents accept credentials.")
		}
		return nil, nil
	}
	if d.Agent.OAuth != nil && d.Agent.OAuth.EntraOBO != nil {
		if len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, problem.Invalid("credential", "Entra authorization does not use a static bearer credential.")
		}
		if entraSecret != nil {
			if len(*entraSecret) == 0 || len(*entraSecret) > 16384 {
				return nil, problem.Invalid("entra_client_secret", "Supply a nonempty bounded client secret.")
			}
			material := []byte(*entraSecret)
			defer clear(material)
			id, err := StoreEntraCredential(ctx, tx, s.secrets.Keys, s.secrets.Installation, d.ProjectID, material)
			if err != nil {
				return nil, err
			}
			return &id, nil
		}
		if current != nil && current.Draft.Agent != nil && current.Draft.Agent.OAuth != nil && current.Draft.Agent.OAuth.EntraOBO != nil && current.Draft.Agent.CredentialID != nil && current.Draft.Agent.OAuth.ClientID == d.Agent.OAuth.ClientID && current.Draft.Agent.OAuth.TokenEndpoint == d.Agent.OAuth.TokenEndpoint && current.Draft.Agent.OAuth.EntraOBO.Issuer == d.Agent.OAuth.EntraOBO.Issuer {
			return current.Draft.Agent.CredentialID, nil
		}
		return nil, problem.Invalid("entra_client_secret", "Supply this client's secret when enabling Entra or changing its issuer, client, or token endpoint.")
	}
	if entraSecret != nil {
		return nil, problem.Invalid("entra_client_secret", "Configure Entra authorization before supplying a client secret.")
	}
	if len(raw) == 0 {
		if d.Agent.CredentialID == nil && current != nil && current.Draft.Agent != nil && (current.Draft.Agent.OAuth == nil || current.Draft.Agent.OAuth.EntraOBO == nil) {
			return current.Draft.Agent.CredentialID, nil
		}
		return d.Agent.CredentialID, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	material, err := secrets.ParseBearer(raw)
	if err != nil {
		return nil, problem.Invalid("credential", err.Error())
	}
	defer clear(material)
	id, err := StoreCredential(ctx, tx, s.secrets.Keys, s.secrets.Installation, d.ProjectID, material)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func WithCredential(d agentcontract.Draft, id *string) agentcontract.Draft {
	if d.Agent == nil {
		return d
	}
	agent := d.Agent
	return agentcontract.Draft{ProjectID: d.ProjectID, Name: d.Name, Toolset: d.Toolset, Prompt: d.Prompt, Agent: &agentcontract.Definition{
		Protocol: agent.Protocol, Endpoint: agent.Endpoint, CardDigest: agent.CardDigest, OAuth: agent.OAuth, CredentialID: id,
		ToolsetRevisions: agent.ToolsetRevisions, RouteRevisions: agent.RouteRevisions, PricingRevisionID: agent.PricingRevisionID,
		MaxCost: agent.MaxCost, MessagePrice: agent.MessagePrice, RemoteWorkBoundSeconds: agent.RemoteWorkBoundSeconds,
		MaxTaskContinuations: agent.MaxTaskContinuations, TaskDeadlineSeconds: agent.TaskDeadlineSeconds,
	}}
}
