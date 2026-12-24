package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var docEnvVarRe = regexp.MustCompile("`(OLP_[A-Z0-9_]+)`")

func TestConfigFlagsDocumented(t *testing.T) {
	t.Parallel()

	path := filepath.Join("..", "..", "docs", "operate", "configuration.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var cfg Config
	f := flag.NewFlagSet("olp", flag.ContinueOnError)
	cfg.registerFlags(f)

	registered := collectRegisteredFlagEnvVars(f)
	if len(registered) == 0 {
		t.Fatal("expected Config.registerFlags to register flags, found none")
	}

	documented := extractDocumentedEnvVars(string(raw))
	if missing := findUndocumentedEnvVars(registered, documented); len(missing) > 0 {
		var b strings.Builder
		b.WriteString("undocumented CLI flag environment variables (add them to docs/operate/configuration.md):\n")
		for _, item := range missing {
			fmt.Fprintf(&b, "  - %s (from --%s)\n", item.envVar, item.flagName)
		}
		t.Error(b.String())
	}
}

func TestFindUndocumentedEnvVars(t *testing.T) {
	t.Parallel()

	documented := extractDocumentedEnvVars("| `OLP_DATABASE_URL` | required |\n| `OLP_LOG_LEVEL` | `info` |\n")
	registered := []flagEnvVar{
		{flagName: "database-url", envVar: "OLP_DATABASE_URL"},
		{flagName: "log-level", envVar: "OLP_LOG_LEVEL"},
		{flagName: "pricing-auto-seed-catalog", envVar: "OLP_PRICING_AUTO_SEED_CATALOG"},
	}

	missing := findUndocumentedEnvVars(registered, documented)
	if len(missing) != 1 || missing[0].envVar != "OLP_PRICING_AUTO_SEED_CATALOG" {
		t.Fatalf("got missing=%v, want [OLP_PRICING_AUTO_SEED_CATALOG]", missing)
	}
}

type flagEnvVar struct {
	flagName string
	envVar   string
}

func collectRegisteredFlagEnvVars(f *flag.FlagSet) []flagEnvVar {
	var vars []flagEnvVar
	f.VisitAll(func(fl *flag.Flag) {
		vars = append(vars, flagEnvVar{
			flagName: fl.Name,
			envVar:   "OLP_" + strings.ToUpper(strings.ReplaceAll(fl.Name, "-", "_")),
		})
	})
	return vars
}

func extractDocumentedEnvVars(markdown string) map[string]struct{} {
	documented := make(map[string]struct{})
	for _, match := range docEnvVarRe.FindAllStringSubmatch(markdown, -1) {
		documented[match[1]] = struct{}{}
	}
	return documented
}

func findUndocumentedEnvVars(registered []flagEnvVar, documented map[string]struct{}) []flagEnvVar {
	var missing []flagEnvVar
	for _, item := range registered {
		if _, ok := documented[item.envVar]; !ok {
			missing = append(missing, item)
		}
	}
	slices.SortFunc(missing, func(a, b flagEnvVar) int {
		return strings.Compare(a.envVar, b.envVar)
	})
	return missing
}
