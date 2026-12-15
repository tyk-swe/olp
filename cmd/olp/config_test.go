package main

import (
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/ingest"
)

func TestDeploymentAndStreamRecoveryAcceptTheConfiguredRegion(t *testing.T) {
	t.Parallel()
	env := map[string]string{"OLP_DATABASE_URL": "postgres://localhost/test", "OLP_REGION": "US-East-1"}
	cfg, err := Parse([]string{"control"}, func(name string) string { return env[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Region != env["OLP_REGION"] {
		t.Fatalf("configured region changed to %q", cfg.Region)
	}
	region, err := jsonschema.NewCompiler().Compile("../../deploy/helm/values.schema.json#/properties/config/properties/region")
	if err != nil {
		t.Fatal(err)
	}
	if err := region.Validate(cfg.Region); err != nil {
		t.Errorf("Helm refused region %q: %v", cfg.Region, err)
	}
	psql := filepath.Join(t.TempDir(), "psql")
	if err := os.WriteFile(psql, []byte("#!/bin/sh\ncat >/dev/null\nprintf 't\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-01T00:00:00Z"
	cmd := exec.CommandContext(t.Context(), "bash", "../../scripts/record-request-metadata-stream-loss.sh", "test", "1", "exact", at, at)
	cmd.Env = []string{"OLP_CONFIRM_REQUEST_METADATA_STREAM_LOSS=record-explicit-gap", "OLP_DATABASE_URL=" + cfg.Database.URL, "OLP_PSQL=" + psql, "OLP_REGION=" + cfg.Region}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stream recovery refused region %q: %v\n%s", cfg.Region, err, output)
	}
}

func TestProcessIdentitiesUseProvidedHost(t *testing.T) {
	t.Setenv("HOSTNAME", "ambient-host")
	host := "provided-host"
	env := map[string]string{"HOSTNAME": host, "OLP_DATABASE_URL": "postgres://localhost/test"}
	cfg, err := Parse([]string{"control"}, func(name string) string { return env[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, identity := range []string{completeness.GatewayInstance(cfg.Hostname), ingest.ConsumerName(cfg.Hostname)} {
		if !strings.HasPrefix(identity, host+"-") {
			t.Fatalf("identity %q does not use provided host %q", identity, host)
		}
	}
}

func TestCommandFlagsPreserveValuesWithoutReadingConfigurationEnvironment(t *testing.T) {
	for _, test := range []struct {
		args       []string
		dryRun     bool
		consoleDir string
	}{
		{[]string{"--console-dir", "--dry-run"}, false, "--dry-run"},
		{[]string{"--console-dir", "assets", "--dry-run"}, true, "assets"},
		{[]string{"--dry-run", "--console-dir", "assets", "--dry-run=false"}, false, "assets"},
	} {
		var dryRun bool
		cfg, err := parseWithFlags(append([]string{"all"}, test.args...), func(name string) string {
			return map[string]string{"OLP_DATABASE_URL": "postgres://localhost/test", "OLP_DRY_RUN": "true"}[name]
		}, io.Discard, func(f *flag.FlagSet) { f.BoolVar(&dryRun, "dry-run", false, "dry run") })
		if err != nil {
			t.Fatal(err)
		}
		if dryRun != test.dryRun {
			t.Errorf("%v: dry run=%v, want %v", test.args, dryRun, test.dryRun)
		}
		if cfg.HTTP.ConsoleDir != test.consoleDir {
			t.Errorf("console directory=%q, want %q", cfg.HTTP.ConsoleDir, test.consoleDir)
		}
	}
}

func TestParseRejectsNaNTraceSampleRatio(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args  []string
		ratio string
	}{
		{[]string{"control", "--trace-sample-ratio=NaN"}, ""},
		{[]string{"control"}, "NaN"},
	} {
		env := map[string]string{"OLP_DATABASE_URL": "postgres://localhost/test", "OLP_TRACE_SAMPLE_RATIO": tc.ratio}
		_, err := Parse(tc.args, func(name string) string { return env[name] }, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "OLP_TRACE_SAMPLE_RATIO") {
			t.Errorf("Parse(%v) error = %v, want trace sample ratio error", tc.args, err)
		}
	}
}

func TestParseReportsFullUsageAndEnvParseDetails(t *testing.T) {
	t.Parallel()
	_, err := Parse(nil, func(string) string { return "" }, io.Discard)
	if err == nil {
		t.Fatal("expected usage error when called with no arguments")
	}
	for _, want := range []string{"migrate", "doctor", "setup-token", "client-env", "code-setup", "version"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no-args usage %q missing %q", err.Error(), want)
		}
	}

	env := map[string]string{
		"OLP_DATABASE_URL":             "postgres://localhost/test",
		"OLP_SHUTDOWN_TIMEOUT":         "not-a-duration",
		"OLP_DATABASE_MAX_CONNECTIONS": "not-an-int",
	}
	_, err = Parse([]string{"all"}, func(name string) string { return env[name] }, io.Discard)
	if err == nil {
		t.Fatal("expected error for invalid environment variables")
	}
	for _, want := range []string{"OLP_SHUTDOWN_TIMEOUT", "OLP_DATABASE_MAX_CONNECTIONS", "parse error"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("env parse error %q missing %q", err.Error(), want)
		}
	}
}

func TestLocalDeployment(t *testing.T) {
	env := map[string]string{
		"OLP_DATABASE_URL":                 "postgres://localhost/test",
		"OLP_LISTEN_ADDR":                  ":8080",
		"OLP_OBSERVABILITY_LISTEN_ADDR":    "localhost:9090",
		"OLP_VALKEY_URL":                   "valkey://localhost:6379/0",
		"OLP_CACHE_VALKEY_URL":             "valkey://localhost:6379/?db=1",
		"OLP_AUTH_HMAC_KEY":                strings.Repeat("aa", 32),
		"OLP_MASTER_KEY":                   strings.Repeat("ff", 32),
		"OLP_BOOTSTRAP_TOKEN":              strings.Repeat("b", 32),
		"OLP_GATEWAY_CORS_ALLOWED_ORIGINS": "https://*.example.org/,*",
		"OLP_MANAGEMENT_ALLOWED_CIDRS":     "10.0.0.5,::1",
	}
	cfg, err := Parse([]string{"all"}, func(name string) string { return env[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	_, keys, err := loadSecrets(t.Context(), cfg, "test")
	if err != nil || !keys.Has(1) {
		t.Fatalf("inline keys: %v", err)
	}
	if token, ok := cfg.Secrets.bootstrapToken(); !ok || token != env["OLP_BOOTSTRAP_TOKEN"] {
		t.Fatal("inline token unavailable")
	}
	if _, err := cfg.Egress.policy().ValidateEndpoint("http://local_ollama/v1?api=1"); err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.ConnectionMaxAgeSeconds != 0 || cfg.HTTP.GatewayCORSAllowedOrigins[0] != "https://*.example.org" || cfg.HTTP.ManagementAllowedCIDRs[1].Bits() != 128 {
		t.Fatal("unexpected HTTP settings")
	}
}

func TestPluginRuntimeConfiguration(t *testing.T) {
	t.Parallel()
	env := map[string]string{"OLP_DATABASE_URL": "postgres://localhost/test", "OLP_PLUGIN_RUNTIME_DRIVER": "kubernetes",
		"OLP_PLUGIN_K8S_NAMESPACE": "custom", "OLP_PLUGIN_KUBERNETES_NAMESPACE": "chart", "OLP_PLUGIN_CONTROL_INTERNAL_URL": "http://control:8080", "OLP_PLUGIN_EGRESS_PROXY_URL": "http://control:8081", "OLP_PLUGIN_MAX_CONTAINERS": "3"}
	read := func(name string) string { return env[name] }
	cfg, err := Parse([]string{"control", "--plugin-max-containers=4"}, read, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	runtime := cfg.PluginRuntime
	if runtime.Driver != "kubernetes" || runtime.K8sNamespace != "custom" || runtime.MaxContainers != 4 || runtime.RunnerImage != "ghcr.io/tyk-swe/olp-runner:"+Version {
		t.Fatal("plugin runtime configuration ignored")
	}
	chart, err := Parse([]string{"control"}, func(name string) string {
		if name == "OLP_PLUGIN_K8S_NAMESPACE" {
			return ""
		}
		return read(name)
	}, io.Discard)
	if err != nil || chart.PluginRuntime.K8sNamespace != "chart" {
		t.Fatal("ignored chart namespace", err)
	}
	for _, arg := range []string{"--plugin-runtime-driver=unknown", "--plugin-max-containers=0", "--plugin-control-internal-url=file:///control", "--plugin-wake-timeout=0"} {
		if _, err := Parse([]string{"control", arg}, read, io.Discard); err == nil {
			t.Errorf("accepted %s", arg)
		}
	}
}
