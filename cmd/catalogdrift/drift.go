package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/providers/catalog"
)

const staleAfter = 90 * 24 * time.Hour

type driftReport struct {
	Unlisted            map[string][]string
	Missing             map[string][]string
	Retired             map[string][]string
	Stale               map[string][]string
	Compared, Unchecked []string
	CodeMode            *codeModeReport
}

func compareCatalog(c *catalog.Catalog, listed map[string][]string, now time.Time) driftReport {
	report := driftReport{Unlisted: map[string][]string{}, Missing: map[string][]string{}, Retired: map[string][]string{}, Stale: map[string][]string{}}
	for _, vendor := range c.Vendors {
		names := map[string]bool{}
		for _, model := range vendor.Models {
			names[model.ID] = true
			for _, alias := range model.Aliases {
				names[alias] = true
			}
			if retired(model, now) {
				report.Retired[vendor.ID] = append(report.Retired[vendor.ID], model.ID)
			}
			for _, price := range model.Prices {
				if now.Sub(price.Provenance.ObservedAt) > staleAfter {
					report.Stale[vendor.ID] = append(report.Stale[vendor.ID], model.ID)
					break
				}
			}
		}
		models, compared := listed[vendor.ID]
		if !compared {
			report.Unchecked = append(report.Unchecked, vendor.ID)
			continue
		}
		report.Compared = append(report.Compared, vendor.ID)
		listing := map[string]bool{}
		for _, name := range models {
			listing[name] = true
			if !names[name] {
				report.Unlisted[vendor.ID] = append(report.Unlisted[vendor.ID], name)
			}
		}
		for _, model := range vendor.Models {
			present := listing[model.ID] || slices.ContainsFunc(model.Aliases, func(alias string) bool { return listing[alias] })
			if !present && !retired(model, now) {
				report.Missing[vendor.ID] = append(report.Missing[vendor.ID], model.ID)
			}
		}
	}
	for _, findings := range []map[string][]string{report.Unlisted, report.Missing, report.Retired, report.Stale} {
		for vendor := range findings {
			slices.Sort(findings[vendor])
		}
	}
	slices.Sort(report.Unchecked)
	return report
}

func retired(model catalog.Model, now time.Time) bool {
	return model.Lifecycle != nil && model.Lifecycle.RetiresAt != nil && !model.Lifecycle.RetiresAt.Time().After(now)
}

func (r driftReport) Empty() bool {
	return len(r.Unlisted) == 0 && len(r.Missing) == 0 && len(r.Retired) == 0 && len(r.Stale) == 0
}

func (r driftReport) Markdown(c *catalog.Catalog, now time.Time) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Reference catalog published %s, compared %s.\n\n", c.PublishedAt.UTC().Format(time.DateOnly), now.UTC().Format(time.DateOnly))
	switch {
	case len(r.Compared) == 0:
		out.WriteString("No vendor listing was compared.\n\n")
	case r.Empty():
		fmt.Fprintf(&out, "The catalog matches every vendor compared: %s.\n\n", strings.Join(r.Compared, ", "))
	}
	section := func(title, explanation string, findings map[string][]string) {
		if len(findings) == 0 {
			return
		}
		fmt.Fprintf(&out, "## %s\n\n%s\n\n", title, explanation)
		vendors := make([]string, 0, len(findings))
		for vendor := range findings {
			vendors = append(vendors, vendor)
		}
		slices.Sort(vendors)
		for _, vendor := range vendors {
			fmt.Fprintf(&out, "- **%s**: `%s`\n", vendor, strings.Join(findings[vendor], "`, `"))
		}
		out.WriteString("\n")
	}
	section("Listed but not in the catalog", "Add each from the vendor's pricing and model pages, or note why it has no list price.", r.Unlisted)
	section("In the catalog but no longer listed", "Check the vendor's deprecation page and record the retirement.", r.Missing)
	section("Past retirement", "Remove each retired model from the catalog.", r.Retired)
	section("Observed more than 90 days ago", "Re-read each vendor's pricing page and update the observation time.", r.Stale)
	if len(r.Unchecked) > 0 {
		fmt.Fprintf(&out, "Not compared, no listing credentials: %s.\n", strings.Join(r.Unchecked, ", "))
	}
	if r.CodeMode != nil {
		r.CodeMode.writeMarkdown(&out)
	}
	return out.String()
}
