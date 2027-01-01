package sessions

import (
	"strings"
	"testing"
)

func TestDueAllowanceReadsQueryFiltersHealthCooldownAndGrantState(t *testing.T) {
	t.Parallel()

	required := []string{
		"JOIN olp.provider_credentials c ON c.id=a.credential_id AND c.provider_id=a.provider_id",
		"JOIN olp.provider_grants g ON g.credential_id=c.id",
		"c.revoked_at IS NULL",
		LiveGrantCondition,
		"a.health IN ('unavailable','quota_limited')",
		"a.unavailable_until<=$4::timestamptz",
		"FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.model IS NULL AND cd.retry_at>$4::timestamptz",
	}
	for _, clause := range required {
		if !strings.Contains(dueAllowanceReadsQuery, clause) {
			t.Errorf("dueAllowanceReadsQuery missing required clause %q", clause)
		}
	}
}
