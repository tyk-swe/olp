package fleet

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

const unversionedCredential = "00000000-0000-0000-0000-000000000000"

type Usage = scripts.Usage

type State struct{ scripts scripts.Runner }

func New(runner scripts.Runner) *State { return &State{scripts: runner} }

func (s *State) Usage(ctx context.Context, lookup string) (Usage, error) {
	if !limits.ValidLookup(lookup) {
		return Usage{}, &limits.InvalidRequestError{Reason: "lookup ID must be 8-40 ASCII letters, digits, or underscores"}
	}
	return s.scripts.Usage(ctx, lookup)
}

func CredentialScope(providerID string, credentialID *string, generation int64) string {
	credential := unversionedCredential
	if credentialID != nil {
		credential = *credentialID
	}
	scope := limits.HyphenatedUUID(providerID) + ":" + limits.HyphenatedUUID(credential)
	if generation == 0 {
		return scope
	}
	return scope + ":" + strconv.FormatInt(generation, 10)
}

func SlotScope(slotID string) string { return "slot:" + limits.HyphenatedUUID(slotID) }

func (s *State) cooldownKey(scope string) string { return s.scripts.Key("provider-cooldown:" + scope) }

func (s *State) Cooldown(ctx context.Context, scope string, d time.Duration) error {
	if d <= 0 {
		_, err := s.scripts.Do(ctx, "DEL", s.cooldownKey(scope))
		return err
	}
	return s.scripts.Cooldown(ctx, s.cooldownKey(scope), d)
}

func (s *State) PublishCooldown(ctx context.Context, scope string, until time.Time) error {
	key := s.healthKey("cooldowns")
	if until.IsZero() {
		_, err := s.scripts.Do(ctx, "ZREM", key, scope)
		return err
	}
	if _, err := s.scripts.Do(ctx, "ZADD", key, "GT", strconv.FormatInt(until.UnixMilli(), 10), scope); err != nil {
		return err
	}
	_, err := s.scripts.Do(ctx, "PEXPIRE", key, strconv.FormatInt(healthRetention.Milliseconds(), 10))
	return err
}

func (s *State) Cooldowns(ctx context.Context, now time.Time) (map[string]time.Time, error) {
	key := s.healthKey("cooldowns")
	nowMS := strconv.FormatInt(now.UnixMilli(), 10)
	_, _ = s.scripts.Do(ctx, "ZREMRANGEBYSCORE", key, "-inf", nowMS)
	value, err := s.scripts.Do(ctx, "ZRANGEBYSCORE", key, "("+nowMS, "+inf", "WITHSCORES")
	if err != nil {
		return nil, err
	}
	if value == nil {
		return map[string]time.Time{}, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, limits.ErrUnexpectedResponse
	}
	return parseScoredCooldowns(items, now)
}

// ClearProviderCooldowns removes active credential-scoped cooldowns for one
// provider and publishes the manual reset to replicas with local state.
func (s *State) ClearProviderCooldowns(ctx context.Context, providerID string, now time.Time) error {
	cooldowns, err := s.Cooldowns(ctx, now)
	if err != nil {
		return err
	}
	prefix := limits.HyphenatedUUID(providerID) + ":"
	var scopes []string
	for scope := range cooldowns {
		if strings.HasPrefix(scope, prefix) {
			scopes = append(scopes, scope)
		}
	}
	slices.Sort(scopes)
	for _, scope := range scopes {
		if err := s.Cooldown(ctx, scope, 0); err != nil {
			return err
		}
		if err := s.PublishCooldown(ctx, scope, time.Time{}); err != nil {
			return err
		}
	}
	// The circuit hash is already read on every gateway poll. A separate
	// field distinguishes a manual reset from normal circuit expiry.
	return s.store(ctx, s.healthKey("circuits"), resetPrefix+providerID, strconv.FormatInt(now.UnixMilli(), 10))
}

func parseScoredCooldowns(items []any, now time.Time) (map[string]time.Time, error) {
	if len(items) == 0 {
		return map[string]time.Time{}, nil
	}
	if _, nested := items[0].([]any); nested {
		active := make(map[string]time.Time, len(items))
		for _, entry := range items {
			pair, ok := entry.([]any)
			if !ok || len(pair) != 2 {
				return nil, limits.ErrUnexpectedResponse
			}
			scope, ms, ok := parseScorePair(pair[0], pair[1])
			if !ok {
				return nil, limits.ErrUnexpectedResponse
			}
			if until := time.UnixMilli(ms); until.After(now) {
				active[scope] = until
			}
		}
		return active, nil
	}
	if len(items)%2 != 0 {
		return nil, limits.ErrUnexpectedResponse
	}
	active := make(map[string]time.Time, len(items)/2)
	for i := 0; i < len(items); i += 2 {
		scope, ms, ok := parseScorePair(items[i], items[i+1])
		if !ok {
			return nil, limits.ErrUnexpectedResponse
		}
		if until := time.UnixMilli(ms); until.After(now) {
			active[scope] = until
		}
	}
	return active, nil
}

func parseScorePair(rawScope, rawScore any) (string, int64, bool) {
	scope, ok := rawScope.(string)
	if !ok {
		return "", 0, false
	}
	switch v := rawScore.(type) {
	case int64:
		return scope, v, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", 0, false
		}
		return scope, int64(math.Round(v)), true
	case string:
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
			return scope, ms, true
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", 0, false
		}
		return scope, int64(math.Round(f)), true
	default:
		return "", 0, false
	}
}

func (s *State) Cooling(ctx context.Context, scopes ...string) (bool, error) {
	if len(scopes) == 0 {
		return false, nil
	}
	command := make([]string, 0, 1+len(scopes))
	command = append(command, "EXISTS")
	for _, scope := range scopes {
		command = append(command, s.cooldownKey(scope))
	}
	value, err := s.scripts.Do(ctx, command...)
	if err != nil {
		return false, err
	}
	existing, ok := value.(int64)
	if !ok || existing < 0 {
		return false, limits.ErrUnexpectedResponse
	}
	return existing > 0, nil
}
