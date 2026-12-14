package definition

import (
	"cmp"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type Draft struct {
	project       string
	name          string
	kind          guardrails.Kind
	configuration json.RawMessage
	timeout       int64
	onError       guardrail.OnError
}

func NewDraft(project, name string, kind guardrails.Kind, configuration json.RawMessage, timeout int64, onError guardrail.OnError) (Draft, error) {
	d := Draft{project: project, name: name, kind: kind, configuration: configuration, timeout: cmp.Or(timeout, 1000), onError: cmp.Or(onError, guardrail.FailClosed)}
	if _, err := guardrails.ParseRevision(guardrails.Revision{Type: d.kind, Configuration: d.configuration, TimeoutMS: d.timeout, OnError: d.onError}); err != nil {
		return Draft{}, problem.Invalid("configuration", "Supply valid typed guardrail configuration, timeout and failure policy.")
	}
	return d, nil
}

type input struct {
	Configuration json.RawMessage   `json:"configuration,omitempty"`
	TimeoutMS     *int64            `json:"timeout_ms,omitempty"`
	OnError       guardrail.OnError `json:"on_error,omitempty"`
	Name          string            `json:"name"`
	Type          guardrails.Kind   `json:"type,omitempty"`
	ProjectID     *string           `json:"project_id,omitempty"`
}

type edit struct {
	name          string
	configuration json.RawMessage
	timeout       int64
	onError       guardrail.OnError
}

func parseEdit(in input) (edit, error) {
	name := strings.TrimSpace(in.Name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return edit{}, problem.Invalid("name", "Choose a name of 1–100 characters without control characters.")
	}
	if in.TimeoutMS != nil && *in.TimeoutMS < 1 {
		return edit{}, problem.Invalid("timeout_ms", "Use a positive timeout in milliseconds.")
	}
	return edit{name: name, configuration: in.Configuration, timeout: ptr.Value(in.TimeoutMS), onError: in.OnError}, nil
}

func (e edit) draft(project string, kind guardrails.Kind, current *Definition) (Draft, error) {
	base := ptr.Or(current, Definition{Configuration: json.RawMessage(`{}`)})
	timeout := cmp.Or(e.timeout, base.TimeoutMS)
	onError := cmp.Or(e.onError, base.OnError)
	if e.configuration == nil {
		return NewDraft(project, e.name, kind, base.Configuration, timeout, onError)
	}
	return NewDraft(project, e.name, kind, e.configuration, timeout, onError)
}

func acknowledgesEgress(configuration json.RawMessage) bool {
	var acknowledged struct {
		ContentEgress bool `json:"content_egress"`
	}
	return len(configuration) > 0 && json.Unmarshal(configuration, &acknowledged) == nil && acknowledged.ContentEgress
}
