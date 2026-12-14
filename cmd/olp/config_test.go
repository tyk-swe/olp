package main

import (
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/ingest"
)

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
