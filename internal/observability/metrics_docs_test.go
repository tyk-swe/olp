package observability

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	olpMetricNameRe = regexp.MustCompile(`^olp_[a-z0-9_]+$`)
	docMetricRe     = regexp.MustCompile("`(olp_[a-z0-9_]+)`")
	yamlMetricRe    = regexp.MustCompile(`\b(olp_[a-z0-9_]+)\b`)
)

func TestPrometheusMetricDocumentationCoverage(t *testing.T) {
	t.Parallel()

	root := findRepoRoot(t)

	shipped, err := collectShippedGoMetrics(root)
	if err != nil {
		t.Fatalf("collect shipped Go metrics: %v", err)
	}
	if len(shipped) == 0 {
		t.Fatal("expected to discover shipped olp_* Prometheus metrics, found none")
	}

	obsDocPath := filepath.Join(root, "docs", "operate", "observability.md")
	obsDocBytes, err := os.ReadFile(obsDocPath)
	if err != nil {
		t.Fatalf("read %s: %v", obsDocPath, err)
	}
	documented := extractDocumentedMetrics(string(obsDocBytes))

	if missing := findUndocumentedShippedMetrics(shipped, documented); len(missing) > 0 {
		var b strings.Builder
		b.WriteString("undocumented shipped Prometheus metrics (add them to docs/operate/observability.md):\n")
		for _, item := range missing {
			fmt.Fprintf(&b, "  - %s (defined in %s)\n", item.name, item.source)
		}
		t.Error(b.String())
	}

	monitoringPath := filepath.Join(root, "deploy", "helm", "templates", "monitoring.yaml")
	monitoringBytes, err := os.ReadFile(monitoringPath)
	if err != nil {
		t.Fatalf("read %s: %v", monitoringPath, err)
	}
	alerted := extractMonitoringMetrics(string(monitoringBytes))
	if len(alerted) == 0 {
		t.Fatalf("expected to discover olp_* metrics in %s, found none", monitoringPath)
	}

	if missing := findUndocumentedMonitoringMetrics(alerted, documented); len(missing) > 0 {
		var b strings.Builder
		b.WriteString("Prometheus metrics referenced in deploy/helm/templates/monitoring.yaml are missing from docs/operate/observability.md:\n")
		for _, name := range missing {
			fmt.Fprintf(&b, "  - %s\n", name)
		}
		t.Error(b.String())
	}
}

func TestMetricDocCoverageHelpers(t *testing.T) {
	t.Parallel()

	documented := extractDocumentedMetrics("Documented: `olp_ready`, `olp_request_duration_seconds`, `olp_http_admission_capacity`.")

	t.Run("detects undocumented shipped metric", func(t *testing.T) {
		shipped := map[string]string{
			"olp_ready":            "internal/observability/serve.go",
			"olp_undocumented_new": "internal/example/metrics.go",
		}
		missing := findUndocumentedShippedMetrics(shipped, documented)
		if len(missing) != 1 || missing[0].name != "olp_undocumented_new" {
			t.Fatalf("got missing=%v, want [olp_undocumented_new]", missing)
		}
	})

	t.Run("detects undocumented monitoring metric and normalizes histogram suffixes", func(t *testing.T) {
		yamlText := `
expr: histogram_quantile(0.95, sum by (route, le) (rate(olp_request_duration_seconds_bucket[5m]))) > 5
expr: olp_ready < 1
expr: olp_missing_alert_metric > 0
`
		alerted := extractMonitoringMetrics(yamlText)
		missing := findUndocumentedMonitoringMetrics(alerted, documented)
		if len(missing) != 1 || missing[0] != "olp_missing_alert_metric" {
			t.Fatalf("got missing=%v, want [olp_missing_alert_metric]", missing)
		}
	})
}

type missingMetric struct {
	name   string
	source string
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root containing go.mod")
		}
		dir = parent
	}
}

func collectShippedGoMetrics(root string) (map[string]string, error) {
	fset := token.NewFileSet()
	metrics := make(map[string]string)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "console", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if !importsPrometheus(file) {
			return nil
		}

		relPath, err := filepath.Rel(root, path)
		if err != nil {
			relPath = path
		}
		relPath = filepath.ToSlash(relPath)

		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				if len(node.Args) > 0 {
					if name, ok := olpMetricStringLiteral(node.Args[0]); ok {
						if _, exists := metrics[name]; !exists {
							metrics[name] = relPath
						}
					}
				}
			case *ast.CompositeLit:
				if name, ok := optsMetricName(node); ok {
					if _, exists := metrics[name]; !exists {
						metrics[name] = relPath
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return metrics, nil
}

func importsPrometheus(file *ast.File) bool {
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if strings.HasPrefix(path, "github.com/prometheus/client_golang/prometheus") ||
			path == "github.com/tyk-swe/olp/internal/platform/metric" {
			return true
		}
	}
	return false
}

func olpMetricStringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	if !olpMetricNameRe.MatchString(val) {
		return "", false
	}
	return val, true
}

func optsMetricName(lit *ast.CompositeLit) (string, bool) {
	var namespace, subsystem, name string
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		valLit, ok := kv.Value.(*ast.BasicLit)
		if !ok || valLit.Kind != token.STRING {
			continue
		}
		val, err := strconv.Unquote(valLit.Value)
		if err != nil {
			continue
		}
		switch key.Name {
		case "Namespace":
			namespace = val
		case "Subsystem":
			subsystem = val
		case "Name":
			name = val
		}
	}
	if name == "" {
		return "", false
	}
	parts := make([]string, 0, 3)
	if namespace != "" {
		parts = append(parts, namespace)
	}
	if subsystem != "" {
		parts = append(parts, subsystem)
	}
	parts = append(parts, name)
	full := strings.Join(parts, "_")
	if !olpMetricNameRe.MatchString(full) {
		return "", false
	}
	return full, true
}

func extractDocumentedMetrics(markdown string) map[string]struct{} {
	documented := make(map[string]struct{})
	for _, match := range docMetricRe.FindAllStringSubmatch(markdown, -1) {
		documented[match[1]] = struct{}{}
	}
	return documented
}

func extractMonitoringMetrics(yamlText string) []string {
	seen := make(map[string]struct{})
	for _, match := range yamlMetricRe.FindAllStringSubmatch(yamlText, -1) {
		seen[match[1]] = struct{}{}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func findUndocumentedShippedMetrics(shipped map[string]string, documented map[string]struct{}) []missingMetric {
	var missing []missingMetric
	for name, source := range shipped {
		if _, ok := documented[name]; !ok {
			missing = append(missing, missingMetric{name: name, source: source})
		}
	}
	slices.SortFunc(missing, func(a, b missingMetric) int {
		return strings.Compare(a.name, b.name)
	})
	return missing
}

func findUndocumentedMonitoringMetrics(alerted []string, documented map[string]struct{}) []string {
	var missing []string
	for _, name := range alerted {
		if _, ok := documented[name]; ok {
			continue
		}
		base := normalizeSeriesName(name)
		if _, ok := documented[base]; ok {
			continue
		}
		missing = append(missing, name)
	}
	return missing
}

func normalizeSeriesName(name string) string {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix)
		}
	}
	return name
}
