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

func TestBindSemanticAnthropicBetaDispositions(t *testing.T) {
	t.Parallel()

	bedrockProfile, err := (connectors.Config{
		Kind:            connectors.KindBedrock,
		ProfileID:       "bedrock-anthropic-invoke",
		ProfileRevision: connectors.ProfileRevision,
	}).Profile()
	if err != nil {
		t.Fatal(err)
	}
	vertexProfile, err := (connectors.Config{
		Kind:            connectors.KindVertexAI,
		ProfileID:       "vertex-anthropic",
		ProfileRevision: connectors.ProfileRevision,
	}).Profile()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("bedrock-anthropic-invoke merges profile and caller betas and records mapped disposition", func(t *testing.T) {
		t.Parallel()
		cfg, receipts, err := BindSemantic(SemanticBinding{
			Native: true,
			Provider: connectors.Config{
				Kind:            connectors.KindBedrock,
				ProfileID:       "bedrock-anthropic-invoke",
				ProfileRevision: connectors.ProfileRevision,
				SemanticHeaders: map[string]string{"Anthropic-Beta": "profile-beta,shared-beta"},
			},
			Profile:  bedrockProfile,
			Headers:  http.Header{"Anthropic-Beta": {"shared-beta", "caller-beta"}},
			Evidence: "native",
		})
		if err != nil {
			t.Fatalf("BindSemantic() error = %v", err)
		}
		if got, want := cfg.SemanticHeaders["Anthropic-Beta"], "profile-beta,shared-beta,caller-beta"; got != want {
			t.Fatalf("Anthropic-Beta = %q, want %q", got, want)
		}
		var found bool
		for _, r := range receipts {
			if r.Field == "/headers/Anthropic-Beta" {
				found = true
				if r.Disposition != "mapped" {
					t.Fatalf("receipt disposition = %q, want mapped", r.Disposition)
				}
			}
		}
		if !found {
			t.Fatalf("missing /headers/Anthropic-Beta receipt in %+v", receipts)
		}
	})

	t.Run("bedrock-anthropic-invoke enforces 2048-byte limit on merged betas", func(t *testing.T) {
		t.Parallel()
		_, _, err := BindSemantic(SemanticBinding{
			Native: true,
			Provider: connectors.Config{
				Kind:            connectors.KindBedrock,
				ProfileID:       "bedrock-anthropic-invoke",
				ProfileRevision: connectors.ProfileRevision,
				SemanticHeaders: map[string]string{"Anthropic-Beta": strings.Repeat("a", 1025)},
			},
			Profile: bedrockProfile,
			Headers: http.Header{"Anthropic-Beta": {strings.Repeat("b", 1025)}},
		})
		var failure *oif.Incompatibility
		if !errors.As(err, &failure) || failure.Code != "target_capability" || failure.Requirement != "semantic_configuration" {
			t.Fatalf("expected semantic_configuration incompatibility, got %#v", err)
		}
	})

	t.Run("vertex-anthropic keeps preserved disposition for Anthropic-Beta", func(t *testing.T) {
		t.Parallel()
		cfg, receipts, err := BindSemantic(SemanticBinding{
			Native:   true,
			Provider: connectors.Config{Kind: connectors.KindVertexAI, ProfileID: "vertex-anthropic", ProfileRevision: connectors.ProfileRevision},
			Profile:  vertexProfile,
			Headers:  http.Header{"Anthropic-Beta": {"caller-beta"}},
			Evidence: "native",
		})
		if err != nil {
			t.Fatalf("BindSemantic() error = %v", err)
		}
		if got := cfg.SemanticHeaders["Anthropic-Beta"]; got != "caller-beta" {
			t.Fatalf("Anthropic-Beta = %q, want caller-beta", got)
		}
		var found bool
		for _, r := range receipts {
			if r.Field == "/headers/Anthropic-Beta" {
				found = true
				if r.Disposition != "preserved" {
					t.Fatalf("receipt disposition = %q, want preserved", r.Disposition)
				}
			}
		}
		if !found {
			t.Fatalf("missing /headers/Anthropic-Beta receipt in %+v", receipts)
		}
	})
}
