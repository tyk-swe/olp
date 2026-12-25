package ids_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

func TestValidAcceptsUUIDFormats(t *testing.T) {
	t.Parallel()
	minted := ids.New()
	cases := []struct {
		name             string
		raw              string
		valid, orNilForm bool
	}{
		{"minted", minted, true, true},
		{"fixed", "123e4567-e89b-12d3-a456-426614174000", true, true},
		{"nil", uuid.Nil.String(), false, true},
		{"upper case", "123E4567-E89B-12D3-A456-426614174000", true, true},
		{"no hyphens", "123e4567e89b12d3a456426614174000", true, true},
		{"braced", "{" + minted + "}", true, true},
		{"urn", "urn:uuid:" + minted, true, true},
		{"padded", " " + minted, false, false},
		{"upper case minted", strings.ToUpper(minted), true, true},
		{"empty", "", false, false},
		{"not a uuid", "not-a-uuid", false, false},
	}
	for _, c := range cases {
		if got := ids.Valid(c.raw); got != c.valid {
			t.Errorf("%s: Valid(%q) = %v, want %v", c.name, c.raw, got, c.valid)
		}
		if got := ids.ValidOrNil(c.raw); got != c.orNilForm {
			t.Errorf("%s: ValidOrNil(%q) = %v, want %v", c.name, c.raw, got, c.orNilForm)
		}
	}
}

func TestNewMintsDistinctVersionSevenIDs(t *testing.T) {
	t.Parallel()
	first, second := ids.New(), ids.New()
	if first == second {
		t.Fatalf("New returned %q twice", first)
	}
	for _, raw := range []string{first, second} {
		parsed, err := uuid.Parse(raw)
		if err != nil || parsed.Version() != 7 {
			t.Fatalf("New returned %q, want a version 7 UUID", raw)
		}
	}
}

func TestRouteSlugWithNamespace(t *testing.T) {
	t.Parallel()
	slug := "team/" + strings.Repeat("a", 251)
	if !ids.ValidRouteSlug(slug) || ids.ValidRouteSlug(slug+"a") || ids.ValidRouteSlug("/team") {
		t.Fatal("invalid route slug boundaries")
	}
}

func TestWildcardRouteSlugValidation(t *testing.T) {
	t.Parallel()
	valid := []string{
		"a/*",
		"anthropic/*",
		"org/anthropic/*",
		"team.prod/v1:models/*",
		strings.Repeat("a", 254) + "/*",
	}
	for _, slug := range valid {
		if !ids.ValidRouteSlug(slug) {
			t.Errorf("ValidRouteSlug(%q) = false, want true", slug)
		}
		if !ids.IsWildcardRouteSlug(slug) {
			t.Errorf("IsWildcardRouteSlug(%q) = false, want true", slug)
		}
		prefix, ok := ids.WildcardRoutePrefix(slug)
		if !ok || prefix != strings.TrimSuffix(slug, "*") {
			t.Errorf("WildcardRoutePrefix(%q) = (%q, %v)", slug, prefix, ok)
		}
	}

	invalid := []string{
		"",
		"*",
		"/*",
		"anthropic*",
		"anthropic/**",
		"anthropic/*/*",
		"anthropic/*/sonnet",
		"*/sonnet",
		"/anthropic/*",
		strings.Repeat("a", 255) + "/*",
		"anthropic/ *",
	}
	for _, slug := range invalid {
		if ids.ValidRouteSlug(slug) {
			t.Errorf("ValidRouteSlug(%q) = true, want false", slug)
		}
		if ids.IsWildcardRouteSlug(slug) {
			t.Errorf("IsWildcardRouteSlug(%q) = true, want false", slug)
		}
	}
	if ids.IsWildcardRouteSlug("anthropic/claude-sonnet-4-6") {
		t.Error("exact slug should not be classified as wildcard")
	}
}

func TestValidModelSuffix(t *testing.T) {
	t.Parallel()
	for _, okSuffix := range []string{
		"claude-sonnet-4-6",
		"gpt-4o",
		"meta-llama/Llama-3.3-70B-Instruct",
		"anthropic.claude-3-5-sonnet-20241022-v2:0",
		"ft:gpt-4o:org:custom:id",
	} {
		if !ids.ValidModelSuffix(okSuffix) {
			t.Errorf("ValidModelSuffix(%q) = false, want true", okSuffix)
		}
	}
	for _, badSuffix := range []string{
		"",
		"*",
		"claude/*",
		"../secret",
		"a/../b",
		"a/./b",
		"/leading",
		"trailing/",
		"a//b",
		"a..b",
		"model with space",
		"model?query=1",
		"model\\win",
	} {
		if ids.ValidModelSuffix(badSuffix) {
			t.Errorf("ValidModelSuffix(%q) = true, want false", badSuffix)
		}
	}
}

func TestValidUpstreamModelPattern(t *testing.T) {
	t.Parallel()
	for _, okPattern := range []string{"*", "anthropic/*", "us.anthropic.*", "models/*", "prefix/*/suffix"} {
		if !ids.ValidUpstreamModelPattern(okPattern) {
			t.Errorf("ValidUpstreamModelPattern(%q) = false, want true", okPattern)
		}
	}
	for _, badPattern := range []string{"", "**", "a*b*", "../model/*", "a//b/*", "no-wildcard"} {
		if ids.ValidUpstreamModelPattern(badPattern) {
			t.Errorf("ValidUpstreamModelPattern(%q) = true, want false", badPattern)
		}
	}
}

func TestRouteSlugMatches(t *testing.T) {
	t.Parallel()
	if !ids.RouteSlugMatches("anthropic/*", "anthropic/*") {
		t.Error("wildcard pattern should match itself")
	}
	if !ids.RouteSlugMatches("anthropic/*", "anthropic/claude-sonnet-4-6") {
		t.Error("wildcard pattern should match concrete slug under prefix")
	}
	if ids.RouteSlugMatches("anthropic/*", "anthropic-other/claude") {
		t.Error("wildcard pattern must not match sibling prefix")
	}
	if ids.RouteSlugMatches("anthropic/*", "anthropic/../secret") {
		t.Error("wildcard pattern must not match path traversal suffix")
	}
	if ids.RouteSlugMatches("anthropic/*", "openai/gpt-4o") {
		t.Error("wildcard pattern must not match unrelated route")
	}
}
