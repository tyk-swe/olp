package requestpolicy

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

func BindWorkload(fresh, verified keyauthority.Authority) (keyauthority.Authority, error) {
	if fresh.WorkloadIssuerID == nil && verified.WorkloadIssuerID == nil {
		return fresh, nil
	}
	if fresh.WorkloadIssuerID == nil || verified.WorkloadIssuerID == nil || *fresh.WorkloadIssuerID != *verified.WorkloadIssuerID || fresh.WorkloadDigest != verified.WorkloadDigest || fresh.WorkloadMapping != verified.WorkloadMapping || fresh.WorkloadRevision != verified.WorkloadRevision {
		return fresh, codemode.Refuse(409, "code_workload_changed")
	}
	current := fresh.WithRequestContext(fresh.Attribution, verified.EndUserDigest)
	current.ExpiresAt = verified.ExpiresAt
	return current, nil
}
