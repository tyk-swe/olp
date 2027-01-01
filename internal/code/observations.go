package code

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const MaxAllowanceWindows = 128

const MaxAllowanceChargeBytes = 4096

func ValidateAllowanceCharge(charge json.RawMessage) error {
	trimmed := bytes.TrimSpace(charge)
	if len(trimmed) < 2 || len(trimmed) > MaxAllowanceChargeBytes || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' || !json.Valid(trimmed) {
		return fmt.Errorf("invalid allowance charge")
	}
	return nil
}

const allowancePrimary = "primary"

type AllowanceUnit string

const (
	AllowanceUnitPercent AllowanceUnit = "percent"
	AllowanceUnitCount   AllowanceUnit = "count"
	AllowanceUnitCredits AllowanceUnit = "credits"
	AllowanceUnitCents   AllowanceUnit = "cents"
)

type AllowanceEvidence string

const (
	AllowanceEvidencePassive AllowanceEvidence = "passive"
	AllowanceEvidenceActive  AllowanceEvidence = "active"
)

func AllowanceWindowNames() [5]string {
	return [5]string{allowancePrimary, "secondary", "five_hour", "weekly", "monthly"}
}

var limitID = regexp.MustCompile(`^[a-z0-9][a-z0-9_.]{0,99}$`)

func NormalizeLimitID(raw string) (string, bool) {
	id := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "-", "_")
	return id, limitID.MatchString(id)
}

var creditBalance = regexp.MustCompile(`^-?[0-9]{1,20}(\.[0-9]{1,12})?$`)

type HealthObservation struct {
	Status     string
	ObservedAt time.Time
	RetryAt    *time.Time
}

func (o HealthObservation) Validate() error {
	if !slices.Contains([]string{"healthy", "unavailable", "quota_limited", "deactivated"}, o.Status) || o.ObservedAt.IsZero() || o.RetryAt != nil && (o.Status == "healthy" || o.Status == "deactivated" || o.RetryAt.Year() < 1 || o.RetryAt.Year() > 9999) {
		return Refuse(400, "code_health_invalid")
	}
	return nil
}

func (a Allowance) Merge(incoming Allowance) Allowance {
	tokens, tokenObservation := mergeAllowanceCount(a.RemainingTokens, a.TokenObservation, incoming.RemainingTokens, incoming.TokenObservation)
	requests, requestObservation := mergeAllowanceCount(a.RemainingRequests, a.RequestObservation, incoming.RemainingRequests, incoming.RequestObservation)
	windows := slices.SortedFunc(mergedAllowanceWindows(a.Windows, incoming.Windows), func(x, y AllowanceWindow) int { return strings.Compare(x.LimitID+":"+x.Window, y.LimitID+":"+y.Window) })
	observedAt := func() time.Time {
		if incoming.ObservedAt.After(a.ObservedAt) {
			return incoming.ObservedAt
		}
		return a.ObservedAt
	}()
	credits := func() *Credits {
		if incoming.Credits != nil && (a.Credits == nil || incoming.Credits.ObservedAt.After(a.Credits.ObservedAt)) {
			return incoming.Credits
		}
		return a.Credits
	}()
	return Allowance{RemainingTokens: tokens, RemainingRequests: requests, TokenObservation: tokenObservation, RequestObservation: requestObservation, Windows: windows, Credits: credits, ObservedAt: observedAt}
}

func mergedAllowanceWindows(current, incoming []AllowanceWindow) iter.Seq[AllowanceWindow] {
	return func(yield func(AllowanceWindow) bool) {
		for _, old := range current {
			index := slices.IndexFunc(incoming, func(w AllowanceWindow) bool {
				return old.LimitID == w.LimitID && old.Window == w.Window && old.Evidence == w.Evidence
			})
			if index < 0 || !incoming[index].ObservedAt.After(old.ObservedAt) {
				if !yield(old) {
					return
				}
				continue
			}
			next := incoming[index]
			next.ResetsAt = mergeAllowanceReset(old.ResetsAt, next.ResetsAt, next.ObservedAt)
			if !yield(next) {
				return
			}
		}
		for _, next := range incoming {
			if slices.ContainsFunc(current, func(old AllowanceWindow) bool {
				return old.LimitID == next.LimitID && old.Window == next.Window && old.Evidence == next.Evidence
			}) {
				continue
			}
			if !yield(next) {
				return
			}
		}
	}
}

func mergeAllowanceCount(current *int64, observation *CountObservation, incoming *int64, incomingObservation *CountObservation) (*int64, *CountObservation) {
	if incoming == nil || incomingObservation == nil || observation != nil && !incomingObservation.ObservedAt.After(observation.ObservedAt) {
		return current, observation
	}
	reset := func() *time.Time {
		if observation != nil {
			return observation.ResetsAt
		}
		return nil
	}()
	return incoming, &CountObservation{ObservedAt: incomingObservation.ObservedAt, ResetsAt: mergeAllowanceReset(reset, incomingObservation.ResetsAt, incomingObservation.ObservedAt)}
}

func mergeAllowanceReset(current, incoming *time.Time, observedAt time.Time) *time.Time {
	if incoming != nil {
		return incoming
	}
	if current != nil && current.After(observedAt) {
		return current
	}
	return nil
}

type CountObservation struct {
	ResetsAt   *time.Time `json:"resets_at"`
	ObservedAt time.Time  `json:"observed_at"`
}

type AllowanceWindow struct {
	LimitID          string            `json:"limit_id"`
	Window           string            `json:"window"`
	Unit             AllowanceUnit     `json:"unit"`
	Evidence         AllowanceEvidence `json:"evidence"`
	UsedPercent      float64           `json:"used_percent"`
	RemainingPercent float64           `json:"remaining_percent"`
	UsedValue        *float64          `json:"used_value"`
	RemainingValue   *float64          `json:"remaining_value"`
	WindowMinutes    *int64            `json:"window_minutes"`
	ResetsAt         *time.Time        `json:"resets_at"`
	ObservedAt       time.Time         `json:"observed_at"`
}

type Credits struct {
	HasCredits bool      `json:"has_credits"`
	Unlimited  bool      `json:"unlimited"`
	Balance    *string   `json:"balance"`
	ObservedAt time.Time `json:"observed_at"`
}

func (w AllowanceWindow) Validate() error {
	names := AllowanceWindowNames()
	if !limitID.MatchString(w.LimitID) || !slices.Contains(names[:], w.Window) || w.ObservedAt.IsZero() ||
		!slices.Contains([]AllowanceEvidence{AllowanceEvidencePassive, AllowanceEvidenceActive}, w.Evidence) ||
		w.WindowMinutes != nil && (*w.WindowMinutes < 0 || *w.WindowMinutes > 1<<53-1) ||
		w.ResetsAt != nil && (w.ResetsAt.Unix() <= 0 || w.ResetsAt.Unix() >= 253402300800) {
		return fmt.Errorf("invalid provider allowance window")
	}
	switch w.Unit {
	case AllowanceUnitPercent:
		if w.UsedValue != nil || w.RemainingValue != nil ||
			math.IsNaN(w.UsedPercent) || math.IsInf(w.UsedPercent, 0) || w.UsedPercent < 0 || w.UsedPercent > 1<<53-1 ||
			w.RemainingPercent != max(0, 100-w.UsedPercent) {
			return fmt.Errorf("invalid provider allowance window")
		}
	case AllowanceUnitCount, AllowanceUnitCredits, AllowanceUnitCents:
		if w.UsedPercent != 0 || w.RemainingPercent != 0 {
			return fmt.Errorf("invalid provider allowance window")
		}
		for _, value := range []*float64{w.UsedValue, w.RemainingValue} {
			if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 || *value > 1<<53-1) {
				return fmt.Errorf("invalid provider allowance window")
			}
		}
	default:
		return fmt.Errorf("invalid provider allowance window")
	}
	return nil
}

func (c Credits) Validate() error {
	if c.ObservedAt.IsZero() || c.Balance != nil && !creditBalance.MatchString(*c.Balance) {
		return fmt.Errorf("invalid provider credits")
	}
	return nil
}

func (a *Allowance) Normalize() {
	slices.SortFunc(a.Windows, func(x, y AllowanceWindow) int {
		return strings.Compare(x.LimitID+":"+x.Window, y.LimitID+":"+y.Window)
	})
}

func (a Allowance) validateObservations() error {
	if len(a.Windows) > MaxAllowanceWindows {
		return fmt.Errorf("too many provider allowance windows")
	}
	seen := map[string]bool{}
	for _, w := range a.Windows {
		key := w.LimitID + ":" + w.Window + ":" + string(w.Evidence)
		if seen[key] || w.ObservedAt.After(a.ObservedAt) {
			return fmt.Errorf("invalid provider allowance observation")
		}
		if err := w.Validate(); err != nil {
			return err
		}
		seen[key] = true
	}
	if a.Credits != nil {
		if a.Credits.ObservedAt.After(a.ObservedAt) {
			return fmt.Errorf("invalid provider credits observation")
		}
		return a.Credits.Validate()
	}
	return nil
}

// Observation is what one upstream event or unary body reports, read from a
// copy of the forwarded bytes.
type Observation struct {
	Terminal        bool
	Successful      bool
	Outcome         *Outcome
	Usage           Usage
	ResponseID      string
	Status          int
	RetryAfter      []string
	Allowance       *Allowance
	RejectionBody   []byte
	AllowanceCharge json.RawMessage
}

// Outcome is bounded diagnostic metadata, independent of token settlement.
type Outcome struct {
	Origin         string
	Kind           string
	UpstreamStatus *int
	ObservedAt     time.Time
}

func (o Outcome) Validate() error {
	if o.ObservedAt.IsZero() || o.UpstreamStatus != nil && (*o.UpstreamStatus < 100 || *o.UpstreamStatus > 599) {
		return fmt.Errorf("invalid code outcome")
	}
	switch o.Origin {
	case "upstream":
		switch o.Kind {
		case "headers":
			if o.UpstreamStatus == nil {
				return fmt.Errorf("missing upstream status")
			}
		case "completed", "incomplete", "failed", "rejected":
		default:
			return fmt.Errorf("invalid upstream outcome")
		}
		if o.Kind == "completed" && o.UpstreamStatus != nil && (*o.UpstreamStatus < 200 || *o.UpstreamStatus > 299) ||
			o.Kind == "rejected" && (o.UpstreamStatus == nil || *o.UpstreamStatus < 400) {
			return fmt.Errorf("invalid upstream outcome status")
		}
	case "gateway":
		if o.UpstreamStatus != nil || o.Kind != "interrupted" && o.Kind != "transport_error" && o.Kind != "rejected" {
			return fmt.Errorf("invalid gateway outcome")
		}
	case "client":
		if o.UpstreamStatus != nil || o.Kind != "canceled" {
			return fmt.Errorf("invalid client outcome")
		}
	default:
		return fmt.Errorf("invalid code outcome origin")
	}
	return nil
}
