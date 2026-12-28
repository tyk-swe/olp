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

func TestBindSemanticSkipsGeminiStreamAltSelectors(t *testing.T) {
	t.Parallel()
	for _, alt := range []string{"sse", "json"} {
		cfg, receipts, err := BindSemantic(SemanticBinding{
			Native:                   true,
			SkipGeminiStreamSelector: true,
			Provider:                 connectors.Config{QuerySettings: map[string]string{"alt": "other"}},
			Profile:                  connectors.Profile{QuerySettings: []string{"alt"}},
			Query:                    url.Values{"alt": {alt}},
		})
		if err != nil {
			t.Fatalf("alt=%s unexpected error: %v", alt, err)
		}
		if cfg.QuerySettings["alt"] != "other" {
			t.Fatalf("alt=%s unexpectedly modified QuerySettings: %v", alt, cfg.QuerySettings)
		}
		if len(receipts) != 0 {
			t.Fatalf("alt=%s unexpected receipts: %+v", alt, receipts)
		}
	}

	for _, values := range [][]string{{"xml"}, {""}, {"sse", "json"}} {
		_, _, err := BindSemantic(SemanticBinding{
			Native:                   true,
			SkipGeminiStreamSelector: true,
			Provider:                 connectors.Config{QuerySettings: map[string]string{"alt": "sse"}},
			Profile:                  connectors.Profile{QuerySettings: []string{"alt"}},
			Query:                    url.Values{"alt": values},
		})
		if err == nil {
			t.Fatalf("alt=%v expected conflict/configuration error, got nil", values)
		}
	}
}
