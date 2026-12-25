package settings

import (
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/access"
)

func TestTraceURLTemplateValidation(t *testing.T) {
	for _, v := range []string{"", "http://traces.example.test/view?filter={query}&id={trace_id}", "https://traces.example.test/view?trace={trace_id}", "https://traces.example.test/#/trace/{trace_id}", "https://traces.example.test:65535/{trace_id}"} {
		if !validTraceURLTemplate(v) {
			t.Errorf("refused template %q", v)
		}
	}
	for _, v := range []string{"ftp://traces.example.test/{trace_id}", "https://traces.example.test", "https:///{trace_id}", "https://user:secret@example.test/{trace_id}", "https://traces.example.test/{trace_id}/{request_id}", "https://traces.example.test:65536/{trace_id}"} {
		if validTraceURLTemplate(v) {
			t.Errorf("accepted template %q", v)
		}
	}
}

func TestHealthSettingValidationAndPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key   string
		valid []string
		bad   []string
	}{
		{"health.failure_threshold", []string{"1", "5", "1000"}, []string{"", "0", "-1", "1001", "5.5", "abc"}},
		{"health.failure_window_seconds", []string{"1", "30", "3600"}, []string{"", "0", "-5", "3601", "30s"}},
		{"health.circuit_open_seconds", []string{"1", "30", "3600"}, []string{"", "0", "3601"}},
		{"health.rate_limit_cooldown_seconds", []string{"1", "10", "3600"}, []string{"", "0", "3601"}},
		{"health.max_cooldown_seconds", []string{"1", "60", "3600"}, []string{"", "0", "3601"}},
		{"health.credential_cooldown_seconds", []string{"1", "60", "3600"}, []string{"", "0", "3601"}},
	} {
		if !isHealthSettingKey(tc.key) {
			t.Errorf("isHealthSettingKey(%q) = false", tc.key)
		}
		if got, want := settingPlan(tc.key), access.Change("settings", tc.key).Publish(); !reflect.DeepEqual(got, want) {
			t.Errorf("settingPlan(%q) = %+v, want %+v", tc.key, got, want)
		}
		for _, v := range tc.valid {
			if err := validateHealthSetting(tc.key, v); err != nil {
				t.Errorf("validateHealthSetting(%q, %q) rejected valid value: %v", tc.key, v, err)
			}
		}
		for _, v := range tc.bad {
			if err := validateHealthSetting(tc.key, v); err == nil {
				t.Errorf("validateHealthSetting(%q, %q) accepted invalid value", tc.key, v)
			}
		}
	}
}
