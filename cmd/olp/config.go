package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type Mode string

const (
	All     Mode = "all"
	Gateway Mode = "gateway"
	Control Mode = "control"
	Worker  Mode = "worker"
)

func (m Mode) Public() bool     { return m != Worker }
func (m Mode) Management() bool { return m == All || m == Control }
func (m Mode) Inference() bool  { return m == All || m == Gateway }

type PluginRuntimeConfig struct {
	Driver                string
	DockerProxyURL        string
	DockerProxyTokenFile  string
	K8sNamespace          string
	RunnerImage           string
	ControlInternalURL    string
	EgressProxyListenAddr string
	EgressProxyURL        string
	IdleTimeout           time.Duration
	WakeTimeout           time.Duration
	MaxContainers         int
}

type Config struct {
	PluginRuntime     PluginRuntimeConfig
	Mode              Mode
	Hostname          string
	Region            string
	LocalLoginEnabled bool
	MCPExecutableDir  string
	Database          DatabaseConfig
	Valkey            ValkeyConfig
	HTTP              HTTPConfig
	Admission         AdmissionConfig
	Media             MediaConfig
	Egress            EgressConfig
	Telemetry         TelemetryConfig
	Secrets           SecretsConfig
	Timeouts          TimeoutsConfig
}

type DatabaseConfig struct {
	URL            string
	ReadURL        string
	MaxConnections int
	RuntimeRole    string
}

type ValkeyConfig struct {
	URL         string
	CAFile      string
	CacheURL    string
	CacheCAFile string
}

type HTTPConfig struct {
	ListenAddr                    string
	ObservabilityListenAddr       string
	PublicOrigin                  string
	ConsoleDir                    string
	GatewayCORSAllowedOrigins     []string
	TrustedProxyCIDRs             []netip.Prefix
	ManagementAllowedCIDRs        []netip.Prefix
	MaxConnections                int
	ConnectionMaxAgeSeconds       int
	ConnectionDrainTimeoutSeconds int
	MaxJSONBodyBytes              int64
}

type AdmissionConfig struct {
	MaxInFlightInference  int
	MaxInFlightManagement int
	MaxInFlightShadow     int
	QueueDepth            int
	QueueTimeout          time.Duration
}

type MediaConfig struct {
	MaxInlineItems      int
	MaxInlineItemBytes  int64
	MaxInlineTotalBytes int64
	SpoolDir            string
	SpoolCapacityBytes  int64
	MaxBodyBytes        int64
}

func (c EgressConfig) policy() egress.Policy {
	return egress.Policy{Strict: c.Strict, AllowedNetworks: c.AllowCIDRs, PlainHTTPHosts: c.AllowHTTPHosts}
}

type EgressConfig struct {
	Strict              bool
	ConnectorConfigFile string
	AllowCIDRs          []netip.Prefix
	AllowHTTPHosts      []string
	MaxResponseBytes    int64
	MaxEventBytes       int64
}

type TelemetryConfig struct {
	LogLevel               slog.Level
	OTLPTracesEndpoint     string
	OTLPHeadersFile        string
	TraceSampleRatio       float64
	TraceKeepErrors        bool
	TraceKeepSlowerThan    time.Duration
	TracePropagateUpstream bool
	TraceAcceptInbound     bool
	MetricsTenantLabels    []string
	MetricsSeriesCap       int
}

type SecretsConfig struct {
	AuthHMACKey        string
	BootstrapToken     string
	MasterKey          string
	AuthHMACKeyFile    string
	BootstrapTokenFile string
	MasterKeyFile      string
}

type TimeoutsConfig struct {
	Request  time.Duration
	Startup  time.Duration
	Shutdown time.Duration
}

func Parse(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	return parseWithFlags(args, getenv, output, nil)
}

func parseWithFlags(args []string, getenv func(string) string, output io.Writer, extraFlags func(*flag.FlagSet)) (Config, error) {
	var c Config
	if len(args) == 0 {
		return c, errors.New(cliUsage)
	}
	c.Mode = Mode(args[0])
	switch c.Mode {
	case All, Gateway, Control, Worker:
	default:
		return c, fmt.Errorf("unknown process mode %q", args[0])
	}
	c.Hostname = getenv("HOSTNAME")
	f := flag.NewFlagSet("olp "+args[0], flag.ContinueOnError)
	f.SetOutput(output)
	v := c.registerFlags(f)
	var configurationFlags []*flag.Flag
	f.VisitAll(func(v *flag.Flag) { configurationFlags = append(configurationFlags, v) })
	if extraFlags != nil {
		extraFlags(f)
	}
	if err := f.Parse(args[1:]); err != nil {
		return c, err
	}
	if f.NArg() != 0 {
		return c, errors.New("unexpected positional arguments")
	}
	explicit := make(map[string]bool)
	f.Visit(func(v *flag.Flag) { explicit[v.Name] = true })
	if !explicit["plugin-k8s-namespace"] {
		c.PluginRuntime.K8sNamespace = cmp.Or(getenv("OLP_PLUGIN_KUBERNETES_NAMESPACE"), c.PluginRuntime.K8sNamespace)
	}
	var envErrs []error
	for _, v := range configurationFlags {
		if explicit[v.Name] {
			continue
		}
		name := "OLP_" + strings.ToUpper(strings.ReplaceAll(v.Name, "-", "_"))
		if value := getenv(name); value != "" {
			if err := f.Set(v.Name, value); err != nil {
				envErrs = append(envErrs, fmt.Errorf("invalid %s: %w", name, err))
			}
		}
	}
	if err := errors.Join(envErrs...); err != nil {
		return c, err
	}
	return v.resolve(c, getenv)
}

func applyDatabasePassword(rawURL, path, endpoint string) (string, error) {
	databaseURL, err := url.Parse(rawURL)
	if err != nil || (databaseURL.Scheme != "postgres" && databaseURL.Scheme != "postgresql") || databaseURL.Hostname() == "" {
		return rawURL, nil
	}
	options := databaseURL.Query()
	if _, supplied := databaseURL.User.Password(); supplied || options.Has("password") || options.Has("passfile") {
		return rawURL, nil
	}
	config, err := pgconn.ParseConfig(rawURL)
	if err != nil {
		return "", errors.New("invalid OLP_DATABASE_URL")
	}
	if config.Password != "" {
		return rawURL, nil
	}
	if endpoint != "" {
		target, err := pgconn.ParseConfig(endpoint)
		if err != nil {
			return "", errors.New("invalid OLP_DATABASE_PASSWORD_FILE_URL")
		}
		if !matchesDatabaseEndpoint(config, target) {
			return rawURL, nil
		}
	}
	data, err := secrets.ReadRawFile(path)
	if err != nil {
		return "", fmt.Errorf("OLP_DATABASE_PASSWORD_FILE: %w", err)
	}
	defer clear(data)
	password := strings.TrimRight(string(data), "\n")
	if password == "" {
		return "", errors.New("OLP_DATABASE_PASSWORD_FILE must contain a password")
	}
	databaseURL.User = url.UserPassword(config.User, password)
	return databaseURL.String(), nil
}

func matchesDatabaseEndpoint(config, target *pgconn.Config) bool {
	if config.User != target.User || cmp.Or(config.Database, config.User) != cmp.Or(target.Database, target.User) ||
		config.Host != target.Host || config.Port != target.Port {
		return false
	}
	return !slices.ContainsFunc(config.Fallbacks, func(fallback *pgconn.FallbackConfig) bool {
		return fallback.Host != target.Host || fallback.Port != target.Port
	})
}

func parseCIDRs(name, raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			if addr, err := netip.ParseAddr(item); err == nil {
				ip := addr.Unmap()
				prefixes = append(prefixes, netip.PrefixFrom(ip, ip.BitLen()))
				continue
			}
			prefix, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("%s must list CIDR prefixes", name)
			}
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				prefixes = append(prefixes, netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked())
			} else {
				prefixes = append(prefixes, prefix.Masked())
			}
		}
	}
	return prefixes, nil
}

func secretURL(value, path, name string) (string, error) {
	if path == "" {
		return value, nil
	}
	data, err := secrets.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func (c MediaConfig) spoolDirectory() string {
	return cmp.Or(c.SpoolDir, filepath.Join(os.TempDir(), "olp-media-spool"))
}

func (c Config) Validate() error {
	if err := c.PluginRuntime.Validate(); err != nil {
		return err
	}
	if err := c.Valkey.validateCache(); err != nil {
		return err
	}
	if err := validateRegion(c.Region); err != nil {
		return err
	}
	switch c.Mode {
	case All, Gateway, Control, Worker:
	default:
		return errors.New("invalid process mode")
	}
	if err := c.Database.Validate(); err != nil {
		return err
	}
	if err := c.Valkey.Validate(c.Mode); err != nil {
		return err
	}
	if err := c.HTTP.Validate(c.Mode); err != nil {
		return err
	}
	if err := c.Admission.Validate(); err != nil {
		return err
	}
	if err := c.HTTP.validateCORS(); err != nil {
		return err
	}
	if err := c.Media.validateInline(); err != nil {
		return err
	}
	if err := c.HTTP.validateJSONBody(); err != nil {
		return err
	}
	if err := c.Media.Validate(); err != nil {
		return err
	}
	if err := c.Egress.Validate(); err != nil {
		return err
	}
	if err := c.Telemetry.Validate(); err != nil {
		return err
	}
	if c.MCPExecutableDir != "" && !filepath.IsAbs(c.MCPExecutableDir) {
		return errors.New("OLP_MCP_EXECUTABLE_DIR must be an absolute path")
	}
	if err := c.Timeouts.Validate(); err != nil {
		return err
	}
	return c.Admission.validateQueueTimeout()
}

func (c ValkeyConfig) validateCache() error {
	if c.CacheCAFile != "" && c.CacheURL == "" {
		return errors.New("OLP_CACHE_VALKEY_TLS_CA_FILE requires OLP_CACHE_VALKEY_URL")
	}
	if c.CacheURL != "" {
		if _, err := coordination.Configuration(c.CacheURL, c.CacheCAFile, 0); err != nil {
			return errors.New("invalid OLP_CACHE_VALKEY_URL or cache TLS configuration")
		}
	}
	return nil
}

func validateRegion(region string) error {
	if region != "" {
		if len(region) > 100 {
			return errors.New("OLP_REGION must be a valid region name")
		}
		for i, char := range region {
			if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || i > 0 && (char == '.' || char == '_' || char == '-') {
				continue
			}
			return errors.New("OLP_REGION must be a valid region name")
		}
	}
	return nil
}

func (c DatabaseConfig) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || u == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" {
		return errors.New("OLP_DATABASE_URL must be a PostgreSQL URL")
	}
	if c.ReadURL != "" {
		u, err := url.Parse(c.ReadURL)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" {
			return errors.New("OLP_DATABASE_READ_URL must be a PostgreSQL URL")
		}
	}
	if c.MaxConnections < 1 || c.MaxConnections > 10000 {
		return errors.New("OLP_DATABASE_MAX_CONNECTIONS must be between 1 and 10000")
	}
	return nil
}

func (c ValkeyConfig) Validate(mode Mode) error {
	if mode == Worker && c.URL == "" {
		return errors.New("OLP_VALKEY_URL is required for worker")
	}
	if c.CAFile != "" && c.URL == "" {
		return errors.New("OLP_VALKEY_TLS_CA_FILE requires OLP_VALKEY_URL")
	}
	return nil
}

func listenerAddress(address string) (string, int, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || strings.ContainsAny(host, " /?#@\t\r\n") {
		return "", 0, errors.New("invalid listener address")
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", 0, err
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsUnspecified() {
			return "", int(number), nil
		}
		return ip.Unmap().String(), int(number), nil
	}
	return strings.ToLower(host), int(number), nil
}

func (c HTTPConfig) Validate(mode Mode) error {
	private, privatePort, err := listenerAddress(c.ObservabilityListenAddr)
	if err != nil {
		return errors.New("OLP_OBSERVABILITY_LISTEN_ADDR must be a host:port")
	}
	if mode.Public() {
		public, publicPort, err := listenerAddress(c.ListenAddr)
		if err != nil {
			return errors.New("OLP_LISTEN_ADDR must be a host:port")
		}
		if publicPort != 0 && publicPort == privatePort && (public == private || public == "" || private == "") {
			return errors.New("public and private listeners must not overlap")
		}
	}
	u, err := url.Parse(c.PublicOrigin)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("OLP_PUBLIC_ORIGIN must be an HTTP(S) origin")
	}
	if c.MaxConnections < 1 || c.MaxConnections > 100000 || c.ConnectionMaxAgeSeconds < 0 || c.ConnectionMaxAgeSeconds > 86400 || c.ConnectionDrainTimeoutSeconds < 1 || c.ConnectionDrainTimeoutSeconds > 600 {
		return errors.New("invalid HTTP connection capacity, maximum age, or drain timeout")
	}
	return nil
}

func (c AdmissionConfig) Validate() error {
	if c.MaxInFlightInference < 1 || c.MaxInFlightInference > 100000 {
		return errors.New("OLP_HTTP_MAX_IN_FLIGHT_INFERENCE_REQUESTS must be between 1 and 100000")
	}
	if c.MaxInFlightManagement < 1 || c.MaxInFlightManagement > 100000 {
		return errors.New("OLP_HTTP_MAX_IN_FLIGHT_MANAGEMENT_REQUESTS must be between 1 and 100000")
	}
	if c.QueueDepth < 0 || c.QueueDepth > 100000 {
		return errors.New("OLP_HTTP_ADMISSION_QUEUE_DEPTH must be between 0 and 100000")
	}
	if c.MaxInFlightShadow < 1 || c.MaxInFlightShadow > 100000 {
		return errors.New("OLP_HTTP_MAX_IN_FLIGHT_SHADOW_REQUESTS must be between 1 and 100000")
	}
	return nil
}

func (c AdmissionConfig) validateQueueTimeout() error {
	return validateTimeout("OLP_HTTP_ADMISSION_QUEUE_TIMEOUT", c.QueueTimeout, time.Minute)
}

func (c HTTPConfig) validateCORS() error {
	for _, origin := range c.GatewayCORSAllowedOrigins {
		if origin == "*" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.Contains(origin, "*") && (!strings.HasPrefix(u.Hostname(), "*.") || len(u.Hostname()) <= 2 || strings.Count(origin, "*") != 1) {
			return errors.New("OLP_GATEWAY_CORS_ALLOWED_ORIGINS must contain HTTP(S) origins, wildcard subdomains or *")
		}
	}
	return nil
}

func (c MediaConfig) validateInline() error {
	if c.MaxInlineItems < 1 || c.MaxInlineItems > 256 || c.MaxInlineItemBytes < 1024 || c.MaxInlineItemBytes > c.MaxInlineTotalBytes || c.MaxInlineTotalBytes > 128<<20 {
		return errors.New("invalid inline media limits: require 1–256 items and 1 KiB <= item <= total <= 128 MiB")
	}
	return nil
}

func (c HTTPConfig) validateJSONBody() error {
	if c.MaxJSONBodyBytes < 65536 || c.MaxJSONBodyBytes > 128<<20 {
		return errors.New("OLP_HTTP_MAX_JSON_BODY_BYTES must be between 64 KiB and 128 MiB")
	}
	return nil
}

func (c MediaConfig) Validate() error {
	if c.SpoolCapacityBytes < 16<<20 {
		return errors.New("OLP_MEDIA_SPOOL_CAPACITY_BYTES must be at least 16 MiB")
	}
	if c.MaxBodyBytes < 1<<20 || c.MaxBodyBytes > surface.MaxBodyBytes {
		return errors.New("OLP_HTTP_MAX_MEDIA_BODY_BYTES must be between 1 MiB and 1 GiB")
	}
	if c.MaxBodyBytes > c.SpoolCapacityBytes/2 {
		return errors.New("OLP_HTTP_MAX_MEDIA_BODY_BYTES must stay within half of the media spool capacity")
	}
	return nil
}

func (c EgressConfig) Validate() error {
	if c.MaxResponseBytes < 1<<20 || c.MaxResponseBytes > 256<<20 {
		return errors.New("OLP_PROVIDER_MAX_RESPONSE_BYTES must be between 1 MiB and 256 MiB")
	}
	if c.MaxEventBytes < 65536 || c.MaxEventBytes > c.MaxResponseBytes {
		return errors.New("OLP_PROVIDER_MAX_EVENT_BYTES must be between 64 KiB and the response cap")
	}
	return nil
}

func (c TelemetryConfig) Validate() error {
	if c.TraceKeepSlowerThan < 0 {
		return errors.New("OLP_TRACE_KEEP_SLOWER_THAN cannot be negative")
	}
	if math.IsNaN(c.TraceSampleRatio) || c.TraceSampleRatio < 0 || c.TraceSampleRatio > 1 {
		return errors.New("OLP_TRACE_SAMPLE_RATIO must be between 0.0 and 1.0")
	}
	if c.MetricsSeriesCap < 64 || c.MetricsSeriesCap > 1000000 {
		return errors.New("OLP_METRICS_SERIES_CAP must be between 64 and 1000000")
	}
	return nil
}

func (c TimeoutsConfig) Validate() error {
	for _, setting := range []struct {
		name       string
		value, max time.Duration
	}{
		{"OLP_DEPENDENCY_REQUEST_TIMEOUT", c.Request, 10 * time.Minute},
		{"OLP_STARTUP_TIMEOUT", c.Startup, 10 * time.Minute},
		{"OLP_SHUTDOWN_TIMEOUT", c.Shutdown, 10 * time.Minute},
	} {
		if err := validateTimeout(setting.name, setting.value, setting.max); err != nil {
			return err
		}
	}
	return nil
}

func validateTimeout(name string, value, max time.Duration) error {
	if value < time.Millisecond || value > max {
		return fmt.Errorf("%s must be between 1ms and %s", name, max)
	}
	return nil
}

func (c PluginRuntimeConfig) Validate() error {
	switch c.Driver {
	case "", "none":
		return nil
	case "docker":
		if c.DockerProxyURL == "" || c.DockerProxyTokenFile == "" {
			return errors.New("Docker requires OLP_PLUGIN_DOCKER_PROXY_URL and OLP_PLUGIN_DOCKER_PROXY_TOKEN_FILE")
		}
	case "kubernetes":
	default:
		return errors.New("OLP_PLUGIN_RUNTIME_DRIVER must be none, docker or kubernetes")
	}
	if c.IdleTimeout < 0 || c.WakeTimeout <= 0 || c.MaxContainers <= 0 {
		return errors.New("invalid plugin runtime timeouts or container limit")
	}
	if _, _, err := listenerAddress(c.EgressProxyListenAddr); err != nil {
		return errors.New("OLP_PLUGIN_EGRESS_PROXY_LISTEN_ADDR must be a host:port")
	}
	for _, raw := range []string{c.ControlInternalURL, c.EgressProxyURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || u.Scheme != "http" && u.Scheme != "https" {
			return errors.New("OLP_PLUGIN_CONTROL_INTERNAL_URL and OLP_PLUGIN_EGRESS_PROXY_URL must be HTTP(S) URLs")
		}
	}
	return nil
}
