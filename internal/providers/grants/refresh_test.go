package grants

import (
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestFingerprintProfile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		profileID string
		want      egress.FingerprintProfile
	}{
		{"codex-subscription", egress.ProfileChromeHTTP1},
		{"claude-subscription", egress.ProfileClaudeCodeNodeTLS},
		{"antigravity-subscription", egress.ProfileAntigravityHTTP1},
		{"other-profile", egress.ProfileDefault},
		{"", egress.ProfileDefault},
	} {
		t.Run(tc.profileID, func(t *testing.T) {
			t.Parallel()
			if got := FingerprintProfile(tc.profileID); got != tc.want {
				t.Fatalf("FingerprintProfile(%q) = %q, want %q", tc.profileID, got, tc.want)
			}
		})
	}
}
