package quota

import (
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

// RequestRateAuthority limits work that consumes requests without inference
// tokens. Control traffic also bypasses work concurrency.
func RequestRateAuthority(authority keyauthority.Authority, control bool) keyauthority.Authority {
	return FilterAuthorityLimits(authority, LimitFilter{Requests: true, Concurrency: !control})
}
