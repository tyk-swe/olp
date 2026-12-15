package main

import (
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
