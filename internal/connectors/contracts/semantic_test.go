package contracts

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestSemanticBindingMergesNativeSettingsAndReportsOrigins(t *testing.T) {
	t.Parallel()
	provider := connectors.Config{SemanticHeaders: map[string]string{"anthropic-beta": " a,b "}, QuerySettings: map[string]string{"fixed": "yes"}}
	b := SemanticBinding{
		Native:                true,
		Provider:              provider,
		Profile:               connectors.Profile{Hosting: "direct-anthropic", SemanticHeaders: []string{"Anthropic-Beta"}, QuerySettings: []string{"alt", "flag"}},
		Headers:               http.Header{"anthropic-beta": {"b, c", "a,,d"}, "OpenAI-Project": {"other"}, "X-Unknown": {"ignored"}},
		Query:                 url.Values{"alt": {"sse"}, "flag": {"on"}, "unknown": {"ignored"}},
		SkipGeminiSSESelector: true,
		Evidence:              "revision",
	}
	got, receipts, err := BindSemantic(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SemanticHeaders) != 1 || got.SemanticHeaders["Anthropic-Beta"] != "a,b,c,d" ||
		len(got.QuerySettings) != 2 || got.QuerySettings["flag"] != "on" || got.QuerySettings["fixed"] != "yes" {
		t.Fatalf("headers %v query %v", got.SemanticHeaders, got.QuerySettings)
	}
	if provider.SemanticHeaders["anthropic-beta"] != " a,b " || len(provider.QuerySettings) != 1 {
		t.Fatal("provider mutated")
	}
	want := map[string]string{
		"/headers/Anthropic-Beta":    "preserved",
		"/headers/Openai-Project":    "dropped",
		"/query/flag":                "preserved",
		"/query/fixed":               "introduced",
		"/headers/Anthropic-Version": "introduced",
	}
	for _, r := range receipts {
		if want[r.Field] != r.Disposition || r.Evidence != b.Evidence {
			t.Errorf("unexpected receipt %+v", r)
		}
		delete(want, r.Field)
	}
	if len(want) != 0 {
		t.Errorf("missing %v", want)
	}
	b.Native = false
	translated, _, err := BindSemantic(b)
	if err != nil || translated.SemanticHeaders["anthropic-beta"] != " a,b " || len(translated.QuerySettings) != 1 {
		t.Fatal("translated request inherited native settings")
	}
}

func TestSemanticConflictsAndBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		values      []string
		requirement string
		header      bool
	}{
		{"Anthropic-Version", []string{"other"}, "semantic_header", true},
		{"Openai-Beta", []string{"other"}, "semantic_header_conflict", true},
		{"Anthropic-Beta", []string{"a\r\nb"}, "semantic_configuration", true},
		{"Anthropic-Beta", []string{strings.Repeat("x", 2048)}, "semantic_configuration", true},
		{"api-version", []string{"other"}, "semantic_configuration", false},
		{"$xgafv", []string{"3"}, "semantic_configuration", false},
		{"flag", []string{"one", "two"}, "semantic_configuration", false},
		{"fixed", []string{"other"}, "semantic_query_conflict", false},
		{"flag", []string{strings.Repeat("x", 2049)}, "semantic_configuration", false},
	} {
		b := SemanticBinding{
			Native:   true,
			Provider: connectors.Config{SemanticHeaders: map[string]string{"Openai-Beta": "fixed", "Anthropic-Beta": "a"}, QuerySettings: map[string]string{"fixed": "value"}},
			Profile:  connectors.Profile{SemanticHeaders: []string{tc.name}, QuerySettings: []string{tc.name}},
		}
		if tc.header {
			b.Headers = http.Header{tc.name: tc.values}
		} else {
			b.Query = url.Values{tc.name: tc.values}
		}
		_, receipts, err := BindSemantic(b)
		var failure *oif.Incompatibility
		if !errors.As(err, &failure) || failure.Code != "target_capability" || failure.Requirement != tc.requirement || len(receipts) != 0 {
			t.Errorf("%s got %#v", tc.name, err)
		}
	}
}
