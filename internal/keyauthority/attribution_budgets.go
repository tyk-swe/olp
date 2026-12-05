package keyauthority

import (
	"bytes"
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/attribution"
)

// AttributionBudgets bounds allocated spend for up to 64 project label/value pairs.
// Callers may choose unpinned labels; such caps are allocation controls, not identity.
type AttributionBudgets map[string]map[string]BudgetPolicy

func (b AttributionBudgets) Normalized() (AttributionBudgets, error) {
	normalized, err := collectNormalized(b, func(key string, values map[string]BudgetPolicy) (map[string]BudgetPolicy, error) {
		if !attribution.ValidKey(key) || len(values) == 0 {
			return nil, invalid("budgets", "Use valid label keys with at least one budgeted value.")
		}
		return collectNormalized(values, func(value string, policy BudgetPolicy) (BudgetPolicy, error) {
			if !attribution.ValidValue(value) || !policy.Limited() {
				return BudgetPolicy{}, invalid("budgets", "Use machine-token values with at least one positive cost cap.")
			}
			normalized, err := policy.Normalized()
			if err != nil {
				return BudgetPolicy{}, err
			}
			return *normalized, nil
		})
	})
	if err != nil {
		return nil, err
	}
	count := 0
	for _, values := range b {
		count += len(values)
	}
	if count > 64 {
		return nil, invalid("budgets", "Configure at most 64 label/value budgets per project.")
	}
	return normalized, nil
}

func (b AttributionBudgets) JSON() ([]byte, error) {
	if b == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(b)
}

func (b AttributionBudgets) Equal(other AttributionBudgets) bool {
	left, err := b.JSON()
	if err != nil {
		return false
	}
	right, err := other.JSON()
	if err != nil {
		return false
	}
	return bytes.Equal(left, right)
}

// Matches avoids cost estimation for a request outside every allocation.
func (b AttributionBudgets) Matches(labels map[string]string) bool {
	if len(b) == 0 {
		return false
	}
	for key, value := range labels {
		if policy, ok := b[key][value]; ok && policy.Limited() {
			return true
		}
	}
	return false
}
