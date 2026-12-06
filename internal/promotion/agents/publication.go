package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/promotion"
)

const (
	kind               = contract.ConfigurationPlanItemKindAgentPublication
	maxPublications    = 512
	placeholderProject = "00000000-0000-4000-8000-000000000001"
)

var labelNames = []string{"production", "staging"}

type Publication struct {
	Project   string
	Draft     agent.Draft
	Published *agent.Draft
	Kind      Kind
}

type Kind interface {
	name() string
	bearers() bearers
}

type bearers struct{ Credential, PublishedCredential *promotion.Ref }

func (b bearers) shared() bool {
	return b.Credential != nil && b.PublishedCredential != nil && *b.Credential == *b.PublishedCredential
}

type Agent struct{ Credential, PublishedCredential *promotion.Ref }

type Prompt struct {
	Labels map[string]agent.Draft
}

type Toolset struct{}

func (Agent) name() string   { return "agent" }
func (Prompt) name() string  { return "prompt" }
func (Toolset) name() string { return "toolset" }

func (a Agent) bearers() bearers { return bearers(a) }
func (Prompt) bearers() bearers  { return bearers{} }
func (Toolset) bearers() bearers { return bearers{} }

func kindOf(name string, labels map[string]agent.Draft, credential, published *promotion.Ref) Kind {
	switch name {
	case "agent":
		return Agent{Credential: credential, PublishedCredential: published}
	case "prompt":
		return Prompt{Labels: labels}
	}
	return Toolset{}
}

func (p Publication) key() string { return keyOf(p.Project, p.Kind.name(), p.Draft.Name) }

func (p Publication) publishesAgent() bool { return p.Published != nil && p.Published.Agent != nil }

func (p Publication) labels() map[string]agent.Draft {
	prompt, ok := p.Kind.(Prompt)
	if !ok {
		return nil
	}
	return prompt.Labels
}

func (p Publication) refs() []promotion.Ref {
	credentials := p.Kind.bearers()
	return promotion.Compact([]*promotion.Ref{credentials.Credential, credentials.PublishedCredential})
}

func (p Publication) definitions() []agent.Draft {
	labels := p.labels()
	return slices.Concat([]agent.Draft{p.Draft}, promotion.When(p.Published != nil, ptr.Value(p.Published)), promotion.ConcatMap(labelNames, func(label string) []agent.Draft {
		draft, ok := labels[label]
		return promotion.When(ok, draft)
	}))
}

func keyOf(project, kindName, name string) string {
	return promotion.TupleKey(strings.ToLower(project), kindName, strings.ToLower(name))
}

func byKey(a, b Publication) int { return strings.Compare(a.key(), b.key()) }

func derivedRef(key string) promotion.Ref {
	sum := sha256.Sum256([]byte(key))
	return promotion.Ref("agent/" + hex.EncodeToString(sum[:]))
}

func refOf(value *string) *promotion.Ref {
	if value == nil {
		return nil
	}
	ref := promotion.Ref(*value)
	return &ref
}
