package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type listedPackage struct {
	ImportPath string   `json:"ImportPath"`
	Imports    []string `json:"Imports"`
	Deps       []string `json:"Deps"`
}

func TestArchitectureBoundaries(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))

	cmd := exec.Command("go", "list", "-json", "./internal/...", "./cmd/...")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list failed: %v", err)
	}

	const modulePrefix = "github.com/tyk-swe/olp/"
	trim := func(p string) string { return strings.TrimPrefix(p, modulePrefix) }

	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode go list json: %v", err)
		}
		pkgs = append(pkgs, p)
	}

	adj := make(map[string][]string, len(pkgs))
	for _, p := range pkgs {
		ip := trim(p.ImportPath)
		var internalImps []string
		for _, imp := range p.Imports {
			if strings.HasPrefix(imp, modulePrefix) {
				internalImps = append(internalImps, trim(imp))
			}
		}
		adj[ip] = internalImps
	}

	for _, p := range pkgs {
		ip := trim(p.ImportPath)
		if ip == "internal/routing" || strings.HasPrefix(ip, "internal/routing/") {
			for _, rawDep := range p.Deps {
				dep := trim(rawDep)
				if dep == "internal/access" || dep == "internal/access/authz" || dep == "internal/access/httpkit" ||
					dep == "internal/release" || strings.HasPrefix(dep, "internal/release/") {
					t.Errorf("routing transitive boundary violation: %s depends on %s", ip, dep)
				}
			}
		}
		if ip == "internal/usage/rates" {
			for _, rawDep := range p.Deps {
				dep := trim(rawDep)
				if strings.Contains(dep, "github.com/jackc/pgx") ||
					dep == "internal/platform/database" || strings.HasPrefix(dep, "internal/platform/database/") {
					t.Errorf("rates boundary violation: %s depends on %s", ip, dep)
				}
			}
		}
		for _, rawImp := range p.Imports {
			imp := trim(rawImp)

			if ip == "internal/domain" || strings.HasPrefix(ip, "internal/domain/") {
				if (strings.HasPrefix(imp, "internal/") && !strings.HasPrefix(imp, "internal/domain")) ||
					imp == "net/http" || imp == "database/sql" ||
					strings.Contains(imp, "github.com/jackc/pgx") ||
					strings.Contains(imp, "github.com/valkey-io") {
					t.Errorf("domain boundary violation: %s imports %s", ip, imp)
				}
			}

			if ip == "internal/platform" || strings.HasPrefix(ip, "internal/platform/") {
				if strings.HasPrefix(imp, "internal/") &&
					!strings.HasPrefix(imp, "internal/platform") &&
					!strings.HasPrefix(imp, "internal/domain") {
					t.Errorf("platform boundary violation: %s imports %s", ip, imp)
				}
			}

			if ip == "internal/routing" || strings.HasPrefix(ip, "internal/routing/") {
				if strings.Contains(imp, "github.com/jackc/pgx") ||
					imp == "internal/platform/database" || strings.HasPrefix(imp, "internal/platform/database/") ||
					imp == "internal/platform/egress" || strings.HasPrefix(imp, "internal/platform/egress/") ||
					imp == "internal/access" || strings.HasPrefix(imp, "internal/access/") ||
					imp == "internal/release" || strings.HasPrefix(imp, "internal/release/") {
					t.Errorf("routing boundary violation: %s imports %s", ip, imp)
				}
			}

			if ip == "internal/access" || strings.HasPrefix(ip, "internal/access/") {
				if strings.HasPrefix(imp, "internal/") &&
					imp != "internal/access" && !strings.HasPrefix(imp, "internal/access/") &&
					!strings.HasPrefix(imp, "internal/domain/") && imp != "internal/domain" &&
					!strings.HasPrefix(imp, "internal/platform/") && imp != "internal/platform" &&
					imp != "internal/identity/authority" {
					t.Errorf("access boundary violation: %s imports %s", ip, imp)
				}
			}

			if ip == "internal/gateway" || strings.HasPrefix(ip, "internal/gateway/") {
				if imp == "internal/access" || strings.HasPrefix(imp, "internal/access/") {
					t.Errorf("gateway boundary violation: %s directly imports %s", ip, imp)
				}
			}

			if ip == "internal/gateway/kernel" {
				if strings.HasPrefix(imp, "internal/gateway/surface") || imp == "internal/gateway/pinned" {
					t.Errorf("kernel boundary violation: %s imports %s", ip, imp)
				}
			}

			if strings.HasPrefix(ip, "internal/gateway/") &&
				!strings.HasPrefix(ip, "internal/gateway/surface") &&
				ip != "internal/gateway/kernel" &&
				ip != "internal/gateway/probes" &&
				ip != "internal/gateway/pinned" {
				if imp == "internal/gateway/kernel" {
					t.Errorf("gateway layering violation: %s imports %s", ip, imp)
				}
			}
		}
	}

	// Track packages reachable from internal/gateway/** that still import internal/access/**.
	// Waves 3-4 shrink this allowlist as mixed runtime/management packages are split.
	allowedTransitiveAccessImporters := map[string]bool{
		"internal/export/capture":        true,
		"internal/export/destination":    true,
		"internal/guardrails/credential": true,
		"internal/guardrails/vendor":     true,
		"internal/identity":              true,
		"internal/identity/keys":         true,
		"internal/plugins":               true,
		"internal/projects":              true,
		"internal/providers/grants":      true,
		"internal/usage/completeness":    true,
		"internal/usage/pricebook":       true,
		"internal/usage/reports":         true,
		"internal/usage/retention":       true,
	}

	reachable := map[string]bool{}
	var queue []string
	for ip := range adj {
		if ip == "internal/gateway" || strings.HasPrefix(ip, "internal/gateway/") {
			queue = append(queue, ip)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if reachable[cur] {
			continue
		}
		reachable[cur] = true
		for _, nxt := range adj[cur] {
			if nxt == "internal/access" || strings.HasPrefix(nxt, "internal/access/") {
				continue
			}
			if !reachable[nxt] {
				queue = append(queue, nxt)
			}
		}
	}

	var observed []string
	for ip := range reachable {
		for _, imp := range adj[ip] {
			if imp == "internal/access" || strings.HasPrefix(imp, "internal/access/") {
				observed = append(observed, ip)
				break
			}
		}
	}
	slices.Sort(observed)
	for _, ip := range observed {
		if !allowedTransitiveAccessImporters[ip] {
			t.Errorf("new transitive gateway->access leak via %s (separate runtime from management HTTP handlers)", ip)
		}
	}
	for ip := range allowedTransitiveAccessImporters {
		if !slices.Contains(observed, ip) {
			t.Errorf("stale transitive gateway->access allowlist entry %s (remove it now that the leak is fixed)", ip)
		}
	}
}
