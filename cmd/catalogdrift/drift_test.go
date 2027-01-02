package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/providers/catalog"
)

func TestCatalogDrift(t *testing.T) {
	t.Parallel()
	retirement := catalog.Date("2024-01-01")
	now := retirement.Time()
	stale := catalog.Price{Provenance: catalog.Provenance{ObservedAt: now.Add(-staleAfter - time.Nanosecond)}}
	fresh := catalog.Price{Provenance: catalog.Provenance{ObservedAt: now.Add(-staleAfter)}}
	c := &catalog.Catalog{PublishedAt: now, Vendors: []catalog.Vendor{
		{ID: "test", Models: []catalog.Model{
			{ID: "present", Aliases: []string{"alias"}, Prices: []catalog.Price{fresh}},
			{ID: "gone"},
			{ID: "retired", Lifecycle: &catalog.Lifecycle{RetiresAt: &retirement}},
		}},
		{ID: "unchecked", Models: []catalog.Model{{ID: "old", Prices: []catalog.Price{fresh, stale, stale}}}},
	}}
	report := compareCatalog(c, map[string][]string{"test": {"alias", "z", "a"}}, now)
	if report.Empty() || !slices.Equal(report.Compared, []string{"test"}) ||
		!slices.Equal(report.Unchecked, []string{"unchecked"}) ||
		!slices.Equal(report.Unlisted["test"], []string{"a", "z"}) ||
		!slices.Equal(report.Missing["test"], []string{"gone"}) || len(report.Missing) != 1 ||
		!slices.Equal(report.Retired["test"], []string{"retired"}) || len(report.Stale) != 1 ||
		!slices.Equal(report.Stale["unchecked"], []string{"old"}) {
		t.Fatal(report)
	}
	markdown := report.Markdown(c, now)
	for _, part := range []string{"`a`, `z`", "`gone`", "`retired`", "`old`", "no listing credentials: unchecked"} {
		if !strings.Contains(markdown, part) {
			t.Error(markdown)
		}
	}
}

func TestListingAvailability(t *testing.T) {
	t.Parallel()
	c := &catalog.Catalog{Vendors: []catalog.Vendor{{ID: "local", Models: []catalog.Model{{ID: "one"}}}}}
	now := time.Unix(1000, 0)
	unavailable := compareCatalog(c, nil, now)
	empty := compareCatalog(c, map[string][]string{"local": {}}, now)
	match := compareCatalog(c, map[string][]string{"local": {"one"}}, now)
	if !unavailable.Empty() || !strings.Contains(unavailable.Markdown(c, now), "No vendor listing") ||
		empty.Empty() || !match.Empty() ||
		!strings.Contains(match.Markdown(c, now), "matches every vendor compared: local") {
		t.Fatal(unavailable, empty, match)
	}
}

func TestRunNoKeysFailsFast(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	fetchCalled := false
	err := runWithProbes(
		context.Background(),
		nil,
		func(string) string { return "   " },
		func(context.Context, listing, string) ([]string, error) {
			fetchCalled = true
			return nil, nil
		},
		nil,
		&stdout,
		&stderr,
	)
	if err == nil {
		t.Fatal("expected error when zero vendor API keys are set")
	}
	if !strings.Contains(err.Error(), "no vendor listing credentials provided") {
		t.Fatalf("error %q does not mention missing vendor listing credentials", err)
	}
	if !strings.Contains(err.Error(), "-allow-no-keys") {
		t.Fatalf("error %q does not mention -allow-no-keys opt-in flag", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on failure, got %q", stdout.String())
	}
	if fetchCalled {
		t.Fatal("expected fetcher not to be called when no keys are configured")
	}
}

func TestRunAllowNoKeysPrintsOfflineReport(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	fetchCalled := false
	err := runWithProbes(
		context.Background(),
		[]string{"-allow-no-keys"},
		func(string) string { return "" },
		func(context.Context, listing, string) ([]string, error) {
			fetchCalled = true
			return nil, nil
		},
		nil,
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("unexpected error with -allow-no-keys: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "Reference catalog published ") || !strings.Contains(out, "No vendor listing was compared.") {
		t.Fatalf("unexpected offline report:\n%s", out)
	}
	if fetchCalled {
		t.Fatal("expected fetcher not to be called when no keys are configured")
	}
}

func TestRunWithConfiguredKeyComparesVendor(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	var fetched []string
	err := runWithProbes(
		context.Background(),
		nil,
		func(name string) string {
			if name == "OPENAI_API_KEY" {
				return "test-key"
			}
			return ""
		},
		func(_ context.Context, l listing, key string) ([]string, error) {
			if key != "test-key" {
				t.Errorf("unexpected key %q for %s", key, l.vendor)
			}
			fetched = append(fetched, l.vendor)
			return []string{"gpt-4o"}, nil
		},
		nil,
		&stdout,
		&stderr,
	)
	if err != nil {
		t.Fatalf("unexpected error with configured key: %v", err)
	}
	if !slices.Equal(fetched, []string{"openai"}) {
		t.Fatalf("expected only openai to be fetched, got %v", fetched)
	}
	out := stdout.String()
	if !strings.Contains(out, "Reference catalog published ") || strings.Contains(out, "No vendor listing was compared.") {
		t.Fatalf("unexpected report:\n%s", out)
	}
}

func TestRunRejectsUnexpectedArguments(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	err := runWithProbes(
		context.Background(),
		[]string{"extra"},
		func(string) string { return "" },
		func(context.Context, listing, string) ([]string, error) { return nil, nil },
		nil,
		&stdout,
		&stderr,
	)
	if err == nil {
		t.Fatal("expected error for unexpected positional argument")
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on argument error, got %q", stdout.String())
	}
}
