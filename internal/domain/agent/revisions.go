package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

func NormalizeDraft(d Draft) Draft { return cloneDraft(d, true) }
func CloneRevision(v Revision) Revision {
	return Revision{ID: v.ID, PublicationID: v.PublicationID, Kind: v.Kind, ProjectID: v.ProjectID, Definition: cloneDraft(v.Definition, false), Digest: v.Digest, Current: v.Current, Labels: slices.Clone(v.Labels), LabelWeights: maps.Clone(v.LabelWeights)}
}
func cloneDraft(d Draft, normalize bool) Draft {
	return Draft{ProjectID: d.ProjectID, Name: d.Name, Toolset: cloneToolset(d.Toolset, normalize), Agent: cloneAgent(d.Agent, normalize), Prompt: clonePrompt(d.Prompt, normalize)}
}
func cloneToolset(value *Toolset, normalize bool) *Toolset {
	if value == nil {
		return nil
	}
	return &Toolset{Tools: cloneSlice(value.Tools, normalize)}
}
func clonePrompt(value *prompts.Definition, normalize bool) *prompts.Definition {
	if value == nil {
		return nil
	}
	cloned := value.Clone()
	if cloned.VariableSchema != nil {
		cloned.VariableSchema.Required = cloneSlice(cloned.VariableSchema.Required, normalize)
	}
	return &prompts.Definition{Messages: cloneSlice(cloned.Messages, normalize), VariableSchema: cloned.VariableSchema, DefaultParameters: cloned.DefaultParameters}
}
func cloneAgent(value *Definition, normalize bool) *Definition {
	if value == nil {
		return nil
	}
	return &Definition{Protocol: value.Protocol, Endpoint: value.Endpoint, CardDigest: value.CardDigest, OAuth: value.OAuth.Clone(), CredentialID: ptr.Clone(value.CredentialID), ToolsetRevisions: cloneSlice(value.ToolsetRevisions, normalize), RouteRevisions: cloneSlice(value.RouteRevisions, normalize), PricingRevisionID: value.PricingRevisionID, MaxCost: value.MaxCost, MessagePrice: value.MessagePrice, RemoteWorkBoundSeconds: ptr.Clone(value.RemoteWorkBoundSeconds), MaxTaskContinuations: ptr.Clone(value.MaxTaskContinuations), TaskDeadlineSeconds: ptr.Clone(value.TaskDeadlineSeconds)}
}
func cloneSlice[T any](values []T, normalize bool) []T {
	if normalize {
		return append([]T{}, values...)
	}
	return slices.Clone(values)
}

func ValidateRevisions(values []Revision) error {
	if len(values) > 8192 {
		return fmt.Errorf("too many published agent revisions")
	}
	seen := map[string]bool{}
	current := map[string]bool{}
	type pubLabelKey struct {
		publicationID string
		label         string
	}
	labelWeightSums := map[pubLabelKey]int{}
	labelHasExplicitWeights := map[pubLabelKey]bool{}
	for _, v := range values {
		if !ids.Valid(v.ID) || !ids.Valid(v.PublicationID) || seen[v.ID] || v.ProjectID != v.Definition.ProjectID || v.Digest != DraftDigest(v.Definition) {
			return fmt.Errorf("invalid published agent revision")
		}
		seen[v.ID] = true
		if err := v.Definition.Validate(v.Kind); err != nil {
			return err
		}
		if v.Current {
			if current[v.PublicationID] {
				return fmt.Errorf("duplicate current agent revision")
			}
			current[v.PublicationID] = true
		}
		labels := map[string]bool{}
		for _, label := range v.Labels {
			if v.Kind != "prompt" || (label != "production" && label != "staging") || labels[label] {
				return fmt.Errorf("invalid prompt label")
			}
			labels[label] = true
			key := pubLabelKey{publicationID: v.PublicationID, label: label}
			if w, ok := v.LabelWeights[label]; ok {
				if w < 1 || w > 100 {
					return fmt.Errorf("invalid prompt label weight")
				}
				labelHasExplicitWeights[key] = true
				labelWeightSums[key] += w
			} else {
				labelWeightSums[key] += 100
			}
		}
		for label, w := range v.LabelWeights {
			if v.Kind != "prompt" || (label != "production" && label != "staging") || !labels[label] || w < 1 || w > 100 {
				return fmt.Errorf("invalid prompt label weight")
			}
		}
	}
	for key, sum := range labelWeightSums {
		if labelHasExplicitWeights[key] && sum != 100 {
			return fmt.Errorf("prompt label weights for %s must sum to 100", key.label)
		}
	}
	return nil
}

// ValidatePromptVariableCompatibility verifies that all candidate revisions in
// a weighted prompt label split accept compatible variable schemas so callers
// sending valid variables for one revision do not fail on another.
func ValidatePromptVariableCompatibility(revisions []Revision) error {
	if len(revisions) < 2 {
		return nil
	}
	baseline := revisions[0].Definition.Prompt
	if baseline == nil || baseline.VariableSchema == nil {
		return fmt.Errorf("prompt variable schema is missing")
	}
	baseRequired := slices.Clone(baseline.VariableSchema.Required)
	slices.Sort(baseRequired)
	for _, rev := range revisions[1:] {
		if rev.Definition.Prompt == nil || rev.Definition.Prompt.VariableSchema == nil {
			return fmt.Errorf("prompt variable schema is missing")
		}
		other := rev.Definition.Prompt.VariableSchema
		otherRequired := slices.Clone(other.Required)
		slices.Sort(otherRequired)
		if !slices.Equal(baseRequired, otherRequired) {
			return fmt.Errorf("candidate revisions require different variable sets (%v vs %v)", baseRequired, otherRequired)
		}
		for name, prop := range other.Properties {
			if baseProp, exists := baseline.VariableSchema.Properties[name]; exists {
				if baseProp.Type != prop.Type {
					return fmt.Errorf("variable %q has conflicting types (%s vs %s)", name, baseProp.Type, prop.Type)
				}
				if !sameStringSet(baseProp.Enum, prop.Enum) {
					return fmt.Errorf("variable %q has conflicting enum options", name)
				}
				if !sameJSONDefault(baseProp.Default, prop.Default) {
					return fmt.Errorf("variable %q has conflicting default values", name)
				}
			}
		}
	}
	return nil
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left := slices.Clone(a)
	right := slices.Clone(b)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func sameJSONDefault(a, b json.RawMessage) bool {
	left := bytes.TrimSpace(a)
	right := bytes.TrimSpace(b)
	if len(left) == 0 && len(right) == 0 {
		return true
	}
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	var lv, rv any
	if err := json.Unmarshal(left, &lv); err != nil {
		return false
	}
	if err := json.Unmarshal(right, &rv); err != nil {
		return false
	}
	return reflect.DeepEqual(lv, rv)
}
