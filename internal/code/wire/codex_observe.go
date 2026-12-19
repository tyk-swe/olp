package wire

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type Responses struct {
	allowance bool
}

func NewResponses(observeAllowance bool) *Responses {
	return &Responses{allowance: observeAllowance}
}

func (r *Responses) Event(data []byte) code.Observation {
	return r.strip(ObserveResponses(data, false))
}

func (r *Responses) Unary(body []byte) code.Observation {
	return r.strip(ObserveResponses(body, true))
}

func (*Responses) Finish() (code.Observation, bool) {
	return code.Observation{}, false
}

func (r *Responses) strip(observation code.Observation) code.Observation {
	if !r.allowance {
		observation.Allowance = nil
	}
	return observation
}

func codexWindowNames() [2]string {
	return [2]string{"primary", "secondary"}
}

func ObserveResponses(body []byte, unary bool) code.Observation {
	document, err := oif.ParseJSON(body, oif.Limits{MaxBytes: max(MaxBody, len(body)), AllowDuplicateKeys: true})
	if err != nil {
		return code.Observation{}
	}
	root := document.Root()
	now := time.Now().UTC()
	kind, _ := field(root, "type").Text()
	if kind == "codex.rate_limits" {
		return code.Observation{Allowance: eventAllowance(root, now)}
	}
	if kind == "error" {
		return observeResponsesError(root, body, now)
	}
	if unary && len(root.Members()) == 1 && field(root, "error").Kind() == oif.Object {
		return code.Observation{RejectionBody: RejectionBody(body)}
	}
	terminal := wire.IsTerminalResponseEvent(kind)
	successful := kind == "response.completed"
	outcomeKind := strings.TrimPrefix(kind, "response.")
	if terminal {
		root = field(root, "response")
	}
	if unary {
		terminal, successful, outcomeKind = unaryResponsesOutcome(root)
	}
	if !terminal {
		return code.Observation{}
	}
	id, _ := field(root, "id").Text()
	usage := field(root, "usage")
	u := code.Usage{
		Total:     count(field(usage, "total_tokens")),
		Input:     count(field(usage, "input_tokens")),
		Output:    count(field(usage, "output_tokens")),
		Cached:    count(field(field(usage, "input_tokens_details"), "cached_tokens")),
		Reasoning: count(field(field(usage, "output_tokens_details"), "reasoning_tokens")),
	}
	if u.Validate() != nil {
		u = code.Usage{}
	}
	return code.Observation{
		Terminal:        true,
		Successful:      successful,
		Outcome:         &code.Outcome{Origin: "upstream", Kind: outcomeKind, ObservedAt: now},
		Usage:           u,
		ResponseID:      id,
		AllowanceCharge: AllowanceCharge(usage),
	}
}

func observeResponsesError(root oif.Value, body []byte, now time.Time) code.Observation {
	status, _ := strconv.Atoi(field(root, "status").Raw())
	if status == 0 {
		status, _ = strconv.Atoi(field(root, "status_code").Raw())
	}
	if status < 400 || status > 599 {
		status = 0
	}
	headers := http.Header{}
	for _, member := range field(root, "headers").Members() {
		name, value := member.Name, member.Value
		if text, ok := value.Text(); ok {
			headers.Add(name, text)
		} else if value.Kind() == oif.Number {
			headers.Add(name, value.Raw())
		}
	}
	outcome := &code.Outcome{Origin: "upstream", Kind: "failed", ObservedAt: now}
	if status != 0 {
		outcome.UpstreamStatus = &status
	}
	return code.Observation{
		Terminal:      true,
		Status:        status,
		RetryAfter:    headers.Values("Retry-After"),
		Outcome:       outcome,
		Allowance:     CodexAllowance(headers, now),
		RejectionBody: RejectionBody(body),
	}
}

func unaryResponsesOutcome(root oif.Value) (terminal, successful bool, outcomeKind string) {
	status, _ := field(root, "status").Text()
	terminal = wire.IsTerminalResponseEvent("response." + status)
	successful = status == "completed"
	outcomeKind = status
	object, _ := field(root, "object").Text()
	if object == "response.compaction" && (status == "" || status == "completed") {
		terminal = true
		successful = field(root, "error").Kind() == oif.Absent || field(root, "error").Kind() == oif.Null
		outcomeKind = "failed"
		if successful {
			outcomeKind = "completed"
		}
	}
	return terminal, successful, outcomeKind
}

func CodexAllowance(headers http.Header, now time.Time) *code.Allowance {
	result := &code.Allowance{ObservedAt: now}
	prefixes := map[string]bool{"x-codex": true}
	for name := range headers {
		name = strings.ToLower(name)
		for _, window := range codexWindowNames() {
			if strings.HasPrefix(name, "x-") && strings.HasSuffix(name, "-"+window+"-used-percent") {
				prefixes[strings.TrimSuffix(name, "-"+window+"-used-percent")] = true
			}
		}
	}
	for prefix := range prefixes {
		id, _ := code.NormalizeLimitID(strings.TrimPrefix(prefix, "x-"))
		for _, kind := range codexWindowNames() {
			base := prefix + "-" + kind
			if w := allowanceWindowWithResetAfter(id, kind, singleHeader(headers, base+"-used-percent"), singleHeader(headers, base+"-window-minutes"), singleHeader(headers, base+"-reset-at"), singleHeader(headers, base+"-reset-after-seconds"), now); w != nil && (w.UsedPercent != 0 || w.WindowMinutes != nil && *w.WindowMinutes != 0 || w.ResetsAt != nil) {
				result.Windows = append(result.Windows, *w)
			}
		}
	}
	result.Credits = codexCredits(singleHeader(headers, "x-codex-credits-has-credits"), singleHeader(headers, "x-codex-credits-unlimited"), singleHeader(headers, "x-codex-credits-balance"), now)
	return finishAllowance(result)
}

func singleHeader(headers http.Header, name string) string {
	values := headers.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func allowanceWindow(id, kind, usedText, minutesText, resetText string, now time.Time) *code.AllowanceWindow {
	return allowanceWindowWithResetAfter(id, kind, usedText, minutesText, resetText, "", now)
}

func allowanceWindowWithResetAfter(id, kind, usedText, minutesText, resetText, resetAfterText string, now time.Time) *code.AllowanceWindow {
	used, err := strconv.ParseFloat(usedText, 64)
	if err != nil || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 1<<53-1 {
		return nil
	}
	w := &code.AllowanceWindow{LimitID: id, Window: kind, Unit: code.AllowanceUnitPercent, Evidence: code.AllowanceEvidencePassive, UsedPercent: used, RemainingPercent: max(0, 100-used), ObservedAt: now}
	if minutes, err := strconv.ParseInt(minutesText, 10, 64); err == nil && minutes >= 0 && minutes <= 1<<53-1 {
		w.WindowMinutes = &minutes
	}
	if seconds, err := strconv.ParseInt(resetText, 10, 64); err == nil && seconds > 0 && seconds < 253402300800 {
		reset := time.Unix(seconds, 0).UTC()
		w.ResetsAt = &reset
	} else if afterSeconds, err := strconv.ParseInt(resetAfterText, 10, 64); err == nil && afterSeconds >= 0 && afterSeconds <= 1<<31 {
		reset := now.Add(time.Duration(afterSeconds) * time.Second).UTC()
		w.ResetsAt = &reset
	}
	if w.Validate() != nil {
		return nil
	}
	return w
}

func codexCredits(hasText, unlimitedText, balance string, now time.Time) *code.Credits {
	parse := func(text string) (bool, error) {
		switch strings.ToLower(text) {
		case "true", "1":
			return true, nil
		case "false", "0":
			return false, nil
		default:
			return false, strconv.ErrSyntax
		}
	}
	has, err := parse(hasText)
	if err != nil {
		return nil
	}
	unlimited, err := parse(unlimitedText)
	if err != nil {
		return nil
	}
	c := &code.Credits{HasCredits: has, Unlimited: unlimited, ObservedAt: now}
	if balance = strings.TrimSpace(balance); balance != "" {
		c.Balance = &balance
		if c.Validate() != nil {
			c.Balance = nil
		}
	}
	return c
}

func eventAllowance(root oif.Value, now time.Time) *code.Allowance {
	id, _ := field(root, "metered_limit_name").Text()
	if id == "" {
		id, _ = field(root, "limit_name").Text()
	}
	if id == "" {
		id = "codex"
	}
	limit, _ := code.NormalizeLimitID(id)
	result := &code.Allowance{ObservedAt: now}
	for _, kind := range codexWindowNames() {
		value := field(field(root, "rate_limits"), kind)
		if w := allowanceWindow(limit, kind, field(value, "used_percent").Raw(), field(value, "window_minutes").Raw(), field(value, "reset_at").Raw(), now); w != nil {
			result.Windows = append(result.Windows, *w)
		}
	}
	c := field(root, "credits")
	balance, _ := field(c, "balance").Text()
	result.Credits = codexCredits(field(c, "has_credits").Raw(), field(c, "unlimited").Raw(), balance, now)
	return finishAllowance(result)
}

func finishAllowance(a *code.Allowance) *code.Allowance {
	a.Normalize()
	if len(a.Windows) == 0 && a.Credits == nil || a.Validate() != nil {
		return nil
	}
	return a
}
