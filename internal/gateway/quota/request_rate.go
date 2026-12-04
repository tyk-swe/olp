package quota

import (
	"github.com/tyk-swe/olp/internal/keyauthority"
)

// RequestRateAuthority limits work that consumes requests without inference
// tokens. Control traffic also bypasses work concurrency.
func RequestRateAuthority(authority keyauthority.Authority, control bool) keyauthority.Authority {
	return FilterAuthorityLimits(authority, LimitFilter{Requests: true, Concurrency: !control})
}
