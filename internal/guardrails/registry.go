package guardrails

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

// Registry is serialized into the immutable runtime release. Policy entries
// point at exact definition revisions; attachments point at exact policies.
type Registry struct {
	Definitions          map[string]Revision       `json:"definitions,omitempty"`
	Policies             map[string]PolicyRevision `json:"policies,omitempty"`
	Attachments          []Attachment              `json:"attachments,omitempty"`
	ProjectOrganizations map[string]string         `json:"project_organizations,omitempty"`
	WindowBytes          int                       `json:"window_bytes,omitempty"`
}

func (r *Registry) Validate() error {
	_, err := r.Compile()
	return err
}

func scopeRank(s guardrail.Scope) int {
	switch s {
	case guardrail.InstallationScope:
		return 0
	case guardrail.OrganizationScope:
		return 1
	case guardrail.ProjectScope:
		return 2
	case guardrail.RouteScope, guardrail.ToolsetScope:
		return 3
	case guardrail.KeyScope:
		return 4
	default:
		return 0
	}
}

func compareAttachments(x, y *Attachment) int {
	if x.Scope != y.Scope {
		if d := cmp.Compare(scopeRank(x.Scope), scopeRank(y.Scope)); d != 0 {
			return d
		}
	}
	if x.Order != y.Order {
		return cmp.Compare(x.Order, y.Order)
	}
	return strings.Compare(x.ID, y.ID)
}

func (r *Registry) Entries(b Boundary) ([]Entry, error) {
	index, err := r.Compile()
	if err != nil {
		return nil, err
	}
	return index.Entries(b)
}

func (r *Registry) Window() int {
	if r != nil && r.WindowBytes > 0 {
		return r.WindowBytes
	}
	return DefaultWindowBytes
}

func (r *Registry) WithStaged(staged []Attachment) (*Registry, error) {
	if len(staged) == 0 {
		return r, nil
	}
	if r == nil {
		return nil, errors.New("draft guardrail policy is unavailable")
	}
	out := r.Clone()
	out.Attachments = slices.Concat(slices.DeleteFunc(out.Attachments, func(a Attachment) bool {
		return slices.ContainsFunc(staged, a.sameSlot)
	}), staged)
	return out, nil
}

func (a Attachment) sameSlot(b Attachment) bool {
	return a.Scope == b.Scope && a.ScopeID == b.ScopeID && a.Order == b.Order
}

// Clone makes the publication independent of drafts retained by its caller.
func (r *Registry) Clone() *Registry {
	if r == nil {
		return nil
	}
	out := *r
	out.Definitions = make(map[string]Revision, len(r.Definitions))
	for id, d := range r.Definitions {
		d.Configuration = slices.Clone(d.Configuration)
		out.Definitions[id] = d
	}
	out.Policies = make(map[string]PolicyRevision, len(r.Policies))
	for id, p := range r.Policies {
		p.Entries = slices.Clone(p.Entries)
		out.Policies[id] = p
	}
	out.Attachments = slices.Clone(r.Attachments)
	out.ProjectOrganizations = make(map[string]string, len(r.ProjectOrganizations))
	for p, o := range r.ProjectOrganizations {
		out.ProjectOrganizations[p] = o
	}
	return &out
}
