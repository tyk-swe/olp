package settings

import "testing"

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

func TestHealthSettingValidation(t *testing.T) {
	t.Parallel()

	for _, valid := range []struct{ key, value string }{
		{SettingHealthFailureThreshold, "1"},
		{SettingHealthFailureThreshold, "5"},
		{SettingHealthFailureThreshold, "1000"},
		{SettingHealthFailureWindowSeconds, "1"},
		{SettingHealthFailureWindowSeconds, "3600"},
		{SettingHealthCircuitOpenSeconds, "120"},
		{SettingHealthRateLimitCooldownSeconds, "10"},
		{SettingHealthMaxCooldownSeconds, "60"},
		{SettingHealthCredentialCooldownSeconds, "300"},
	} {
		if err := ValidateHealthSetting(valid.key, valid.value); err != nil {
			t.Errorf("ValidateHealthSetting(%q, %q) failed: %v", valid.key, valid.value, err)
		}
		if !isHealthSetting(valid.key) {
			t.Errorf("isHealthSetting(%q) = false, want true", valid.key)
		}
	}

	for _, invalid := range []struct{ key, value string }{
		{SettingHealthFailureThreshold, "0"},
		{SettingHealthFailureThreshold, "-1"},
		{SettingHealthFailureThreshold, "1001"},
		{SettingHealthFailureThreshold, "abc"},
		{SettingHealthFailureWindowSeconds, "0"},
		{SettingHealthFailureWindowSeconds, "3601"},
		{SettingHealthCircuitOpenSeconds, "-10"},
		{SettingHealthRateLimitCooldownSeconds, "0"},
		{SettingHealthMaxCooldownSeconds, "7200"},
		{SettingHealthCredentialCooldownSeconds, "3601"},
	} {
		if err := ValidateHealthSetting(invalid.key, invalid.value); err == nil {
			t.Errorf("ValidateHealthSetting(%q, %q) unexpectedly succeeded", invalid.key, invalid.value)
		}
	}
}
