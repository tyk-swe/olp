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

func TestWildcardRouteSlugs(t *testing.T) {
	t.Parallel()
	valid := []struct {
		slug, prefix string
	}{
		{"anthropic/*", "anthropic/"},
		{"team/anthropic/*", "team/anthropic/"},
		{"a/*", "a/"},
		{"us.east:1@v2/*", "us.east:1@v2/"},
		{strings.Repeat("a", 254) + "/*", strings.Repeat("a", 254) + "/"},
	}
	for _, tc := range valid {
		if !ids.ValidRouteSlug(tc.slug) {
			t.Errorf("ValidRouteSlug(%q) = false, want true", tc.slug)
		}
		if !ids.IsWildcardRouteSlug(tc.slug) {
			t.Errorf("IsWildcardRouteSlug(%q) = false, want true", tc.slug)
		}
		if got, ok := ids.WildcardRoutePrefix(tc.slug); !ok || got != tc.prefix {
			t.Errorf("WildcardRoutePrefix(%q) = (%q, %v), want (%q, true)", tc.slug, got, ok, tc.prefix)
		}
	}

	invalid := []string{
		"*",
		"/*",
		"anthropic*",
		"anthropic/**",
		"anthropic/*/*",
		"anthropic/*/claude",
		"*/claude",
		"anthropic//*",
		".anthropic/*",
		strings.Repeat("a", 255) + "/*",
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
		t.Error("exact slug reported as wildcard")
	}
}

func TestValidWildcardModelSuffix(t *testing.T) {
	t.Parallel()
	for _, good := range []string{
		"claude-sonnet-4-6",
		"gpt-4o-2024-11-20",
		"us.anthropic.claude-3-5-sonnet-20241022-v2:0",
		"accounts/fireworks/models/llama-v3p1-8b-instruct",
		"model@2026_01",
	} {
		if !ids.ValidWildcardModelSuffix(good) {
			t.Errorf("ValidWildcardModelSuffix(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"",
		"*",
		"claude/*",
		"../secret",
		"a/../b",
		"a/..",
		"..",
		"./model",
		"a/./b",
		"/leading",
		"trailing/",
		"double//slash",
		"has space",
		"model?query=1",
		"model#frag",
		strings.Repeat("a", 257),
	} {
		if ids.ValidWildcardModelSuffix(bad) {
			t.Errorf("ValidWildcardModelSuffix(%q) = true, want false", bad)
		}
	}
}
