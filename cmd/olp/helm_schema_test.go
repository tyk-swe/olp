package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type helmSchemaNode struct {
	Type        string                    `json:"type"`
	Minimum     *float64                  `json:"minimum"`
	Maximum     *float64                  `json:"maximum"`
	Pattern     string                    `json:"pattern"`
	Properties  map[string]helmSchemaNode `json:"properties"`
	Definitions map[string]helmSchemaNode `json:"definitions"`
}

func loadHelmSchema(t *testing.T) helmSchemaNode {
	t.Helper()
	path := filepath.Join("..", "..", "deploy", "helm", "values.schema.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var root helmSchemaNode
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return root
}

func lookupHelmSchemaProperty(t *testing.T, root helmSchemaNode, path string) helmSchemaNode {
	t.Helper()
	parts := strings.Split(path, ".")
	node := root
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		if i == 0 && part == "definitions" {
			i++
			if i >= len(parts) {
				t.Fatalf("incomplete definitions path %q", path)
			}
			def, ok := node.Definitions[parts[i]]
			if !ok {
				t.Fatalf("schema definition %q not found in %q", parts[i], path)
			}
			node = def
			continue
		}
		prop, ok := node.Properties[part]
		if !ok {
			t.Fatalf("schema property %q not found in %q", part, path)
		}
		node = prop
	}
	return node
}

func validHelmBaselineConfig() Config {
	return Config{
		Mode: All,
		PluginRuntime: PluginRuntimeConfig{
			Driver:                "kubernetes",
			K8sNamespace:          "olp-plugins",
			RunnerImage:           "ghcr.io/tyk-swe/olp-runner:latest",
			ControlInternalURL:    "http://control:8080",
			EgressProxyListenAddr: "0.0.0.0:8081",
			EgressProxyURL:        "http://control:8081",
			IdleTimeout:           15 * time.Minute,
			WakeTimeout:           20 * time.Second,
			MaxContainers:         32,
		},
		Database: DatabaseConfig{
			URL:            "postgres://localhost/olp",
			MaxConnections: 20,
		},
		Valkey: ValkeyConfig{
			URL: "valkey://localhost:6379/0",
		},
		HTTP: HTTPConfig{
			ListenAddr:                    "0.0.0.0:8080",
			ObservabilityListenAddr:       "0.0.0.0:9090",
			PublicOrigin:                  "https://olp.example.com",
			MaxConnections:                1024,
			ConnectionMaxAgeSeconds:       300,
			ConnectionDrainTimeoutSeconds: 30,
			MaxJSONBodyBytes:              2 << 20,
		},
		Admission: AdmissionConfig{
			MaxInFlightInference:  256,
			MaxInFlightManagement: 32,
			MaxInFlightShadow:     16,
			QueueDepth:            0,
			QueueTimeout:          2 * time.Second,
		},
		Media: MediaConfig{
			MaxInlineItems:      4,
			MaxInlineItemBytes:  1 << 20,
			MaxInlineTotalBytes: 2 << 20,
			SpoolDir:            "/var/lib/olp/media",
			SpoolCapacityBytes:  1 << 30,
			MaxBodyBytes:        64 << 20,
		},
		Egress: EgressConfig{
			MaxResponseBytes: 16 << 20,
			MaxEventBytes:    1 << 20,
		},
		Telemetry: TelemetryConfig{
			TraceSampleRatio:    1.0,
			TraceKeepSlowerThan: 0,
			MetricsSeriesCap:    20000,
		},
		Timeouts: TimeoutsConfig{
			Request:  2 * time.Second,
			Startup:  10 * time.Second,
			Shutdown: 30 * time.Second,
		},
	}
}

func TestHelmSchemaNumericBoundsMatchConfigValidation(t *testing.T) {
	t.Parallel()
	schema := loadHelmSchema(t)

	if err := validHelmBaselineConfig().Validate(); err != nil {
		t.Fatalf("baseline config must be valid: %v", err)
	}

	type numericBoundCase struct {
		schemaPath          string
		step                float64
		allowUnboundedGoMax bool
		prepare             func(*Config)
		apply               func(*Config, float64)
	}

	cases := []numericBoundCase{
		{
			schemaPath: "pluginRuntime.maxContainers",
			step:       1,
			apply:      func(c *Config, v float64) { c.PluginRuntime.MaxContainers = int(v) },
		},
		{
			schemaPath: "tracing.sampleRatio",
			step:       0.001,
			apply:      func(c *Config, v float64) { c.Telemetry.TraceSampleRatio = v },
		},
		{
			schemaPath: "config.databaseMaxConnections",
			step:       1,
			apply:      func(c *Config, v float64) { c.Database.MaxConnections = int(v) },
		},
		{
			schemaPath: "config.httpConnectionMaxAgeSeconds",
			step:       1,
			apply:      func(c *Config, v float64) { c.HTTP.ConnectionMaxAgeSeconds = int(v) },
		},
		{
			schemaPath: "config.httpConnectionDrainTimeoutSeconds",
			step:       1,
			apply:      func(c *Config, v float64) { c.HTTP.ConnectionDrainTimeoutSeconds = int(v) },
		},
		{
			schemaPath: "config.httpMaxJsonBodyBytes",
			step:       1,
			apply:      func(c *Config, v float64) { c.HTTP.MaxJSONBodyBytes = int64(v) },
		},
		{
			schemaPath: "config.httpMaxMediaBodyBytes",
			step:       1,
			prepare:    func(c *Config) { c.Media.SpoolCapacityBytes = 4 << 30 },
			apply:      func(c *Config, v float64) { c.Media.MaxBodyBytes = int64(v) },
		},
		{
			schemaPath: "config.httpMaxInlineMediaItems",
			step:       1,
			apply:      func(c *Config, v float64) { c.Media.MaxInlineItems = int(v) },
		},
		{
			schemaPath: "config.httpMaxInlineMediaItemBytes",
			step:       1,
			prepare:    func(c *Config) { c.Media.MaxInlineTotalBytes = 128 << 20 },
			apply:      func(c *Config, v float64) { c.Media.MaxInlineItemBytes = int64(v) },
		},
		{
			schemaPath: "config.httpMaxInlineMediaTotalBytes",
			step:       1,
			prepare:    func(c *Config) { c.Media.MaxInlineItemBytes = 1024 },
			apply:      func(c *Config, v float64) { c.Media.MaxInlineTotalBytes = int64(v) },
		},
		{
			schemaPath: "config.providerMaxResponseBytes",
			step:       1,
			prepare:    func(c *Config) { c.Egress.MaxEventBytes = 65536 },
			apply:      func(c *Config, v float64) { c.Egress.MaxResponseBytes = int64(v) },
		},
		{
			schemaPath: "config.providerMaxEventBytes",
			step:       1,
			prepare:    func(c *Config) { c.Egress.MaxResponseBytes = 256 << 20 },
			apply:      func(c *Config, v float64) { c.Egress.MaxEventBytes = int64(v) },
		},
		{
			schemaPath:          "mediaSpool.capacityBytes",
			step:                1,
			allowUnboundedGoMax: true,
			prepare:             func(c *Config) { c.Media.MaxBodyBytes = 1 << 20 },
			apply:               func(c *Config, v float64) { c.Media.SpoolCapacityBytes = int64(v) },
		},
		{
			schemaPath: "metrics.seriesCap",
			step:       1,
			apply:      func(c *Config, v float64) { c.Telemetry.MetricsSeriesCap = int(v) },
		},
		{
			schemaPath: "definitions.serverComponent.httpMaxConnections",
			step:       1,
			apply:      func(c *Config, v float64) { c.HTTP.MaxConnections = int(v) },
		},
		{
			schemaPath: "definitions.serverComponent.httpMaxInFlightInferenceRequests",
			step:       1,
			apply:      func(c *Config, v float64) { c.Admission.MaxInFlightInference = int(v) },
		},
		{
			schemaPath: "definitions.serverComponent.httpMaxInFlightManagementRequests",
			step:       1,
			apply:      func(c *Config, v float64) { c.Admission.MaxInFlightManagement = int(v) },
		},
		{
			schemaPath: "definitions.serverComponent.httpAdmissionQueueDepth",
			step:       1,
			apply:      func(c *Config, v float64) { c.Admission.QueueDepth = int(v) },
		},
		{
			schemaPath: "definitions.serverComponent.httpMaxInFlightShadowRequests",
			step:       1,
			apply:      func(c *Config, v float64) { c.Admission.MaxInFlightShadow = int(v) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.schemaPath, func(t *testing.T) {
			t.Parallel()
			prop := lookupHelmSchemaProperty(t, schema, tc.schemaPath)

			validate := func(v float64) error {
				cfg := validHelmBaselineConfig()
				if tc.prepare != nil {
					tc.prepare(&cfg)
				}
				tc.apply(&cfg, v)
				return cfg.Validate()
			}

			if prop.Minimum != nil {
				minVal := *prop.Minimum
				if err := validate(minVal); err != nil {
					t.Errorf("schema minimum %v rejected by Config.Validate(): %v", minVal, err)
				}
				belowMin := minVal - tc.step
				if err := validate(belowMin); err == nil {
					t.Errorf("value below schema minimum (%v) accepted by Config.Validate(); schema minimum %v is tighter than server", belowMin, minVal)
				}
			} else {
				if err := validate(-1); err != nil {
					t.Errorf("schema omits minimum, but Config.Validate() rejected -1: %v", err)
				}
			}

			if prop.Maximum != nil {
				maxVal := *prop.Maximum
				if err := validate(maxVal); err != nil {
					t.Errorf("schema maximum %v rejected by Config.Validate(): %v", maxVal, err)
				}
				if !tc.allowUnboundedGoMax {
					aboveMax := maxVal + tc.step
					if err := validate(aboveMax); err == nil {
						t.Errorf("value above schema maximum (%v) accepted by Config.Validate(); schema maximum %v is tighter than server", aboveMax, maxVal)
					}
				}
			} else {
				// If the schema omits a maximum, server validation must also be unbounded above.
				if err := validate(math.MaxInt32); err != nil {
					t.Errorf("schema omits maximum, but Config.Validate() rejected %d: %v", math.MaxInt32, err)
				}
			}
		})
	}
}

func TestHelmSchemaDurationBoundsMatchConfigValidation(t *testing.T) {
	t.Parallel()
	schema := loadHelmSchema(t)

	type durationCase struct {
		schemaPath    string
		valid         []string
		invalidSchema []string
		minDuration   time.Duration
		hasMin        bool
		maxDuration   time.Duration
		hasMax        bool
		apply         func(*Config, time.Duration)
	}

	cases := []durationCase{
		{
			schemaPath:    "pluginRuntime.idleTimeout",
			valid:         []string{"0", "0s", "0ms", "1ms", "15m", "1h"},
			invalidSchema: []string{"", "-1ms", "-1s", "10", "1d"},
			minDuration:   0,
			hasMin:        true,
			apply:         func(c *Config, d time.Duration) { c.PluginRuntime.IdleTimeout = d },
		},
		{
			schemaPath:    "pluginRuntime.wakeTimeout",
			valid:         []string{"1ms", "20s", "1m", "1h"},
			invalidSchema: []string{"", "0", "0s", "0ms", "-1s"},
			minDuration:   time.Nanosecond,
			hasMin:        true,
			apply:         func(c *Config, d time.Duration) { c.PluginRuntime.WakeTimeout = d },
		},
		{
			schemaPath:    "config.shutdownTimeout",
			valid:         []string{"1ms", "500ms", "1500ms", "1s", "30s", "10m"},
			invalidSchema: []string{"", "0", "0ms", "0s", "-1s", "1h"},
			minDuration:   time.Millisecond,
			hasMin:        true,
			maxDuration:   10 * time.Minute,
			hasMax:        true,
			apply:         func(c *Config, d time.Duration) { c.Timeouts.Shutdown = d },
		},
		{
			schemaPath:    "definitions.serverComponent.httpAdmissionQueueTimeout",
			valid:         []string{"1ms", "2s", "1m"},
			invalidSchema: []string{"", "-1s", "1h"},
			minDuration:   time.Millisecond,
			hasMin:        true,
			maxDuration:   time.Minute,
			hasMax:        true,
			apply:         func(c *Config, d time.Duration) { c.Admission.QueueTimeout = d },
		},
		{
			schemaPath:  "tracing.keepSlowerThan",
			valid:       []string{"0", "0s", "1ms", "5s"},
			minDuration: 0,
			hasMin:      true,
			apply:       func(c *Config, d time.Duration) { c.Telemetry.TraceKeepSlowerThan = d },
		},
	}

	for _, tc := range cases {
		t.Run(tc.schemaPath, func(t *testing.T) {
			t.Parallel()
			prop := lookupHelmSchemaProperty(t, schema, tc.schemaPath)

			var re *regexp.Regexp
			if prop.Pattern != "" {
				var err error
				re, err = regexp.Compile(prop.Pattern)
				if err != nil {
					t.Fatalf("compile schema pattern %q: %v", prop.Pattern, err)
				}
			}

			validate := func(d time.Duration) error {
				cfg := validHelmBaselineConfig()
				tc.apply(&cfg, d)
				return cfg.Validate()
			}

			for _, raw := range tc.valid {
				if re != nil && !re.MatchString(raw) {
					t.Errorf("valid duration %q rejected by schema pattern %q", raw, prop.Pattern)
				}
				d, err := time.ParseDuration(raw)
				if err != nil {
					t.Fatalf("time.ParseDuration(%q): %v", raw, err)
				}
				if err := validate(d); err != nil {
					t.Errorf("valid duration %q (%s) rejected by Config.Validate(): %v", raw, d, err)
				}
			}

			for _, raw := range tc.invalidSchema {
				if re != nil && re.MatchString(raw) {
					t.Errorf("invalid duration %q accepted by schema pattern %q", raw, prop.Pattern)
				}
			}

			if tc.hasMin {
				if err := validate(tc.minDuration); err != nil {
					t.Errorf("minimum duration %s rejected by Config.Validate(): %v", tc.minDuration, err)
				}
				if err := validate(tc.minDuration - time.Nanosecond); err == nil {
					t.Errorf("duration below minimum (%s) accepted by Config.Validate()", tc.minDuration-time.Nanosecond)
				}
			}

			if tc.hasMax {
				if err := validate(tc.maxDuration); err != nil {
					t.Errorf("maximum duration %s rejected by Config.Validate(): %v", tc.maxDuration, err)
				}
				if err := validate(tc.maxDuration + time.Millisecond); err == nil {
					t.Errorf("duration above maximum (%s) accepted by Config.Validate()", tc.maxDuration+time.Millisecond)
				}
			}
		})
	}
}
