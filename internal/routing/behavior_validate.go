package routing

import (
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/surface"

	"github.com/tyk-swe/olp/internal/domain/pricing"
	"github.com/tyk-swe/olp/internal/domain/protocols"

	"github.com/tyk-swe/olp/internal/platform/upstream"
)

// ValidationError reports an invalid routing control. HTTP boundaries choose its representation.
type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Message }
func invalidValue(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

func (e *ValidationError) RoutingValidation() (string, string) { return e.Field, e.Message }

func (r Route) ValidateCaching() error {
	if err := r.Cache.Validate(); err != nil {
		return err
	}
	if err := r.PromptCache.Validate(); err != nil {
		return err
	}
	if r.Fidelity.Strict() && (r.PromptCache != nil || r.Cache != nil && r.Cache.Mode == "semantic") {
		return errors.New("semantic caching and prompt-cache insertion require a transformed route")
	}
	return nil
}

// Validate checks the behavior's own shape. tagged reports whether a primary
// target of the route carries a tag, so a selector cannot steer to nothing.
func (b Behavior) Validate(slug string, tagged func(string) bool) error {
	if b.RunLimits != nil && (!b.RunLimits.Valid() || b.ToolExecution != "gateway") {
		return invalidValue("run_limits", "Use valid workflow limits on a gateway tool route.")
	}
	if b.ToolExecution != "" && b.ToolExecution != "gateway" {
		return invalidValue("tool_execution", "Use gateway or omit tool execution.")
	}
	if len(b.Toolsets) > 0 && b.ToolExecution != "gateway" {
		return invalidValue("toolsets", "Toolsets require gateway tool execution.")
	}
	if b.ResponsesMCPItems && b.ToolExecution != "gateway" {
		return invalidValue("responses_mcp_items", "Responses MCP items require gateway tool execution.")
	}
	for index, id := range b.Toolsets {
		if !ids.ValidOrNil(id) || slices.Index(b.Toolsets, id) != index {
			return invalidValue("toolsets", "Use distinct canonical toolset IDs.")
		}
	}
	if err := b.Cache.Validate(); err != nil {
		return invalidValue("cache", err.Error())
	}
	if err := b.PromptCache.Validate(); err != nil {
		return invalidValue("prompt_cache", err.Error())
	}
	if !surface.ValidBodyLimit(b.MaxBodyBytes) {
		return invalidValue("max_body_bytes", "Use a body limit from 1 to 1073741824 bytes, or null to inherit the installation limit.")
	}
	if len(b.Fallbacks) > maxFallbacks {
		return invalidValue("fallbacks", "A route declares at most "+strconv.Itoa(maxFallbacks)+" fallbacks")
	}
	fallbackConditions := []string{
		FallbackExhausted, FallbackContextWindow, FallbackContentFilter, FallbackRateLimit, FallbackBudget, FallbackGuardrailBlocked,
	}
	seen := map[string]bool{}
	for _, f := range b.Fallbacks {
		if !ids.ValidRouteSlug(f.Route) || f.Route == slug {
			return invalidValue("fallbacks", "Each fallback names another route by slug")
		}
		if seen[f.Route] {
			return invalidValue("fallbacks", "Each fallback route appears once")
		}
		seen[f.Route] = true
		if len(f.On) == 0 || !distinctMembers(f.On, fallbackConditions) {
			return invalidValue("fallbacks", "Each fallback names distinct conditions among "+
				strings.Join(fallbackConditions[:len(fallbackConditions)-1], ", ")+" and "+fallbackConditions[len(fallbackConditions)-1])
		}
	}
	if err := b.validateSelectors(slug, tagged); err != nil {
		return err
	}
	retryClasses := []string{
		string(upstream.Connect), string(upstream.Timeout), string(upstream.RateLimit), string(upstream.ServerError), FallbackGuardrailBlocked,
	}
	for class, rule := range b.Retry {
		if !slices.Contains(retryClasses, class) {
			return invalidValue("retry", "Retries apply to "+
				strings.Join(retryClasses[:len(retryClasses)-1], ", ")+" and "+retryClasses[len(retryClasses)-1]+" failures")
		}
		if rule.MaxRetries < 1 || rule.MaxRetries > maxRetries || rule.BaseBackoffMS < 1 || rule.MaxBackoffMS < rule.BaseBackoffMS || rule.MaxBackoffMS > maxBackoffMS {
			return invalidValue("retry", "Each retry rule allows 1 to 10 retries with a base backoff no larger than its maximum of at most 60000 ms")
		}
	}
	if a := b.Affinity; a != nil {
		switch {
		case a.Source == AffinityLabel && attribution.ValidKey(a.Label):
		case a.Source == AffinityCacheKey && a.Label == "":
		default:
			return invalidValue("affinity", "Affinity reads an attribution label or the dialect's cache key")
		}
	}
	if b.Budget != nil {
		if err := b.Budget.Validate("budget"); err != nil {
			return err
		}
	}
	if b.UncatalogedModels != "" {
		if b.UncatalogedModels != UncatalogedModelsCatalogOnly && b.UncatalogedModels != UncatalogedModelsAllow {
			return invalidValue("uncataloged_models", "Use catalog_only or allow_uncataloged.")
		}
		if !ids.IsWildcardRouteSlug(slug) {
			return invalidValue("uncataloged_models", "Uncataloged model policy applies only to wildcard prefix routes.")
		}
	}
	return nil
}

func (b Behavior) validateSelectors(slug string, tagged func(string) bool) error {
	if len(b.Selectors) > maxSelectors {
		return invalidValue("selectors", "A route declares at most "+strconv.Itoa(maxSelectors)+" selectors")
	}
	seen := map[string]bool{}
	for _, s := range b.Selectors {
		invalid := func(message string) error { return invalidValue("selectors", "Selector `"+s.ID+"`: "+message) }
		if !ids.ValidSelectorID(s.ID) || seen[s.ID] {
			return invalidValue("selectors", "Each selector has a distinct lowercase identifier")
		}
		seen[s.ID] = true
		switch {
		case len(s.Tags) > 0 && s.Route == "":
			if len(s.Tags) > maxSelectorTags || !distinct(s.Tags) {
				return invalid("name at most 8 distinct target tags")
			}
			for _, tag := range s.Tags {
				if !targetTag.MatchString(tag) || tagged != nil && !tagged(tag) {
					return invalid("tag `" + tag + "` is carried by no target")
				}
			}
		case len(s.Tags) == 0 && s.Route != "":
			if !ids.ValidRouteSlug(s.Route) || s.Route == slug {
				return invalid("delegate to another route by slug")
			}
		default:
			return invalid("choose target tags or delegate to a route")
		}
		if err := s.When.validate(slug, invalid); err != nil {
			return err
		}
	}
	return nil
}

func (p Predicate) validate(slug string, invalid func(string) error) error {
	for _, bound := range []*int64{p.MinInputTokens, p.MaxInputTokens, p.MinOutputTokens, p.MaxOutputTokens} {
		if bound != nil && *bound < 0 {
			return invalid("token bounds are non-negative")
		}
	}
	if p.MinInputTokens != nil && p.MaxInputTokens != nil && *p.MinInputTokens > *p.MaxInputTokens ||
		p.MinOutputTokens != nil && p.MaxOutputTokens != nil && *p.MinOutputTokens > *p.MaxOutputTokens {
		return invalid("a minimum exceeds its maximum")
	}
	if len(p.Operations) > maxPredicateList || !distinct(p.Operations) {
		return invalid("operations are distinct")
	}
	if len(p.Modalities) > 0 && !distinctMembers(p.Modalities, protocols.RequestModalities()) {
		return invalid("modalities are distinct among text, image, audio, video and file")
	}
	if len(p.ReasoningEffort) > maxPredicateList || !distinct(p.ReasoningEffort) {
		return invalid("reasoning efforts are distinct")
	}
	for _, effort := range p.ReasoningEffort {
		if !effortName.MatchString(effort) {
			return invalid("reasoning efforts are lowercase names")
		}
	}
	if len(p.Attribution) > maxPredicateAttribution {
		return invalid("attribution tests at most " + strconv.Itoa(maxPredicateAttribution) + " labels")
	}
	for _, key := range slices.Sorted(maps.Keys(p.Attribution)) {
		if !attribution.ValidKey(key) {
			return invalid("attribution keys are valid label names")
		}
		values := p.Attribution[key]
		if len(values) == 0 || len(values) > maxPredicateList || !distinct(values) {
			return invalid("each attribution label matches 1 to " + strconv.Itoa(maxPredicateList) + " distinct values")
		}
		for _, value := range values {
			if !attribution.ValidValue(value) {
				return invalid("attribution values are valid label values")
			}
		}
	}
	if c := p.Classifier; c != nil {
		if !ids.ValidRouteSlug(c.Route) || c.Route == slug {
			return invalid("the classifier is another route")
		}
		if len(c.Labels) == 0 || len(c.Labels) > maxPredicateList || !distinct(c.Labels) {
			return invalid("the classifier matches 1 to 16 distinct labels")
		}
		for _, label := range c.Labels {
			if label == "" || len(label) > 128 {
				return invalid("classifier labels are 1 to 128 bytes")
			}
		}
		if c.MinScore != nil && (math.IsNaN(*c.MinScore) || *c.MinScore < 0 || *c.MinScore > 1) {
			return invalid("min_score is between 0 and 1")
		}
		if c.TimeoutMS < 1 || c.TimeoutMS > maxClassifierMS {
			return invalid("the classifier timeout is 1 to 30000 ms")
		}
	}
	if p.Plugin != nil && !ids.ValidPluginDigest(p.Plugin.Digest) {
		return invalid("the plugin is named by its lowercase SHA-256 digest")
	}
	return nil
}

// Validate checks spend caps as positive exact decimals.
func (c CostLimits) Validate(field string) error {
	for _, limit := range []*string{c.DailyCostLimit, c.MonthlyCostLimit} {
		if limit != nil && (!pricing.ValidAmount(*limit) || strings.Trim(*limit, "0.") == "") {
			return invalidValue(field, "Cost limits are positive decimals with at most 12 fractional digits")
		}
	}
	if c.DailyCostLimit == nil && c.MonthlyCostLimit == nil {
		return invalidValue(field, "A budget sets a daily or monthly cost limit")
	}
	return nil
}

// Validate checks a shadow declaration.
func (s Shadow) Validate() error {
	if math.IsNaN(s.SampleRate) || s.SampleRate <= 0 || s.SampleRate > 1 {
		return invalidValue("targets", "A shadow sample_rate is greater than 0 and at most 1")
	}
	return nil
}

// ValidTargetTags reports whether a target's tags are well formed.
func ValidTargetTags(tags []string) bool {
	if len(tags) > maxTargetTags || !distinct(tags) {
		return false
	}
	for _, tag := range tags {
		if !targetTag.MatchString(tag) {
			return false
		}
	}
	return true
}
