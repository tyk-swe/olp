package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

type kimiOutcome struct {
	envelope string
	class    codemode.CooldownClass
	scope    CooldownScope
}

var kimiOutcomes = map[string]kimiOutcome{
	"You've reached your 5-hour usage limit. Your quota will reset when the current 5-hour window ends. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota": {
		envelope: "kimi_quota_five_hour", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"You've reached your weekly (7-day) usage limit. Your quota will reset when the current 7-day window ends. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota": {
		envelope: "kimi_quota_weekly", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"You've reached your monthly usage limit for this billing cycle. Your quota will be refreshed in the next cycle. To continue now, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota": {
		envelope: "kimi_quota_monthly", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"Your credit balance is insufficient. To continue, purchase extra usage or upgrade your plan: https://www.kimi.com/membership/subscription?tab=quota": {
		envelope: "kimi_credit_insufficient", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"Your organization's Extra Usage balance has run out. Please contact your organization admin to add more Extra Usage.": {
		envelope: "kimi_org_extra_usage_exhausted", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"You've reached the Extra Usage limit set for your account by your organization. Please contact your organization admin to increase your limit.": {
		envelope: "kimi_org_extra_usage_limit", class: codemode.CooldownQuota, scope: ScopeCredential,
	},
	"You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again.": {
		envelope: "kimi_concurrent_limit", class: codemode.CooldownConcurrency, scope: ScopeCredential,
	},
	"We're receiving too many requests at the moment. Please wait a moment and try again.": {
		envelope: "kimi_too_many_requests", class: codemode.CooldownRate, scope: ScopeCredential,
	},
	"The engine is currently overloaded, please try again later": {
		envelope: "kimi_engine_overloaded", class: codemode.CooldownCapacity, scope: ScopeModel,
	},
}

var (
	kimiQuotaCodes    = []string{"exceeded_current_quota_error", "insufficient_quota"}
	kimiOverloadCodes = []string{"overloaded_error", "engine_overloaded_error"}
	kimiRateCodes     = []string{"rate_limit_exceeded", "rate_limit_reached_error", "rate_limit_error"}
)

func classifyKimi(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if envelope, ok := extractKimiEnvelope(body); ok {
			var errType, errCode, message string
			if fields, structured := envelope.structuredFields(); structured {
				errType, errCode, message = fields["type"], fields["code"], fields["message"]
			} else if msg, ok := envelope.message(); ok {
				message = msg
			}
			if isAccountDeactivated(errType, errCode, message) {
				return deactivatedClassification("kimi_account_deactivated"), true
			}
		}
		return classifyStandardRevocation(body, "kimi_account_deactivated")
	}
	if status != 429 {
		return Classification{}, false
	}
	envelope, ok := extractKimiEnvelope(body)
	if !ok {
		return Classification{}, false
	}
	retryAt := retryAtFrom(time.Time{}, false, headers, now)
	fields, structured := envelope.structuredFields()
	if structured {
		if code, ok := matchErrorCode(kimiQuotaCodes, fields["code"], fields["type"]); ok {
			return Classification{Class: codemode.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAt, Envelope: "kimi_" + code}, true
		}
		if code, ok := matchErrorCode(kimiOverloadCodes, fields["code"], fields["type"]); ok {
			return Classification{Class: codemode.CooldownCapacity, Scope: ScopeModel, RetryAt: retryAt, Envelope: "kimi_" + code}, true
		}
	}
	if message, ok := envelope.message(); ok {
		if outcome, ok := kimiOutcomes[message]; ok {
			return Classification{Class: outcome.class, Scope: outcome.scope, RetryAt: retryAt, Envelope: outcome.envelope}, true
		}
	}
	if structured {
		if code, ok := matchErrorCode(kimiRateCodes, fields["code"], fields["type"]); ok {
			return Classification{Class: codemode.CooldownRate, Scope: ScopeCredential, RetryAt: retryAt, Envelope: "kimi_" + code}, true
		}
	}
	return Classification{}, false
}

type kimiEnvelope struct {
	isMessagesEnvelope bool
	failure            oif.Value
}

func extractKimiEnvelope(body []byte) (kimiEnvelope, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return kimiEnvelope{}, false
	}
	root := document.Root()
	n := root.Len()
	if n != 1 && n != 2 {
		return kimiEnvelope{}, false
	}
	failure, ok := root.Lookup("error")
	if !ok || failure.Kind() != oif.Object {
		return kimiEnvelope{}, false
	}
	if n == 2 {
		if typ, ok := lookupStringField(root, "type"); !ok || typ != "error" {
			return kimiEnvelope{}, false
		}
	}
	return kimiEnvelope{isMessagesEnvelope: n == 2, failure: failure}, true
}

func (e kimiEnvelope) structuredFields() (map[string]string, bool) {
	fields := make(map[string]string, e.failure.Len())
	for _, member := range e.failure.Members() {
		text, ok := member.Value.Text()
		if !ok {
			return nil, false
		}
		fields[member.Name] = text
	}
	if fields["message"] == "" {
		return nil, false
	}
	if e.isMessagesEnvelope {
		_, hasType := fields["type"]
		return fields, len(fields) == 2 && hasType
	}
	for name := range fields {
		if name != "code" && name != "type" && name != "message" {
			return nil, false
		}
	}
	return fields, true
}

func (e kimiEnvelope) message() (string, bool) {
	msg, ok := lookupStringField(e.failure, "message")
	return msg, ok && msg != ""
}
