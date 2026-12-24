package routing

import (
	"slices"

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

type agentPublicationIndex struct {
	byID          map[string]int
	current       map[agentPublicationKey]int
	promptByLabel map[promptLabelKey]int
	promptFirst   map[promptPublicationKey]int
}

func (s *Snapshot) compileAgentPublications() {
	index := &agentPublicationIndex{
		byID:          make(map[string]int, len(s.AgentPublications)),
		current:       make(map[agentPublicationKey]int),
		promptByLabel: make(map[promptLabelKey]int),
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
				if _, exists := index.promptByLabel[labelKey]; !exists {
					index.promptByLabel[labelKey] = i
				}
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

func (v *View) CurrentAgentPublicationID(projectID, kind, publicationID string) (string, bool) {
	if v == nil || v.snapshot == nil {
		return "", false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		i, ok := idx.current[agentPublicationKey{
			projectID:     projectID,
			kind:          kind,
			publicationID: publicationID,
		}]
		if !ok {
			return "", false
		}
		rev, ok := v.publicationAt(i)
		if !ok {
			return "", false
		}
		return rev.ID, true
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.PublicationID == publicationID && rev.Kind == kind && rev.ProjectID == projectID && rev.Current {
			return rev.ID, true
		}
	}
	return "", false
}

func (v *View) HasAgentPublicationRevision(projectID, kind, publicationID, revisionID string) bool {
	if v == nil || v.snapshot == nil {
		return false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		i, ok := idx.byID[revisionID]
		if !ok {
			return false
		}
		rev, ok := v.publicationAt(i)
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
		i, ok := idx.byID[revisionID]
		if !ok {
			return agent.Revision{}, false
		}
		rev, ok := v.publicationAt(i)
		if !ok {
			return agent.Revision{}, false
		}
		return agent.CloneRevision(*rev), true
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
	if v == nil || v.snapshot == nil {
		return agent.Revision{}, false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		i, ok := idx.current[agentPublicationKey{
			projectID:     projectID,
			kind:          kind,
			publicationID: publicationID,
		}]
		if !ok {
			return agent.Revision{}, false
		}
		rev, ok := v.publicationAt(i)
		if !ok {
			return agent.Revision{}, false
		}
		return agent.CloneRevision(*rev), true
	}
	for i := range v.snapshot.AgentPublications {
		rev := &v.snapshot.AgentPublications[i]
		if rev.PublicationID == publicationID && rev.Kind == kind && rev.ProjectID == projectID && rev.Current {
			return agent.CloneRevision(*rev), true
		}
	}
	return agent.Revision{}, false
}

func (v *View) FindPromptPublication(projectID, publicationID, revisionID, label string) (agent.Revision, bool) {
	if v == nil || v.snapshot == nil {
		return agent.Revision{}, false
	}
	if idx := v.snapshot.artifacts.agentPublications; idx != nil {
		if revisionID != "" {
			i, ok := idx.byID[revisionID]
			if !ok {
				return agent.Revision{}, false
			}
			rev, ok := v.publicationAt(i)
			if !ok || rev.Kind != "prompt" || rev.PublicationID != publicationID || rev.ProjectID != projectID || rev.Definition.Prompt == nil {
				return agent.Revision{}, false
			}
			if label != "" && !slices.Contains(rev.Labels, label) {
				return agent.Revision{}, false
			}
			return agent.CloneRevision(*rev), true
		}
		if label != "" {
			i, ok := idx.promptByLabel[promptLabelKey{
				projectID:     projectID,
				publicationID: publicationID,
				label:         label,
			}]
			if !ok {
				return agent.Revision{}, false
			}
			rev, ok := v.publicationAt(i)
			if !ok {
				return agent.Revision{}, false
			}
			return agent.CloneRevision(*rev), true
		}
		i, ok := idx.promptFirst[promptPublicationKey{
			projectID:     projectID,
			publicationID: publicationID,
		}]
		if !ok {
			return agent.Revision{}, false
		}
		rev, ok := v.publicationAt(i)
		if !ok {
			return agent.Revision{}, false
		}
		return agent.CloneRevision(*rev), true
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
