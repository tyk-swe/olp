package routing

import (
	"crypto/sha256"
	"slices"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/agent"
)

type agentPublicationKey struct {
	projectID     string
	kind          string
	publicationID string
}

type promptPublicationKey struct {
	projectID     string
	publicationID string
}

type promptLabelKey struct {
	projectID     string
	publicationID string
	label         string
}

type weightedPromptTarget struct {
	index      int
	weight     int
	revisionID string
}

type agentPublicationIndex struct {
	byID          map[string]int
	current       map[agentPublicationKey]int
	promptByLabel map[promptLabelKey][]weightedPromptTarget
	promptFirst   map[promptPublicationKey]int
}

func (s *Snapshot) compileAgentPublications() {
	index := &agentPublicationIndex{
		byID:          make(map[string]int, len(s.AgentPublications)),
		current:       make(map[agentPublicationKey]int),
		promptByLabel: make(map[promptLabelKey][]weightedPromptTarget),
		promptFirst:   make(map[promptPublicationKey]int),
	}
	for i := range s.AgentPublications {
		rev := &s.AgentPublications[i]
		index.byID[rev.ID] = i
		if rev.Current {
			index.current[agentPublicationKey{
				projectID:     rev.ProjectID,
				kind:          rev.Kind,
				publicationID: rev.PublicationID,
			}] = i
		}
		if rev.Kind == "prompt" && rev.Definition.Prompt != nil {
			pubKey := promptPublicationKey{
				projectID:     rev.ProjectID,
				publicationID: rev.PublicationID,
			}
			if _, exists := index.promptFirst[pubKey]; !exists {
				index.promptFirst[pubKey] = i
			}
			for _, label := range rev.Labels {
				labelKey := promptLabelKey{
					projectID:     rev.ProjectID,
					publicationID: rev.PublicationID,
					label:         label,
				}
				index.promptByLabel[labelKey] = append(index.promptByLabel[labelKey], weightedPromptTarget{
					index:      i,
					weight:     rev.LabelWeight(label),
					revisionID: rev.ID,
				})
			}
		}
	}
	s.artifacts.agentPublications = index
}

func (v *View) publicationAt(i int) (*agent.Revision, bool) {
	if i < 0 || i >= len(v.snapshot.AgentPublications) {
		return nil, false
	}
	return &v.snapshot.AgentPublications[i], true
}

func lookupPublication[K comparable](v *View, index map[K]int, key K) (*agent.Revision, bool) {
	i, ok := index[key]
	if !ok {
		return nil, false
	}
	return v.publicationAt(i)
}

func lookupClonedPublication[K comparable](v *View, index map[K]int, key K) (agent.Revision, bool) {
	rev, ok := lookupPublication(v, index, key)
	if !ok {
		return agent.Revision{}, false
	}
	return agent.CloneRevision(*rev), true
}

func (v *View) currentAgentPublication(projectID, kind, publicationID string) (*agent.Revision, bool) {
	if v == nil || v.snapshot == nil {
		return nil, false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		return lookupPublication(v, idx.current, agentPublicationKey{
			projectID:     projectID,
			kind:          kind,
			publicationID: publicationID,
		})
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.PublicationID == publicationID && rev.Kind == kind && rev.ProjectID == projectID && rev.Current {
			return rev, true
		}
	}
	return nil, false
}

func (v *View) CurrentAgentPublicationID(projectID, kind, publicationID string) (string, bool) {
	rev, ok := v.currentAgentPublication(projectID, kind, publicationID)
	if !ok {
		return "", false
	}
	return rev.ID, true
}

func (v *View) HasAgentPublicationRevision(projectID, kind, publicationID, revisionID string) bool {
	if v == nil || v.snapshot == nil {
		return false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		rev, ok := lookupPublication(v, idx.byID, revisionID)
		return ok && rev.ID == revisionID && rev.PublicationID == publicationID && rev.ProjectID == projectID && rev.Kind == kind
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.ID == revisionID && rev.PublicationID == publicationID && rev.ProjectID == projectID && rev.Kind == kind {
			return true
		}
	}
	return false
}

func (v *View) FindAgentPublicationRevision(revisionID string) (agent.Revision, bool) {
	if v == nil || v.snapshot == nil {
		return agent.Revision{}, false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		return lookupClonedPublication(v, idx.byID, revisionID)
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.ID == revisionID {
			return agent.CloneRevision(*rev), true
		}
	}
	return agent.Revision{}, false
}

func (v *View) FindCurrentAgentPublication(projectID, kind, publicationID string) (agent.Revision, bool) {
	rev, ok := v.currentAgentPublication(projectID, kind, publicationID)
	if !ok {
		return agent.Revision{}, false
	}
	return agent.CloneRevision(*rev), true
}

func (v *View) FindPromptPublication(projectID, publicationID, revisionID, label string) (agent.Revision, bool) {
	if v == nil || v.snapshot == nil {
		return agent.Revision{}, false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		if revisionID != "" {
			rev, ok := lookupPublication(v, idx.byID, revisionID)
			if !ok || rev.Kind != "prompt" || rev.PublicationID != publicationID || rev.ProjectID != projectID || rev.Definition.Prompt == nil {
				return agent.Revision{}, false
			}
			if label != "" && !slices.Contains(rev.Labels, label) {
				return agent.Revision{}, false
			}
			return agent.CloneRevision(*rev), true
		}
		if label != "" {
			targets := idx.promptByLabel[promptLabelKey{
				projectID:     projectID,
				publicationID: publicationID,
				label:         label,
			}]
			if len(targets) == 0 {
				return agent.Revision{}, false
			}
			rev, ok := v.publicationAt(targets[0].index)
			if !ok {
				return agent.Revision{}, false
			}
			return agent.CloneRevision(*rev), true
		}
		return lookupClonedPublication(v, idx.promptFirst, promptPublicationKey{
			projectID:     projectID,
			publicationID: publicationID,
		})
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.Kind != "prompt" || rev.PublicationID != publicationID || rev.ProjectID != projectID || rev.Definition.Prompt == nil {
			continue
		}
		if revisionID != "" && rev.ID != revisionID || label != "" && !slices.Contains(rev.Labels, label) {
			continue
		}
		return agent.CloneRevision(*rev), true
	}
	return agent.Revision{}, false
}

// SelectPromptPublication resolves a prompt publication revision in memory.
// When a label maps to multiple weighted revisions, it selects one
// deterministically using weighted rendezvous hashing (Score) seeded with
// affinity.
func (v *View) SelectPromptPublication(projectID, publicationID, revisionID, label string, affinity []byte) (agent.Revision, bool) {
	if v == nil || v.snapshot == nil {
		return agent.Revision{}, false
	}
	if revisionID != "" || label == "" {
		return v.FindPromptPublication(projectID, publicationID, revisionID, label)
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		targets := idx.promptByLabel[promptLabelKey{
			projectID:     projectID,
			publicationID: publicationID,
			label:         label,
		}]
		if len(targets) == 0 {
			return agent.Revision{}, false
		}
		if len(targets) == 1 {
			rev, ok := v.publicationAt(targets[0].index)
			if !ok {
				return agent.Revision{}, false
			}
			return agent.CloneRevision(*rev), true
		}
		chosen := pickWeightedPromptTarget(publicationID, label, targets, affinity)
		rev, ok := v.publicationAt(chosen.index)
		if !ok {
			return agent.Revision{}, false
		}
		return agent.CloneRevision(*rev), true
	}
	var targets []weightedPromptTarget
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.Kind != "prompt" || rev.PublicationID != publicationID || rev.ProjectID != projectID || rev.Definition.Prompt == nil {
			continue
		}
		if !slices.Contains(rev.Labels, label) {
			continue
		}
		targets = append(targets, weightedPromptTarget{
			index:      i,
			weight:     rev.LabelWeight(label),
			revisionID: rev.ID,
		})
	}
	if len(targets) == 0 {
		return agent.Revision{}, false
	}
	if len(targets) == 1 {
		return agent.CloneRevision(v.snapshot.AgentPublications[targets[0].index]), true
	}
	chosen := pickWeightedPromptTarget(publicationID, label, targets, affinity)
	return agent.CloneRevision(v.snapshot.AgentPublications[chosen.index]), true
}

// SelectWeightedPromptTarget deterministically picks one target revision from a
// weighted prompt label split using weighted rendezvous hashing (Score) seeded
// with affinity.
func SelectWeightedPromptTarget(publicationID, label string, targets []agent.PromptLabelTarget, affinity []byte) (agent.PromptLabelTarget, bool) {
	if len(targets) == 0 {
		return agent.PromptLabelTarget{}, false
	}
	if len(targets) == 1 {
		return targets[0], true
	}
	pubUUID := parseOrHashUUID(publicationID)
	best := targets[0]
	bestScore := Score(pubUUID, parseOrHashUUID(best.RevisionID), int64(best.Weight), "prompt_label", label, "", affinity)
	for _, candidate := range targets[1:] {
		score := Score(pubUUID, parseOrHashUUID(candidate.RevisionID), int64(candidate.Weight), "prompt_label", label, "", affinity)
		if score > bestScore || (score == bestScore && candidate.RevisionID < best.RevisionID) {
			best = candidate
			bestScore = score
		}
	}
	return best, true
}

func pickWeightedPromptTarget(publicationID, label string, targets []weightedPromptTarget, affinity []byte) weightedPromptTarget {
	labelTargets := make([]agent.PromptLabelTarget, len(targets))
	byID := make(map[string]weightedPromptTarget, len(targets))
	for i, target := range targets {
		labelTargets[i] = agent.PromptLabelTarget{RevisionID: target.revisionID, Weight: target.weight}
		byID[target.revisionID] = target
	}
	chosen, _ := SelectWeightedPromptTarget(publicationID, label, labelTargets, affinity)
	return byID[chosen.RevisionID]
}

func parseOrHashUUID(raw string) uuid.UUID {
	if id, err := uuid.Parse(raw); err == nil {
		return id
	}
	sum := sha256.Sum256([]byte(raw))
	var id uuid.UUID
	copy(id[:], sum[:16])
	return id
}
