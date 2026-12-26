package policy

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/publication"
)

const maxCompareTargets = 8

type compareTarget struct {
	PolicyRevisionID    string           `json:"policy_revision_id,omitempty"`
	GuardrailRevisionID string           `json:"guardrail_revision_id,omitempty"`
	Action              guardrail.Action `json:"action,omitempty"`
}

type compareInput struct {
	Phase    guardrail.Phase      `json:"phase"`
	Segments []guardrails.Segment `json:"segments"`
	Targets  []compareTarget      `json:"targets"`
}

type compareItemResult struct {
	PolicyRevisionID    string               `json:"policy_revision_id,omitempty"`
	GuardrailRevisionID string               `json:"guardrail_revision_id,omitempty"`
	Action              guardrail.Action     `json:"action,omitempty"`
	Blocked             bool                 `json:"blocked"`
	Decisions           []guardrail.Evidence `json:"decisions"`
	Segments            []guardrails.Segment `json:"segments"`
	Error               string               `json:"error,omitempty"`
}

type compareResult struct {
	Results []compareItemResult `json:"results"`
}

func (in compareInput) validate() error {
	if !in.Phase.Valid() {
		return problem.Invalid("phase", "Choose a supported evaluation phase.")
	}
	if in.Segments == nil || guardrails.ValidateSegments(in.Segments) != nil {
		return problem.Invalid("segments", "Supply bounded UTF-8 segments with unique identifiers.")
	}
	if len(in.Targets) < 1 || len(in.Targets) > maxCompareTargets {
		return problem.Invalid("targets", "Choose between 1 and 8 targets to compare.")
	}
	for i, target := range in.Targets {
		field := fmt.Sprintf("targets.%d", i)
		hasPolicy := target.PolicyRevisionID != ""
		hasGuardrail := target.GuardrailRevisionID != ""
		if hasPolicy == hasGuardrail {
			return problem.Invalid(field, "Specify either policy_revision_id or guardrail_revision_id.")
		}
		if hasPolicy {
			if uuid.Validate(target.PolicyRevisionID) != nil {
				return problem.Invalid(field+".policy_revision_id", "Choose an existing policy revision.")
			}
			if target.Action != "" {
				return problem.Invalid(field+".action", "Action is only supported for standalone guardrail revisions.")
			}
			continue
		}
		if uuid.Validate(target.GuardrailRevisionID) != nil {
			return problem.Invalid(field+".guardrail_revision_id", "Choose an existing guardrail revision.")
		}
		if target.Action != "" && !target.Action.Valid() {
			return problem.Invalid(field+".action", "Choose a supported guardrail action.")
		}
	}
	return nil
}

func (t compareTarget) effectiveAction() guardrail.Action {
	if t.GuardrailRevisionID == "" {
		return ""
	}
	if t.Action == "" {
		return guardrail.Block
	}
	return t.Action
}

func (a *API) compare(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var in compareInput
	if err := httpkit.DecodeUnique(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if err := in.validate(); err != nil {
		return httpkit.Reply{}, err
	}
	batch, err := a.resolveCompareTargets(r, p, in)
	if err != nil {
		return httpkit.Reply{}, err
	}
	result, err := a.compareBatch(r, p, in, batch)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(result), nil
}

func (a *API) resolveCompareTargets(r *http.Request, p authz.Principal, in compareInput) ([]guardrails.PinnedApplication, error) {
	ctx := r.Context()
	guardrailIDs := distinctGuardrailRevisionIDs(in.Targets)
	var revisions map[string]guardrails.Revision
	if len(guardrailIDs) > 0 {
		var err error
		revisions, err = publication.ReadRevisions(ctx, a.server.Pool, guardrailIDs)
		if err != nil {
			return nil, err
		}
	}
	batch := make([]guardrails.PinnedApplication, 0, len(in.Targets))
	for _, target := range in.Targets {
		var pinned guardrails.Pinned
		var err error
		if target.PolicyRevisionID != "" {
			pinned, err = a.pinnedRevision(r, p, target.PolicyRevisionID)
			if err != nil {
				return nil, err
			}
		} else {
			rev, ok := revisions[target.GuardrailRevisionID]
			if !ok {
				return nil, pgx.ErrNoRows
			}
			pinned, err = standalonePinned(p, rev, in.Phase, target.effectiveAction())
			if err != nil {
				return nil, err
			}
		}
		batch = append(batch, guardrails.PinnedApplication{
			Pinned: pinned,
			Application: guardrails.Application{
				PolicyRevisionID: pinned.Policy.ID,
				Phase:            in.Phase,
				Segments:         slices.Clone(in.Segments),
			},
		})
	}
	return batch, nil
}

func distinctGuardrailRevisionIDs(targets []compareTarget) []string {
	return slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for _, t := range targets {
			if t.GuardrailRevisionID != "" && !yield(t.GuardrailRevisionID) {
				return
			}
		}
	}))
}

func standalonePinned(p authz.Principal, rev guardrails.Revision, phase guardrail.Phase, action guardrail.Action) (guardrails.Pinned, error) {
	if err := p.Project(guardrails.ProjectPointer(rev.ProjectID), authz.View); err != nil {
		return guardrails.Pinned{}, err
	}
	if action == "" {
		action = guardrail.Block
	}
	return guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID:        rev.ID,
			PolicyID:  rev.GuardrailID,
			ProjectID: rev.ProjectID,
			Name:      rev.Name,
			Revision:  rev.Revision,
			Entries: []guardrails.Entry{
				{
					GuardrailID: rev.GuardrailID,
					RevisionID:  rev.ID,
					Phase:       phase,
					Action:      action,
				},
			},
		},
		Definitions: map[string]guardrails.Revision{
			rev.ID: rev,
		},
	}, nil
}

func (a *API) compareBatch(r *http.Request, p authz.Principal, in compareInput, batch []guardrails.PinnedApplication) (compareResult, error) {
	evaluated, err := a.evaluateBatch(r, p, batch)
	if err != nil {
		return compareResult{}, err
	}
	items := make([]compareItemResult, len(in.Targets))
	for i, target := range in.Targets {
		item := compareItemResult{
			PolicyRevisionID:    target.PolicyRevisionID,
			GuardrailRevisionID: target.GuardrailRevisionID,
			Action:              target.effectiveAction(),
			Decisions:           []guardrail.Evidence{},
			Segments:            []guardrails.Segment{},
		}
		if i < len(evaluated) {
			res := evaluated[i]
			item.Decisions = ptr.NonNil(res.Decisions)
			item.Segments = ptr.NonNil(res.Segments)
			item.Blocked = hasDecision(res, guardrail.Blocked, guardrail.FailedClosed)
			item.Error = compareErrorDetail(res)
		}
		items[i] = item
	}
	return compareResult{Results: items}, nil
}

func compareErrorDetail(res guardrails.Result) string {
	if res.Err != nil {
		if p, ok := errors.AsType[*problem.Problem](res.Err); ok && p.Detail != "" {
			return p.Detail
		}
		return res.Err.Error()
	}
	if hasDecision(res, guardrail.FailedClosed) {
		return "Guardrail evaluation failed closed."
	}
	if hasDecision(res, guardrail.FailedOpen) {
		return "Guardrail evaluation failed open."
	}
	return ""
}
