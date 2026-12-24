package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

type databaseFlagValues struct{ databaseFile, databasePasswordFile, databasePasswordFileURL, databaseReadFile string }
type valkeyFlagValues struct{ valkeyFile, cacheValkeyFile string }
type httpFlagValues struct{ trustedProxies, managementCIDRs, corsOrigins string }
type egressFlagValues struct{ egressCIDRs, egressHosts string }
type telemetryFlagValues struct{ level, metricsTenantLabels string }

type configFlagValues struct {
	database  databaseFlagValues
	valkey    valkeyFlagValues
	http      httpFlagValues
	egress    egressFlagValues
	telemetry telemetryFlagValues
}

func (c *Config) registerFlags(f *flag.FlagSet) *configFlagValues {
	f.StringVar(&c.Region, "region", "", "deployment region for regional limits and local provider preference")
	f.StringVar(&c.MCPExecutableDir, "mcp-executable-dir", "", "absolute directory of native MCP stdio executables")
	f.BoolVar(&c.LocalLoginEnabled, "local-login-enabled", true, "allow password sign-in")
	f.BoolVar(&c.PricingAutoSeedCatalog, "pricing-auto-seed-catalog", true, "automatically seed the bundled signed reference catalog as Revision 1 when pricing is empty")
	c.PluginRuntime.registerFlags(f)
	c.Admission.registerFlags(f)
	c.Media.registerFlags(f)
	c.Secrets.registerFlags(f)
	c.Timeouts.registerFlags(f)
	v := new(configFlagValues)
	c.Database.registerFlags(f, &v.database)
	c.Valkey.registerFlags(f, &v.valkey)
	c.HTTP.registerFlags(f, &v.http)
	c.Egress.registerFlags(f, &v.egress)
	c.Telemetry.registerFlags(f, &v.telemetry)
	return v
}

func (c *DatabaseConfig) registerFlags(f *flag.FlagSet, v *databaseFlagValues) {
	f.StringVar(&c.URL, "database-url", "", "PostgreSQL URL (OLP_DATABASE_URL)")
	f.StringVar(&v.databaseFile, "database-url-file", "", "file containing PostgreSQL URL")
	f.StringVar(&v.databasePasswordFile, "database-password-file", "", "mounted PostgreSQL password when the URL provides none")
	f.StringVar(&v.databasePasswordFileURL, "database-password-file-url", "", "apply the mounted PostgreSQL password only to this PostgreSQL endpoint")
	f.StringVar(&c.ReadURL, "database-read-url", "", "optional PostgreSQL replica for runtime release and authority reads")
	f.StringVar(&v.databaseReadFile, "database-read-url-file", "", "file containing optional PostgreSQL read-replica URL")
	f.IntVar(&c.MaxConnections, "database-max-connections", 20, "PostgreSQL pool capacity")
	f.StringVar(&c.RuntimeRole, "runtime-role", "", "existing runtime role granted access by migrate")
}

func (c *ValkeyConfig) registerFlags(f *flag.FlagSet, v *valkeyFlagValues) {
	f.StringVar(&c.CacheURL, "cache-valkey-url", "", "optional response cache Valkey URL")
	f.StringVar(&v.cacheValkeyFile, "cache-valkey-url-file", "", "file containing response cache Valkey URL")
	f.StringVar(&c.CacheCAFile, "cache-valkey-tls-ca-file", "", "PEM trust roots for response cache Valkey")
	f.StringVar(&c.URL, "valkey-url", "", "Redis or Valkey URL, required for worker")
	f.StringVar(&v.valkeyFile, "valkey-url-file", "", "file containing Valkey URL")
	f.StringVar(&c.CAFile, "valkey-tls-ca-file", "", "PEM trust roots for Valkey TLS")
}

func (c *HTTPConfig) registerFlags(f *flag.FlagSet, v *httpFlagValues) {
	f.StringVar(&c.ListenAddr, "listen-addr", "127.0.0.1:8080", "public listener")
	f.StringVar(&c.ObservabilityListenAddr, "observability-listen-addr", "127.0.0.1:9090", "private health listener")
	f.StringVar(&c.PublicOrigin, "public-origin", "http://127.0.0.1:8080", "browser origin")
	f.StringVar(&c.ConsoleDir, "console-dir", "console/build", "static console directory")
	f.StringVar(&v.corsOrigins, "gateway-cors-allowed-origins", "", "comma-separated origins allowed to call the inference API")
	f.StringVar(&v.trustedProxies, "trusted-proxy-cidrs", "", "comma-separated CIDRs allowed to supply X-Forwarded-For")
	f.StringVar(&v.managementCIDRs, "management-allowed-cidrs", "", "comma-separated client CIDRs allowed to reach management and console; empty allows all")
	f.IntVar(&c.MaxConnections, "http-max-connections", 1024, "maximum accepted connections per listener")
	f.IntVar(&c.ConnectionMaxAgeSeconds, "http-connection-max-age-seconds", 0, "connection lifetime before graceful drain (0 disables)")
	f.IntVar(&c.ConnectionDrainTimeoutSeconds, "http-connection-drain-timeout-seconds", 30, "maximum age drain time")
	f.Int64Var(&c.MaxJSONBodyBytes, "http-max-json-body-bytes", 32<<20, "largest JSON request body, before and after decompression")
}

func (c *AdmissionConfig) registerFlags(f *flag.FlagSet) {
	f.IntVar(&c.MaxInFlightInference, "http-max-in-flight-inference-requests", 256, "inference work admission")
	f.IntVar(&c.MaxInFlightManagement, "http-max-in-flight-management-requests", 32, "management and console request admission")
	f.IntVar(&c.QueueDepth, "http-admission-queue-depth", 0, "inference requests that may wait for admission by priority")
	f.DurationVar(&c.QueueTimeout, "http-admission-queue-timeout", 2*time.Second, "longest wait in the admission queue")
	f.IntVar(&c.MaxInFlightShadow, "http-max-in-flight-shadow-requests", 16, "mirrored shadow attempts in flight; excess mirrors are dropped")
}

func (c *MediaConfig) registerFlags(f *flag.FlagSet) {
	f.StringVar(&c.SpoolDir, "media-spool-dir", "", "directory for bounded media staging; defaults to the system temp directory")
	f.Int64Var(&c.SpoolCapacityBytes, "media-spool-capacity-bytes", staging.DefaultCapacityBytes, "media spool capacity in bytes")
	f.IntVar(&c.MaxInlineItems, "http-max-inline-media-items", 32, "maximum inline media items")
	f.Int64Var(&c.MaxInlineItemBytes, "http-max-inline-media-item-bytes", 10<<20, "maximum decoded bytes per inline media item")
	f.Int64Var(&c.MaxInlineTotalBytes, "http-max-inline-media-total-bytes", 20<<20, "maximum decoded inline media bytes per request")
	f.Int64Var(&c.MaxBodyBytes, "http-max-media-body-bytes", 67108864, "largest raw or multipart media request body")
}

func (c *EgressConfig) registerFlags(f *flag.FlagSet, v *egressFlagValues) {
	f.BoolVar(&c.Strict, "egress-strict", false, "restrict outbound destinations to public HTTPS and configured exceptions")
	f.StringVar(&c.ConnectorConfigFile, "connector-config-file", "", "mounted provider transport configuration")
	f.StringVar(&v.egressCIDRs, "provider-egress-allow-cidrs", "", "comma-separated CIDRs exempt from the non-public provider egress denylist")
	f.StringVar(&v.egressHosts, "provider-egress-allow-http-hosts", "", "comma-separated hosts whose provider endpoints may use plain HTTP")
	f.Int64Var(&c.MaxResponseBytes, "provider-max-response-bytes", 16777216, "largest buffered provider response body")
	f.Int64Var(&c.MaxEventBytes, "provider-max-event-bytes", 1048576, "largest single streamed provider event")
}

func (c *TelemetryConfig) registerFlags(f *flag.FlagSet, v *telemetryFlagValues) {
	f.StringVar(&v.level, "log-level", "info", "debug, info, warn, or error (OLP_LOG_LEVEL)")
	f.StringVar(&c.OTLPTracesEndpoint, "otlp-traces-endpoint", "", "OTLP/HTTP trace export URL")
	f.StringVar(&c.OTLPHeadersFile, "otlp-headers-file", "", "mounted JSON object of OTLP exporter headers")
	f.BoolVar(&c.TraceKeepErrors, "trace-keep-errors", false, "retain locally rooted failed traces")
	f.DurationVar(&c.TraceKeepSlowerThan, "trace-keep-slower-than", 0, "retain locally rooted traces exceeding this duration")
	f.Float64Var(&c.TraceSampleRatio, "trace-sample-ratio", 1.0, "trace sampling ratio")
	f.BoolVar(&c.TracePropagateUpstream, "trace-propagate-upstream", true, "inject W3C trace context into provider requests")
	f.BoolVar(&c.TraceAcceptInbound, "trace-accept-inbound", true, "accept inbound W3C trace context")
	f.StringVar(&v.metricsTenantLabels, "metrics-tenant-labels", "", "comma-separated business metric tenant labels: project, key, end_user (OLP_METRICS_TENANT_LABELS)")
	f.IntVar(&c.MetricsSeriesCap, "metrics-series-cap", 20000, "business metric series admitted per process")
}

func (c *SecretsConfig) registerFlags(f *flag.FlagSet) {
	f.StringVar(&c.AuthHMACKey, "auth-hmac-key", "", "hex/base64 authentication key")
	f.StringVar(&c.MasterKey, "master-key", "", "master key or JSON key ring")
	f.StringVar(&c.BootstrapToken, "bootstrap-token", "", "first-owner bootstrap token")
	f.StringVar(&c.AuthHMACKeyFile, "auth-hmac-key-file", "", "mounted hex/base64 authentication key")
	f.StringVar(&c.BootstrapTokenFile, "bootstrap-token-file", "", "mounted first-owner bootstrap token")
	f.StringVar(&c.MasterKeyFile, "master-key-file", "", "mounted master key or JSON key ring")
}

func (c *TimeoutsConfig) registerFlags(f *flag.FlagSet) {
	f.DurationVar(&c.Request, "dependency-request-timeout", 2*time.Second, "dependency request deadline")
	f.DurationVar(&c.Startup, "startup-timeout", 10*time.Second, "startup deadline")
	f.DurationVar(&c.Shutdown, "shutdown-timeout", 30*time.Second, "total shutdown deadline")
}

func (v *configFlagValues) resolve(c Config, getenv func(string) string) (Config, error) {
	for origin := range strings.SplitSeq(v.http.corsOrigins, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			c.HTTP.GatewayCORSAllowedOrigins = append(c.HTTP.GatewayCORSAllowedOrigins, strings.TrimSuffix(origin, "/"))
		}
	}
	var err error
	if c.Database.URL, err = secretURL(c.Database.URL, v.database.databaseFile, "OLP_DATABASE_URL"); err != nil {
		return c, err
	}
	if v.database.databasePasswordFile != "" && getenv("PGPASSWORD") == "" {
		if c.Database.URL, err = applyDatabasePassword(c.Database.URL, v.database.databasePasswordFile, v.database.databasePasswordFileURL); err != nil {
			return c, err
		}
	}
	if c.Database.ReadURL, err = secretURL(c.Database.ReadURL, v.database.databaseReadFile, "OLP_DATABASE_READ_URL"); err != nil {
		return c, err
	}
	if c.Valkey.CacheURL, err = secretURL(c.Valkey.CacheURL, v.valkey.cacheValkeyFile, "OLP_CACHE_VALKEY_URL"); err != nil {
		return c, err
	}
	if c.Valkey.URL, err = secretURL(c.Valkey.URL, v.valkey.valkeyFile, "OLP_VALKEY_URL"); err != nil {
		return c, err
	}
	for _, secret := range []struct{ name, path string }{
		{"OLP_AUTH_HMAC_KEY", c.Secrets.AuthHMACKeyFile},
		{"OLP_MASTER_KEY", c.Secrets.MasterKeyFile},
	} {
		if secret.path != "" {
			if _, err := secretURL("", secret.path, secret.name); err != nil {
				return c, err
			}
		}
	}
	if c.HTTP.TrustedProxyCIDRs, err = parseCIDRs("OLP_TRUSTED_PROXY_CIDRS", v.http.trustedProxies); err != nil {
		return c, err
	}
	if c.HTTP.ManagementAllowedCIDRs, err = parseCIDRs("OLP_MANAGEMENT_ALLOWED_CIDRS", v.http.managementCIDRs); err != nil {
		return c, err
	}
	if len(c.HTTP.ManagementAllowedCIDRs) == 0 && strings.TrimSpace(v.http.managementCIDRs) != "" {
		return c, errors.New("OLP_MANAGEMENT_ALLOWED_CIDRS must list CIDR prefixes")
	}
	if c.Egress.AllowCIDRs, err = parseCIDRs("OLP_PROVIDER_EGRESS_ALLOW_CIDRS", v.egress.egressCIDRs); err != nil {
		return c, err
	}
	for host := range strings.SplitSeq(v.egress.egressHosts, ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			c.Egress.AllowHTTPHosts = append(c.Egress.AllowHTTPHosts, host)
		}
	}
	if c.Telemetry.MetricsTenantLabels, err = telemetry.ParseMetricsTenantLabels(v.telemetry.metricsTenantLabels); err != nil {
		return c, fmt.Errorf("OLP_METRICS_TENANT_LABELS %w", err)
	}
	if err = c.Telemetry.LogLevel.UnmarshalText([]byte(v.telemetry.level)); err != nil {
		return c, errors.New("OLP_LOG_LEVEL must be debug, info, warn, or error")
	}
	if c.Telemetry.LogLevel != slog.LevelDebug && c.Telemetry.LogLevel != slog.LevelInfo && c.Telemetry.LogLevel != slog.LevelWarn && c.Telemetry.LogLevel != slog.LevelError {
		return c, errors.New("OLP_LOG_LEVEL must be debug, info, warn, or error")
	}
	return c, c.Validate()
}

func (c *PluginRuntimeConfig) registerFlags(f *flag.FlagSet) {
	f.StringVar(&c.Driver, "plugin-runtime-driver", "none", "managed runner driver (none, docker or kubernetes)")
	f.StringVar(&c.DockerProxyURL, "plugin-docker-proxy-url", "", "Docker proxy URL")
	f.StringVar(&c.DockerProxyTokenFile, "plugin-docker-proxy-token-file", "", "Docker proxy token file")
	f.StringVar(&c.K8sNamespace, "plugin-k8s-namespace", "olp-plugins", "namespace for managed runner pods")
	f.StringVar(&c.RunnerImage, "plugin-runner-image", runnerImage(), "container image for managed runners")
	f.StringVar(&c.ControlInternalURL, "plugin-control-internal-url", "", "control URL reachable from managed containers")
	f.StringVar(&c.EgressProxyListenAddr, "plugin-egress-proxy-listen-addr", "0.0.0.0:8081", "internal plugin egress listener")
	f.StringVar(&c.EgressProxyURL, "plugin-egress-proxy-url", "", "egress proxy URL reachable from managed containers")
	f.DurationVar(&c.IdleTimeout, "plugin-idle-timeout", 15*time.Minute, "idle time before a runner sleeps")
	f.DurationVar(&c.WakeTimeout, "plugin-wake-timeout", 20*time.Second, "maximum wait for a runner to start")
	f.IntVar(&c.MaxContainers, "plugin-max-containers", 32, "maximum number of managed containers")
}
