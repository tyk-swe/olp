package protocol

import "testing"

func TestSensitiveMatchesEnvPrefixCaseInsensitively(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".env.local", ".ENV.local", ".Env.Production"} {
		if !Sensitive(name) {
			t.Errorf("Sensitive(%q) = false, want true", name)
		}
	}
}
