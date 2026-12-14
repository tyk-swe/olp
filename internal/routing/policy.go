package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/pricing"
	"github.com/tyk-swe/olp/internal/domain/priority"
)

type Preferences struct {
	Strategy               *string         `json:"strategy"`
	AllowFallbacks         *bool           `json:"allow_fallbacks"`
	Order                  []string        `json:"order"`
	PreferredMaxLatencyMS  *int64          `json:"preferred_max_latency_ms"`
	PreferredMinThroughput *int64          `json:"preferred_min_throughput"`
	DenyDataCollection     *bool           `json:"deny_data_collection"`
	Ignore                 []string        `json:"ignore"`
	MaxPrice               json.RawMessage `json:"max_price"`
	// MaxCost caps the worst-case cost an attempt may reserve, as the price
	// decimal; every scope that sets it narrows the effective ceiling.
	MaxCost                  *string  `json:"max_cost"`
	Only                     []string `json:"only"`
	Quantizations            []string `json:"quantizations"`
	Regions                  []string `json:"regions"`
	RequireParameters        *bool    `json:"require_parameters"`
	RequireZeroDataRetention *bool    `json:"require_zero_data_retention"`
	MaxAttempts              *int     `json:"max_attempts,omitempty"`
	// Priority is the admission class a request asks for, up to its key's
	// ceiling. Only the routing header carries it; it never steers selection.
	Priority *string `json:"priority,omitempty"`
}

const (
	strategyWeighted    = "weighted"
	strategyPrice       = "price"
	strategyLatency     = "latency"
	strategyThroughput  = "throughput"
	strategyCapacity    = "capacity"
	strategyBoundedCost = "bounded_cost"
)

func strategies() []string {
	return []string{strategyWeighted, strategyPrice, strategyLatency, strategyThroughput, strategyCapacity, strategyBoundedCost}
}

type Policy struct {
	AllowedStrategies []string    `json:"allowed_strategies"`
	Constraints       Preferences `json:"constraints"`
	Defaults          Preferences `json:"defaults"`
}
type PriceCeiling struct {
	Input  *string `json:"input_per_million"`
	Output *string `json:"output_per_million"`
	Unit   *string `json:"unit_price"`
}

func (p *Preferences) Validate(field string) error {
	if p == nil {
		return nil
	}
	invalid := func(message string) error { return invalidValue(field, message) }
	if p.Strategy != nil && !slices.Contains(strategies(), *p.Strategy) {
		return invalid("Unknown routing strategy")
	}
	if p.PreferredMaxLatencyMS != nil && *p.PreferredMaxLatencyMS < 0 || p.PreferredMinThroughput != nil && (*p.PreferredMinThroughput < 0) {
		return invalid("Performance preferences must be non-negative")
	}
	if p.MaxAttempts != nil && (*p.MaxAttempts < 1 || *p.MaxAttempts > 32767) {
		return invalid("max_attempts must be positive and bounded")
	}
	if p.Priority != nil && priority.Rank(*p.Priority) < 0 {
		return invalid("priority must be critical, high, normal or low")
	}
	for _, selectors := range [][]string{p.Only, p.Ignore, p.Order} {
		if len(selectors) > 128 {
			return invalid("Use at most 128 selectors")
		}
		for _, selector := range selectors {
			if problem := selectorProblem(selector); problem != "" {
				return invalid(problem)
			}
		}
	}
	for _, values := range [][]string{p.Regions, p.Quantizations} {
		if len(values) > 128 {
			return invalid("Use at most 128 fact constraints")
		}
		for _, v := range values {
			if strings.TrimSpace(v) == "" || len(v) > 128 {
				return invalid("Invalid fact constraint")
			}
		}
	}
	if p.MaxCost != nil && !pricing.ValidAmount(*p.MaxCost) {
		return invalid("The maximum cost must be a non-negative decimal string")
	}
	if len(p.MaxPrice) > 0 && string(p.MaxPrice) != "null" {
		document, err := oif.ParseJSON(p.MaxPrice, oif.Limits{AllowDuplicateKeys: true})
		if err != nil || document.Root().Kind() != oif.Object {
			return invalid("Invalid price ceiling")
		}
		var c PriceCeiling
		if json.Unmarshal(p.MaxPrice, &c) != nil {
			return invalid("Invalid price ceiling")
		}
		for _, amount := range []*string{c.Input, c.Output, c.Unit} {
			if amount != nil && !pricing.ValidAmount(*amount) {
				return invalid("Price ceilings must be non-negative decimal strings")
			}
		}
	}
	return nil
}
func (p *Preferences) Budget(published int) int {
	if p == nil {
		return published
	}
	budget := published
	if p.MaxAttempts != nil {
		budget = min(budget, *p.MaxAttempts)
	}
	if p.AllowFallbacks != nil && !*p.AllowFallbacks && len(p.Order) == 0 {
		budget = min(budget, 1)
	}
	return budget
}
func (p *Policy) Validate() error {
	if p == nil {
		return nil
	}
	for _, s := range p.AllowedStrategies {
		if !slices.Contains(strategies(), s) {
			return invalidValue("allowed_strategies", "Unknown routing strategy")
		}
	}
	if e := p.Constraints.Validate("constraints"); e != nil {
		return e
	}
	if e := p.Defaults.Validate("defaults"); e != nil {
		return e
	}
	c := p.Constraints
	if c.Strategy != nil || c.AllowFallbacks != nil || c.Order != nil || c.PreferredMaxLatencyMS != nil || c.PreferredMinThroughput != nil || c.MaxAttempts != nil || p.Defaults.MaxAttempts != nil {
		return invalidValue("constraints", "Policy constraints accept hard constraints only")
	}
	if c.Priority != nil || p.Defaults.Priority != nil {
		return invalidValue("defaults", "Priority belongs to API key policies and the routing header")
	}
	return nil
}
func ParsePreferences(data []byte) (*Preferences, error) {
	if len(data) > 16384 {
		return nil, invalidValue("preferences", "Routing preferences exceed 16 KiB")
	}
	document, err := oif.ParseJSON(data, oif.Limits{MaxBytes: 16384, AllowDuplicateKeys: true})
	if err != nil || document.Root().Kind() != oif.Object {
		return nil, invalidValue("preferences", "Use one routing preferences JSON object with supported controls")
	}
	var p Preferences
	if json.Unmarshal(data, &p) != nil {
		return nil, invalidValue("preferences", "Use one routing preferences JSON object with supported controls")
	}
	return &p, p.Validate("preferences")
}

type EffectivePolicy struct {
	Strategy    string
	Preferences Preferences
	Constraints []Preferences
	Allowed     []string
	Digest      string
	// MaxCost is the narrowest cost ceiling every scope set, or nil.
	MaxCost    *string
	maxCostRat parsedRat
	ceilings   []parsedPriceCeiling
}

var emptyPolicyDigest = func() string {
	hash := sha256.Sum256([]byte("[null,null,null,null]"))
	return hex.EncodeToString(hash[:])
}()

func resolvePolicy(installation, route, key *Policy, requested *Preferences) (EffectivePolicy, error) {
	e := EffectivePolicy{Strategy: strategyWeighted, Allowed: strategies()}
	if installation == nil && route == nil && key == nil && requested == nil {
		e.Digest = emptyPolicyDigest
		return e, nil
	}
	narrow := func(maxCost *string) {
		if maxCost == nil {
			return
		}
		if e.MaxCost == nil || lessOrEqual(maxCost, e.MaxCost) {
			e.MaxCost = maxCost
		}
	}
	apply := func(p Preferences) {
		e.Constraints = append(e.Constraints, p)
		if p.Strategy != nil {
			e.Strategy = *p.Strategy
		}
		if p.Order != nil {
			e.Preferences.Order = p.Order
		}
		if p.AllowFallbacks != nil {
			e.Preferences.AllowFallbacks = p.AllowFallbacks
		}
		if p.PreferredMaxLatencyMS != nil {
			e.Preferences.PreferredMaxLatencyMS = p.PreferredMaxLatencyMS
		}
		if p.PreferredMinThroughput != nil {
			e.Preferences.PreferredMinThroughput = p.PreferredMinThroughput
		}
		if p.MaxAttempts != nil {
			e.Preferences.MaxAttempts = p.MaxAttempts
		}
	}
	for _, p := range []*Policy{installation, route, key} {
		if p == nil {
			continue
		}
		if p.AllowedStrategies != nil {
			e.Allowed = slices.DeleteFunc(e.Allowed, func(s string) bool { return !slices.Contains(p.AllowedStrategies, s) })
		}
		e.Constraints = append(e.Constraints, p.Constraints)
		narrow(p.Constraints.MaxCost)
		narrow(p.Defaults.MaxCost)
		apply(p.Defaults)
	}
	var request *Preferences
	if requested != nil {
		if err := requested.Validate("preferences"); err != nil {
			return e, err
		}
		// Priority decides admission, not selection, so it stays out of the
		// effective policy and its digest.
		request = &Preferences{}
		*request = *requested
		request.Priority = nil
		narrow(request.MaxCost)
		apply(*request)
	}
	if !slices.Contains(e.Allowed, e.Strategy) {
		return e, invalidValue("strategy", "The selected strategy is forbidden by routing policy")
	}
	data, _ := json.Marshal([]any{installation, route, key, request})
	hash := sha256.Sum256(data)
	e.Digest = hex.EncodeToString(hash[:])
	e.compileCeilings()
	return e, nil
}

// selectorProblem explains why selector is not vendor:<catalog-id> or
// provider:<uuid>, or returns "" when it is.
func selectorProblem(selector string) string {
	kind, value, ok := strings.Cut(selector, ":")
	if !ok || value == "" || len(value) > 200 {
		return "Selectors must be vendor:<catalog-id> or provider:<uuid>"
	}
	switch kind {
	case "provider":
		if _, e := uuid.Parse(value); e != nil {
			return "Invalid provider selector"
		}
	case "vendor":
		for _, ch := range value {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return "Invalid vendor selector"
			}
		}
	default:
		return "Unknown selector kind"
	}
	return ""
}

// ValidSelector reports whether selector is vendor:<catalog-id> or
// provider:<uuid>.
func ValidSelector(selector string) bool { return selectorProblem(selector) == "" }

// SelectorMatches reports whether selector names the provider with id and
// vendor.
func SelectorMatches(selector, id, vendor string) bool {
	value, provider := strings.CutPrefix(selector, "provider:")
	if !provider {
		return selector == "vendor:"+vendor
	}
	if len(value) == len(id) {
		return strings.EqualFold(value, id)
	}
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == id
}

func selectorMatches(selector string, p Provider) bool {
	return SelectorMatches(selector, p.ID, p.VendorID)
}
func anySelector(selectors []string, p Provider) bool {
	for _, s := range selectors {
		if selectorMatches(s, p) {
			return true
		}
	}
	return false
}
func factAllowed(allowed []string, fact *string) bool {
	return allowed == nil || fact != nil && slices.Contains(allowed, *fact)
}
func required(v *bool) bool { return v != nil && *v }
func lessOrEqual(value, ceiling *string) bool {
	if ceiling == nil {
		return true
	}
	if value == nil {
		return false
	}
	a, ok := new(big.Rat).SetString(*value)
	b, ok2 := new(big.Rat).SetString(*ceiling)
	return ok && ok2 && a.Cmp(b) <= 0
}

type policyConstraintsWire struct {
	DenyDataCollection       bool     `json:"deny_data_collection"`
	Ignore                   []string `json:"ignore"`
	MaxCost                  *string  `json:"max_cost"`
	MaxPrice                 any      `json:"max_price"`
	Only                     []string `json:"only"`
	Quantizations            []string `json:"quantizations"`
	Regions                  []string `json:"regions"`
	RequireParameters        bool     `json:"require_parameters"`
	RequireZeroDataRetention bool     `json:"require_zero_data_retention"`
}

type policyWire struct {
	AllowedStrategies []string              `json:"allowed_strategies"`
	Constraints       policyConstraintsWire `json:"constraints"`
	Defaults          Preferences           `json:"defaults"`
}

type preferencesWire struct {
	AllowFallbacks           *bool    `json:"allow_fallbacks"`
	DenyDataCollection       bool     `json:"deny_data_collection"`
	Ignore                   []string `json:"ignore"`
	MaxAttempts              *int     `json:"max_attempts,omitempty"`
	MaxCost                  *string  `json:"max_cost"`
	MaxPrice                 any      `json:"max_price"`
	Only                     []string `json:"only"`
	Order                    []string `json:"order"`
	PreferredMaxLatencyMS    *int64   `json:"preferred_max_latency_ms"`
	PreferredMinThroughput   *int64   `json:"preferred_min_throughput"`
	Priority                 *string  `json:"priority,omitempty"`
	Quantizations            []string `json:"quantizations"`
	Regions                  []string `json:"regions"`
	RequireParameters        bool     `json:"require_parameters"`
	RequireZeroDataRetention bool     `json:"require_zero_data_retention"`
	Strategy                 *string  `json:"strategy"`
}

var emptyIgnore = []string{}

func nonNilIgnore(values []string) []string {
	if values == nil {
		return emptyIgnore
	}
	return values
}

func decodeMaxPrice(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// Constraints serialize only hard controls, as required by the closed public
// schema. Preferences share their validation but add delivery choices.
func (p Policy) MarshalJSON() ([]byte, error) {
	c := p.Constraints
	maxPrice, err := decodeMaxPrice(c.MaxPrice)
	if err != nil {
		return nil, err
	}
	return json.Marshal(policyWire{
		AllowedStrategies: p.AllowedStrategies,
		Constraints: policyConstraintsWire{
			DenyDataCollection:       required(c.DenyDataCollection),
			Ignore:                   nonNilIgnore(c.Ignore),
			MaxCost:                  c.MaxCost,
			MaxPrice:                 maxPrice,
			Only:                     c.Only,
			Quantizations:            c.Quantizations,
			Regions:                  c.Regions,
			RequireParameters:        required(c.RequireParameters),
			RequireZeroDataRetention: required(c.RequireZeroDataRetention),
		},
		Defaults: p.Defaults,
	})
}

func (p Preferences) MarshalJSON() ([]byte, error) {
	maxPrice, err := decodeMaxPrice(p.MaxPrice)
	if err != nil {
		return nil, err
	}
	return json.Marshal(preferencesWire{
		AllowFallbacks:           p.AllowFallbacks,
		DenyDataCollection:       required(p.DenyDataCollection),
		Ignore:                   nonNilIgnore(p.Ignore),
		MaxAttempts:              p.MaxAttempts,
		MaxCost:                  p.MaxCost,
		MaxPrice:                 maxPrice,
		Only:                     p.Only,
		Order:                    p.Order,
		PreferredMaxLatencyMS:    p.PreferredMaxLatencyMS,
		PreferredMinThroughput:   p.PreferredMinThroughput,
		Priority:                 p.Priority,
		Quantizations:            p.Quantizations,
		Regions:                  p.Regions,
		RequireParameters:        required(p.RequireParameters),
		RequireZeroDataRetention: required(p.RequireZeroDataRetention),
		Strategy:                 p.Strategy,
	})
}
