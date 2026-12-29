package main

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type helmSchemaNode struct {
	Type        string                    `json:"type"`
	Minimum     *float64                  `json:"minimum"`
	Maximum     *float64                  `json:"maximum"`
	MinLength   *int                      `json:"minLength"`
	Pattern     string                    `json:"pattern"`
	Ref         string                    `json:"$ref"`
	Properties  map[string]helmSchemaNode `json:"properties"`
	Definitions map[string]helmSchemaNode `json:"definitions"`
}

func loadHelmSchema(t *testing.T) (helmSchemaNode, []byte) {
	t.Helper()
	path := filepath.Join("..", "..", "deploy", "helm", "values.schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var root helmSchemaNode
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return root, raw
}

func (r helmSchemaNode) lookup(t *testing.T, path string) helmSchemaNode {
	t.Helper()
	cur := r
	for part := range strings.SplitSeq(path, ".") {
		if cur.Ref != "" {
			defName, ok := strings.CutPrefix(cur.Ref, "#/definitions/")
			if !ok {
				t.Fatalf("unsupported $ref %q while resolving %s", cur.Ref, path)
			}
			def, exists := r.Definitions[defName]
			if !exists {
				t.Fatalf("missing definition %q while resolving %s", defName, path)
			}
			cur = def
		}
		next, ok := cur.Properties[part]
		if !ok {
			t.Fatalf("schema property %q not found in path %q", part, path)
		}
		cur = next
	}
	return cur
}

func validBaseConfig(t *testing.T) Config {
	t.Helper()
	env := map[string]string{
		"OLP_DATABASE_URL":                    "postgres://localhost/test",
		"OLP_VALKEY_URL":                      "valkey://localhost:6379/0",
		"OLP_PLUGIN_RUNTIME_DRIVER":           "kubernetes",
		"OLP_PLUGIN_CONTROL_INTERNAL_URL":     "http://control:8080",
		"OLP_PLUGIN_EGRESS_PROXY_URL":         "http://control:8081",
		"OLP_PLUGIN_EGRESS_PROXY_LISTEN_ADDR": "0.0.0.0:8081",
	}
	cfg, err := Parse([]string{"all"}, func(name string) string { return env[name] }, io.Discard)
	if err != nil {
		t.Fatalf("validBaseConfig Parse: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validBaseConfig Validate: %v", err)
	}
	return cfg
}

func TestHelmSchemaCompiles(t *testing.T) {
	t.Parallel()
	_, raw := loadHelmSchema(t)
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal schema doc: %v", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("values.schema.json", doc); err != nil {
		t.Fatalf("add schema resource: %v", err)
	}
	if _, err := compiler.Compile("values.schema.json"); err != nil {
		t.Fatalf("compile values.schema.json: %v", err)
	}
}

func TestHelmSchemaNumericBoundsMatchConfigValidation(t *testing.T) {
	t.Parallel()
	root, _ := loadHelmSchema(t)

	type intBoundCase struct {
		schemaPath        string
		serverHasMax      bool
		unboundedMaxProbe int64
		prepareMin        func(*Config)
		prepareMax        func(*Config)
		set               func(*Config, int64)
	}

	intCases := []intBoundCase{
		{
			schemaPath:   "config.databaseMaxConnections",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Database.MaxConnections = int(v) },
		},
		{
			schemaPath:   "config.httpConnectionMaxAgeSeconds",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.HTTP.ConnectionMaxAgeSeconds = int(v) },
		},
		{
			schemaPath:   "config.httpConnectionDrainTimeoutSeconds",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.HTTP.ConnectionDrainTimeoutSeconds = int(v) },
		},
		{
			schemaPath:   "config.httpMaxJsonBodyBytes",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.HTTP.MaxJSONBodyBytes = v },
		},
		{
			schemaPath:   "config.httpMaxMediaBodyBytes",
			serverHasMax: true,
			prepareMax:   func(c *Config) { c.Media.SpoolCapacityBytes = 2 << 30 },
			set:          func(c *Config, v int64) { c.Media.MaxBodyBytes = v },
		},
		{
			schemaPath:   "config.httpMaxInlineMediaItems",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Media.MaxInlineItems = int(v) },
		},
		{
			schemaPath:   "config.httpMaxInlineMediaItemBytes",
			serverHasMax: true,
			prepareMax:   func(c *Config) { c.Media.MaxInlineTotalBytes = 128 << 20 },
			set:          func(c *Config, v int64) { c.Media.MaxInlineItemBytes = v },
		},
		{
			schemaPath:   "config.httpMaxInlineMediaTotalBytes",
			serverHasMax: true,
			prepareMin:   func(c *Config) { c.Media.MaxInlineItemBytes = 1024 },
			set:          func(c *Config, v int64) { c.Media.MaxInlineTotalBytes = v },
		},
		{
			schemaPath:   "config.providerMaxResponseBytes",
			serverHasMax: true,
			prepareMin:   func(c *Config) { c.Egress.MaxEventBytes = 65536 },
			set:          func(c *Config, v int64) { c.Egress.MaxResponseBytes = v },
		},
		{
			schemaPath:   "config.providerMaxEventBytes",
			serverHasMax: true,
			prepareMax:   func(c *Config) { c.Egress.MaxResponseBytes = 256 << 20 },
			set:          func(c *Config, v int64) { c.Egress.MaxEventBytes = v },
		},
		{
			schemaPath:   "mediaSpool.capacityBytes",
			serverHasMax: false,
			prepareMin:   func(c *Config) { c.Media.MaxBodyBytes = 1 << 20 },
			set:          func(c *Config, v int64) { c.Media.SpoolCapacityBytes = v },
		},
		{
			schemaPath:   "metrics.seriesCap",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Telemetry.MetricsSeriesCap = int(v) },
		},
		{
			schemaPath:        "pluginRuntime.maxContainers",
			serverHasMax:      false,
			unboundedMaxProbe: 1_000_000,
			set:               func(c *Config, v int64) { c.PluginRuntime.MaxContainers = int(v) },
		},
		{
			schemaPath:   "gateway.httpMaxConnections",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.HTTP.MaxConnections = int(v) },
		},
		{
			schemaPath:   "gateway.httpMaxInFlightInferenceRequests",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Admission.MaxInFlightInference = int(v) },
		},
		{
			schemaPath:   "gateway.httpMaxInFlightManagementRequests",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Admission.MaxInFlightManagement = int(v) },
		},
		{
			schemaPath:   "gateway.httpAdmissionQueueDepth",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Admission.QueueDepth = int(v) },
		},
		{
			schemaPath:   "gateway.httpMaxInFlightShadowRequests",
			serverHasMax: true,
			set:          func(c *Config, v int64) { c.Admission.MaxInFlightShadow = int(v) },
		},
	}

	for _, tc := range intCases {
		t.Run(tc.schemaPath, func(t *testing.T) {
			prop := root.lookup(t, tc.schemaPath)
			if prop.Minimum == nil {
				t.Fatalf("%s: schema missing minimum", tc.schemaPath)
			}
			minVal := int64(*prop.Minimum)

			// Minimum must be accepted by Config.Validate().
			cfg := validBaseConfig(t)
			if tc.prepareMin != nil {
				tc.prepareMin(&cfg)
			}
			tc.set(&cfg, minVal)
			if err := cfg.Validate(); err != nil {
				t.Errorf("%s: schema minimum %d rejected by Config.Validate(): %v", tc.schemaPath, minVal, err)
			}

			// Minimum - 1 must be rejected by Config.Validate().
			cfg = validBaseConfig(t)
			if tc.prepareMin != nil {
				tc.prepareMin(&cfg)
			}
			tc.set(&cfg, minVal-1)
			if err := cfg.Validate(); err == nil {
				t.Errorf("%s: value below schema minimum (%d) was accepted by Config.Validate()", tc.schemaPath, minVal-1)
			}

			if tc.serverHasMax {
				if prop.Maximum == nil {
					t.Fatalf("%s: schema missing maximum (server enforces an upper bound)", tc.schemaPath)
				}
				maxVal := int64(*prop.Maximum)

				// Maximum must be accepted by Config.Validate().
				cfg = validBaseConfig(t)
				if tc.prepareMax != nil {
					tc.prepareMax(&cfg)
				}
				tc.set(&cfg, maxVal)
				if err := cfg.Validate(); err != nil {
					t.Errorf("%s: schema maximum %d rejected by Config.Validate(): %v", tc.schemaPath, maxVal, err)
				}

				// Maximum + 1 must be rejected by Config.Validate().
				cfg = validBaseConfig(t)
				if tc.prepareMax != nil {
					tc.prepareMax(&cfg)
				}
				tc.set(&cfg, maxVal+1)
				if err := cfg.Validate(); err == nil {
					t.Errorf("%s: value above schema maximum (%d) was accepted by Config.Validate()", tc.schemaPath, maxVal+1)
				}
			} else {
				probe := tc.unboundedMaxProbe
				if prop.Maximum != nil {
					probe = int64(*prop.Maximum)
				}
				cfg = validBaseConfig(t)
				if tc.prepareMax != nil {
					tc.prepareMax(&cfg)
				}
				tc.set(&cfg, probe)
				if err := cfg.Validate(); err != nil {
					t.Errorf("%s: unbounded probe %d rejected by Config.Validate(): %v", tc.schemaPath, probe, err)
				}
				if tc.unboundedMaxProbe != 0 && prop.Maximum != nil {
					t.Errorf("%s: schema defines maximum %v, but server has no upper bound", tc.schemaPath, *prop.Maximum)
				}
			}
		})
	}

	// Verify control shares the same serverComponent definition as gateway.
	if root.Properties["gateway"].Ref != root.Properties["control"].Ref {
		t.Errorf("gateway ($ref=%q) and control ($ref=%q) should share the same schema definition",
			root.Properties["gateway"].Ref, root.Properties["control"].Ref)
	}

	// Verify floating-point bound: tracing.sampleRatio.
	t.Run("tracing.sampleRatio", func(t *testing.T) {
		prop := root.lookup(t, "tracing.sampleRatio")
		if prop.Minimum == nil || prop.Maximum == nil {
			t.Fatalf("tracing.sampleRatio: schema missing minimum or maximum")
		}
		minVal, maxVal := *prop.Minimum, *prop.Maximum
		step := math.SmallestNonzeroFloat64
		if minVal == 0 {
			step = 1e-9
		}

		for _, tc := range []struct {
			name    string
			val     float64
			wantErr bool
		}{
			{"at_min", minVal, false},
			{"below_min", minVal - step, true},
			{"at_max", maxVal, false},
			{"above_max", maxVal + step, true},
		} {
			cfg := validBaseConfig(t)
			cfg.Telemetry.TraceSampleRatio = tc.val
			err := cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("tracing.sampleRatio %s (%v): Validate() err = %v, wantErr = %v", tc.name, tc.val, err, tc.wantErr)
			}
		}
	})
}

func TestHelmSchemaDurationBoundsMatchConfigValidation(t *testing.T) {
	t.Parallel()
	root, _ := loadHelmSchema(t)

	t.Run("pluginRuntime.idleTimeout", func(t *testing.T) {
		prop := root.lookup(t, "pluginRuntime.idleTimeout")
		re := regexp.MustCompile(prop.Pattern)
		for _, raw := range []string{"0", "0s", "0ms", "1ms", "15m", "1h", "-1ms", "-1s"} {
			d, err := time.ParseDuration(raw)
			if err != nil {
				t.Fatalf("parse %q: %v", raw, err)
			}
			cfg := validBaseConfig(t)
			cfg.PluginRuntime.IdleTimeout = d
			serverOK := cfg.Validate() == nil
			schemaOK := re.MatchString(raw)
			if schemaOK != serverOK {
				t.Errorf("pluginRuntime.idleTimeout=%q: schema pattern %q match=%v, server Validate() ok=%v",
					raw, prop.Pattern, schemaOK, serverOK)
			}
		}
	})

	t.Run("pluginRuntime.wakeTimeout", func(t *testing.T) {
		prop := root.lookup(t, "pluginRuntime.wakeTimeout")
		re := regexp.MustCompile(prop.Pattern)
		for _, raw := range []string{"0", "0s", "0ms", "-1ms", "-1s", "1ms", "20s", "15m", "1h"} {
			d, err := time.ParseDuration(raw)
			if err != nil {
				t.Fatalf("parse %q: %v", raw, err)
			}
			cfg := validBaseConfig(t)
			cfg.PluginRuntime.WakeTimeout = d
			serverOK := cfg.Validate() == nil
			schemaOK := re.MatchString(raw)
			if schemaOK != serverOK {
				t.Errorf("pluginRuntime.wakeTimeout=%q: schema pattern %q match=%v, server Validate() ok=%v",
					raw, prop.Pattern, schemaOK, serverOK)
			}
		}
	})

	t.Run("config.shutdownTimeout", func(t *testing.T) {
		prop := root.lookup(t, "config.shutdownTimeout")
		re := regexp.MustCompile(prop.Pattern)

		// Schema pattern must accept ms, s, and m positive durations within 1ms..10m
		// and reject zero, negative, and unsupported units.
		for _, raw := range []string{"1ms", "500ms", "1s", "30s", "600s", "10m"} {
			if !re.MatchString(raw) {
				t.Errorf("config.shutdownTimeout=%q rejected by schema pattern %q", raw, prop.Pattern)
			}
		}
		for _, raw := range []string{"0", "0ms", "0s", "-1ms", "1h"} {
			if re.MatchString(raw) {
				t.Errorf("config.shutdownTimeout=%q unexpectedly accepted by schema pattern %q", raw, prop.Pattern)
			}
		}

		// Server validation must enforce exact 1ms..10m range.
		for _, tc := range []struct {
			d       time.Duration
			wantErr bool
		}{
			{0, true},
			{time.Millisecond - time.Nanosecond, true},
			{time.Millisecond, false},
			{10 * time.Minute, false},
			{10*time.Minute + time.Millisecond, true},
		} {
			cfg := validBaseConfig(t)
			cfg.Timeouts.Shutdown = tc.d
			err := cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("config.shutdownTimeout=%v: Validate() err = %v, wantErr = %v", tc.d, err, tc.wantErr)
			}
		}
	})

	t.Run("gateway.httpAdmissionQueueTimeout", func(t *testing.T) {
		prop := root.lookup(t, "gateway.httpAdmissionQueueTimeout")
		re := regexp.MustCompile(prop.Pattern)
		for _, raw := range []string{"1ms", "9999ms", "10000ms", "59999ms", "60000ms", "02s", "59s", "60s", "1m"} {
			if !re.MatchString(raw) {
				t.Errorf("gateway.httpAdmissionQueueTimeout=%q rejected by schema pattern %q", raw, prop.Pattern)
			}
		}
		for _, raw := range []string{"-1ms", "0ms", "0s", "0m", "60001ms", "61s", "2m", "1h"} {
			if re.MatchString(raw) {
				t.Errorf("gateway.httpAdmissionQueueTimeout=%q unexpectedly accepted by schema pattern %q", raw, prop.Pattern)
			}
		}
		for _, tc := range []struct {
			d       time.Duration
			wantErr bool
		}{
			{0, true},
			{time.Millisecond - time.Nanosecond, true},
			{time.Millisecond, false},
			{time.Minute, false},
			{time.Minute + time.Millisecond, true},
		} {
			cfg := validBaseConfig(t)
			cfg.Admission.QueueTimeout = tc.d
			err := cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("gateway.httpAdmissionQueueTimeout=%v: Validate() err = %v, wantErr = %v", tc.d, err, tc.wantErr)
			}
		}
	})

	t.Run("tracing.keepSlowerThan", func(t *testing.T) {
		prop := root.lookup(t, "tracing.keepSlowerThan")
		if prop.Type != "string" || prop.MinLength == nil || *prop.MinLength != 1 {
			t.Errorf("tracing.keepSlowerThan: unexpected schema %+v", prop)
		}
		for _, tc := range []struct {
			d       time.Duration
			wantErr bool
		}{
			{-time.Nanosecond, true},
			{0, false},
			{100 * time.Millisecond, false},
		} {
			cfg := validBaseConfig(t)
			cfg.Telemetry.TraceKeepSlowerThan = tc.d
			err := cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("tracing.keepSlowerThan=%v: Validate() err = %v, wantErr = %v", tc.d, err, tc.wantErr)
			}
		}
	})
}
