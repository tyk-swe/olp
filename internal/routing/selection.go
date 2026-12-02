package routing

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/routinginputs"
)

// Attempt is one candidate in deterministic order.
type Attempt struct {
	TargetID           string
	ProviderID         string
	ProviderRevisionID string
	ProviderKind       string
	UpstreamModel      string
	Timeout            time.Duration
	Priority           int
	Score              float64
	Strategy           string
	PolicyDigest       string
	VendorID           string
	Price              *rates.RoutingPrice
	// Discount is the multiplier pinned at plan time; accounting prices the
	// attempt under exactly it.
	Discount    *rates.RoutingDiscount
	Performance *routinginputs.Performance
	// Slots, when set, are the credential slots live supply state left the
	// attempt, in the order it ranked them. Without supply state the gateway
	// orders the target's slots itself, exactly as the plan did.
	Slots []string
}

// SelectionError names why no attempt could be planned.
type SelectionError struct{ Code string }

func (e *SelectionError) Error() string { return e.Code }

// Selection error codes.
const (
	RouteNotFound         = "route_not_found"
	OperationNotSupported = "operation_not_supported"
	NoEligibleTargets     = "no_eligible_targets"
)

// Score is the weighted rendezvous score shared by live routing and
// simulation: weight / -ln(u), where u is a uniform sample from SHA-256 over
// the route, target, request tuple and affinity. Each variable-length input is
// length-prefixed so adjacent values cannot alias one another.
func Score(routeID, targetID uuid.UUID, weight int64, operation, surface, mode string, affinity []byte) float64 {
	const prefix = "olp-weighted-rendezvous\x00"
	total := len(prefix) + 16 + 16 + 4*8 + len(operation) + len(surface) + len(mode) + len(affinity)
	var stack [256]byte
	var buf []byte
	if total <= len(stack) {
		buf = stack[:0]
	} else {
		buf = make([]byte, 0, total)
	}
	buf = append(buf, prefix...)
	buf = append(buf, routeID[:]...)
	buf = append(buf, targetID[:]...)
	var length [8]byte
	appendLen := func(n int) {
		binary.BigEndian.PutUint64(length[:], uint64(n))
		buf = append(buf, length[:]...)
	}
	appendLen(len(operation))
	buf = append(buf, operation...)
	appendLen(len(surface))
	buf = append(buf, surface...)
	appendLen(len(mode))
	buf = append(buf, mode...)
	appendLen(len(affinity))
	buf = append(buf, affinity...)
	sum := sha256.Sum256(buf)
	raw := binary.BigEndian.Uint64(sum[:8])
	sample := (float64(raw>>11) + 1) / (float64(uint64(1)<<53) + 1)
	effective := weight
	if effective < 1 {
		effective = 1
	}
	return float64(effective) / -math.Log(sample)
}
