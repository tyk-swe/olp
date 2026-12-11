package guardrails

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type ModelRule struct {
	Pointer  string          `json:"pointer"`
	Equals   json.RawMessage `json:"equals"`
	Category string          `json:"category"`
	Prompt   string          `json:"prompt,omitempty"`
}

type externalDetector struct {
	definition Revision
	spec       Spec
	evaluator  Evaluator
}

func (externalDetector) width() int { return 0 }
func (d externalDetector) detect(ctx context.Context, e Evaluation) (Verdict, error) {
	if d.evaluator == nil {
		return Verdict{}, ErrEvaluation
	}
	r := d.definition
	return d.evaluator.Evaluate(ctx, Revision{Revision: r.Revision, ID: r.ID, GuardrailID: r.GuardrailID, ProjectID: r.ProjectID, Name: r.Name, Type: r.Type, Configuration: slices.Clone(r.Configuration), TimeoutMS: r.TimeoutMS, OnError: r.OnError}, detachedSpec(d.spec), e)
}

// Caller carries what one admitted request may reach: credentials from its
// pinned release and the model and plugin evaluators acting on its behalf.
type Caller struct {
	Credential func(context.Context, string) ([]byte, error)
	Model      func(context.Context, Revision, ModelSpec, Evaluation) (Verdict, error)
	Plugin     func(context.Context, Revision, PluginSpec, Evaluation) (Verdict, error)
}

// ModelVerdict decodes a configured JSON pointer without evaluating code or
// accepting a model-supplied action/category.
func ModelVerdict(raw []byte, rule ModelRule) (Verdict, error) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return Verdict{}, ErrEvaluation
	}
	if rule.Pointer != "" {
		if !strings.HasPrefix(rule.Pointer, "/") {
			return Verdict{}, ErrEvaluation
		}
		for _, part := range strings.Split(rule.Pointer[1:], "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			switch v := value.(type) {
			case map[string]any:
				var ok bool
				value, ok = v[part]
				if !ok {
					return Verdict{}, ErrEvaluation
				}
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(v) {
					return Verdict{}, ErrEvaluation
				}
				value = v[i]
			default:
				return Verdict{}, ErrEvaluation
			}
		}
	}
	encoded, _ := json.Marshal(value)
	var expected any
	if json.Unmarshal(rule.Equals, &expected) != nil {
		return Verdict{}, ErrEvaluation
	}
	expectedJSON, _ := json.Marshal(expected)
	if bytes.Equal(encoded, expectedJSON) {
		return Flag(rule.Category), nil
	}
	return Verdict{}, nil
}

func detachedSpec(spec Spec) Spec {
	switch s := spec.(type) {
	case ModelSpec:
		switch rule := s.Judge.(type) {
		case ModelRule:
			rule.Equals = slices.Clone(rule.Equals)
			return ModelSpec{Route: s.Route, Judge: rule}
		case SemanticRule:
			rule.Utterances = slices.Clone(rule.Utterances)
			return ModelSpec{Route: s.Route, Judge: rule}
		}
	case WebhookSpec:
		s.Network = s.Network.Clone()
		return s
	case VendorSpec:
		s.Network = s.Network.Clone()
		return s
	}
	return spec
}
