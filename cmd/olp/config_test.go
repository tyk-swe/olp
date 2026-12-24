package main

import (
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
		"OLP_PLUGIN_K8S_NAMESPACE": "custom", "OLP_PLUGIN_CONTROL_INTERNAL_URL": "http://control:8080", "OLP_PLUGIN_EGRESS_PROXY_URL": "http://control:8081", "OLP_PLUGIN_MAX_CONTAINERS": "3"}
	read := func(name string) string { return env[name] }
	cfg, err := Parse([]string{"control", "--plugin-max-containers=4"}, read, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	runtime := cfg.PluginRuntime
	if runtime.Driver != "kubernetes" || runtime.K8sNamespace != "custom" || runtime.MaxContainers != 4 || runtime.RunnerImage != "ghcr.io/tyk-swe/olp-runner:"+Version {
		t.Fatal("plugin runtime configuration ignored")
	}
	for _, arg := range []string{"--plugin-runtime-driver=unknown", "--plugin-max-containers=0", "--plugin-control-internal-url=file:///control", "--plugin-wake-timeout=0"} {
		if _, err := Parse([]string{"control", arg}, read, io.Discard); err == nil {
			t.Errorf("accepted %s", arg)
		}
	}
}

func TestPricingAutoSeedCatalogConfig(t *testing.T) {
	t.Parallel()
	baseEnv := map[string]string{"OLP_DATABASE_URL": "postgres://localhost/test"}
	cfg, err := Parse([]string{"all"}, func(name string) string { return baseEnv[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PricingAutoSeedCatalog {
		t.Fatal("PricingAutoSeedCatalog = false by default, want true")
	}

	optOutEnv := map[string]string{
		"OLP_DATABASE_URL":              "postgres://localhost/test",
		"OLP_PRICING_AUTO_SEED_CATALOG": "false",
	}
	cfg, err = Parse([]string{"all"}, func(name string) string { return optOutEnv[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PricingAutoSeedCatalog {
		t.Fatal("PricingAutoSeedCatalog = true with OLP_PRICING_AUTO_SEED_CATALOG=false, want false")
	}

	cfg, err = Parse([]string{"all", "--pricing-auto-seed-catalog=false"}, func(name string) string { return baseEnv[name] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PricingAutoSeedCatalog {
		t.Fatal("PricingAutoSeedCatalog = true with --pricing-auto-seed-catalog=false, want false")
	}
}
