package capture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type Include = contract.CapturePolicyInclude

const (
	Input     = contract.CapturePolicyIncludeInput
	Output    = contract.CapturePolicyIncludeOutput
	ToolCalls = contract.CapturePolicyIncludeToolCalls
)

const (
	maxRecord                   = 1 << 20
	fieldMax                    = 65536
	maxSelectors                = 256
	minPolicySize               = 1024
	MinLocalRetentionTTLSeconds = 60
	MaxLocalRetentionTTLSeconds = 2592000
)

var ratioPattern = regexp.MustCompile(`^(0(\.[0-9]{1,9})?|1(\.0{1,9})?)$`)

var inputFields = []string{"messages", "input", "contents", "system", "prompt", "preamble", "message", "chat_history", "suffix", "instructions", "systemInstruction"}

type Redactor struct {
	Name        string          `json:"name"`
	GuardrailID string          `json:"guardrail_id"`
	RevisionID  string          `json:"revision_id"`
	Revision    int64           `json:"revision"`
	Type        guardrails.Kind `json:"type"`
}

type Settings struct {
	ProjectID                *string    `json:"project_id"`
	Route                    *string    `json:"route_slug"`
	SinkID                   string     `json:"sink"`
	SampleRatio              string     `json:"sample_ratio"`
	Include                  []Include  `json:"include"`
	Redact                   []string   `json:"redact"`
	KeyIDs                   []string   `json:"key_ids"`
	EndUsers                 []string   `json:"end_user_digests"`
	MaxBytes                 int        `json:"max_bytes"`
	Enabled                  bool       `json:"enabled"`
	ExpiresAt                *time.Time `json:"expires_at"`
	LocalRetentionEnabled    bool       `json:"local_retention_enabled"`
	LocalRetentionTTLSeconds *int       `json:"local_retention_ttl_seconds"`
}

type Policy struct {
	ID string `json:"id"`
	Settings
	RedactorRevisions []Redactor `json:"redactor_revisions"`
	ETag              string     `json:"etag"`
}

func invalid(message string) error {
	return problem.Invalid("capture_policy", message)
}

func (p Settings) Validate() error {
	if p.ProjectID == nil && p.Route == nil {
		return invalid("scope the policy to a project or a route")
	}
	if !ratioPattern.MatchString(p.SampleRatio) {
		return invalid("sample_ratio must be a decimal from 0 to 1 with at most nine decimal places")
	}
	if len(p.Include) < 1 || len(p.Include) > 3 {
		return invalid("include must contain input, output or tool_calls")
	}
	if !distinct(p.Include, func(i Include) (Include, bool) { return i, i.Valid() }) {
		return invalid("include must contain distinct input, output or tool_calls values")
	}
	if len(p.Redact) > guardrail.MaxEntries {
		return invalid("redact supports at most 128 local detectors")
	}
	if !distinct(p.Redact, func(name string) (string, bool) { return strings.ToLower(name), detectorName(name) }) {
		return invalid("redact must contain distinct detector names of 1 to 100 characters")
	}
	if len(p.KeyIDs) > maxSelectors || len(p.EndUsers) > maxSelectors {
		return invalid("key_ids and end_user_digests support at most 256 values")
	}
	if slices.ContainsFunc(p.KeyIDs, func(id string) bool { return !ids.ValidOrNil(id) }) {
		return invalid("key_ids must contain canonical UUIDs")
	}
	if slices.ContainsFunc(p.EndUsers, func(digest string) bool { return len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" }) {
		return invalid("end_user_digests must contain project-scoped SHA-256 digests")
	}
	if p.MaxBytes < minPolicySize || p.MaxBytes > maxRecord {
		return invalid("max_bytes must be from 1024 to 1048576")
	}
	if p.LocalRetentionEnabled {
		if p.LocalRetentionTTLSeconds == nil || *p.LocalRetentionTTLSeconds < MinLocalRetentionTTLSeconds || *p.LocalRetentionTTLSeconds > MaxLocalRetentionTTLSeconds {
			return invalid("local_retention_ttl_seconds must be from 60 to 2592000 when local_retention_enabled is true")
		}
		if len(p.Redact) == 0 {
			return invalid("local_retention_enabled requires at least one redactor in redact")
		}
	} else if p.LocalRetentionTTLSeconds != nil {
		return invalid("local_retention_ttl_seconds must be null when local_retention_enabled is false")
	}
	return nil
}

func distinct[T any, K comparable](values []T, key func(T) (K, bool)) bool {
	seen := make(map[K]bool, len(values))
	for _, value := range values {
		k, ok := key(value)
		if !ok || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

func detectorName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && utf8.ValidString(name) &&
		utf8.RuneCountInString(name) <= 100 && !strings.ContainsFunc(name, unicode.IsControl)
}

func (p Settings) matches(project, route, key, endUser string) bool {
	return (p.ProjectID == nil || *p.ProjectID == project) && (p.Route == nil || *p.Route == route) &&
		(len(p.KeyIDs) == 0 || slices.Contains(p.KeyIDs, key)) &&
		(len(p.EndUsers) == 0 || slices.Contains(p.EndUsers, endUser))
}

func beforeExpiry(expiresAt *time.Time, now time.Time) bool {
	return expiresAt == nil || now.Before(*expiresAt)
}

func sampled(ratio *big.Rat, policyID, requestID string) bool {
	digest := sha256.Sum256([]byte(policyID + "|" + requestID))
	value := new(big.Int).SetUint64(binary.BigEndian.Uint64(digest[:8]))
	left := new(big.Int).Mul(value, ratio.Denom())
	right := new(big.Int).Lsh(new(big.Int).Set(ratio.Num()), 64)
	return left.Cmp(right) < 0
}

func inputOf(document map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	result := map[string]json.RawMessage{}
	for _, field := range inputFields {
		value := document[field]
		if len(value) == 0 {
			continue
		}
		if field == "messages" || field == "input" || field == "contents" {
			filtered, ok := filterReasoningHistory(field, value)
			if !ok {
				return nil, false
			}
			result[field] = filtered
			continue
		}
		result[field] = slices.Clone(value)
	}
	return result, true
}

func filterReasoningHistory(field string, raw json.RawMessage) (json.RawMessage, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return slices.Clone(raw), true
	}
	changed := false
	out := make([]json.RawMessage, 0, len(items))
	for _, entry := range items {
		next, remove, ok := filterHistoryEntry(field, entry)
		if !ok {
			return nil, false
		}
		if remove {
			changed = true
			continue
		}
		if string(next) != string(entry) {
			changed = true
		}
		out = append(out, next)
	}
	if !changed {
		return slices.Clone(raw), true
	}
	encoded, err := json.Marshal(out)
	return encoded, err == nil
}

func filterHistoryEntry(field string, entry json.RawMessage) (json.RawMessage, bool, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(entry, &object) != nil || object == nil {
		return entry, false, true
	}
	if field == "input" && rawString(object["type"]) == "reasoning" {
		return nil, true, true
	}
	changed := false
	if field == "input" || field == "messages" {
		if rawString(object["role"]) == "assistant" {
			for _, key := range []string{"reasoning_content", "reasoning", "reasoning_details", "encrypted_content", "olp"} {
				if _, ok := object[key]; ok {
					delete(object, key)
					changed = true
				}
			}
			if content, ok := object["content"]; ok {
				next, contentChanged, valid := filterReasoningBlocks(content)
				if !valid {
					return nil, false, false
				}
				if contentChanged {
					object["content"] = next
					changed = true
				}
			}
		}
	}
	if field == "contents" && rawString(object["role"]) == "model" {
		if parts, ok := object["parts"]; ok {
			next, partsChanged, valid := filterGeminiReasoningParts(parts)
			if !valid {
				return nil, false, false
			}
			if partsChanged {
				object["parts"] = next
				changed = true
			}
		}
	}
	if !changed {
		return entry, false, true
	}
	encoded, err := json.Marshal(object)
	return encoded, false, err == nil
}

func rawString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func presentRaw(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null"
}

func arrayObjects(raw json.RawMessage, filter func(map[string]json.RawMessage) (map[string]json.RawMessage, bool)) (json.RawMessage, bool, bool) {
	if !json.Valid(raw) {
		return nil, false, false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw, false, true
	}
	changed := false
	out := make([]json.RawMessage, 0, len(items))
	for _, entry := range items {
		var object map[string]json.RawMessage
		if json.Unmarshal(entry, &object) != nil || object == nil {
			out = append(out, entry)
			continue
		}
		next, remove := filter(object)
		if remove {
			changed = true
			continue
		}
		if next != nil {
			encoded, err := json.Marshal(next)
			if err != nil {
				return nil, false, false
			}
			entry = encoded
			changed = true
		}
		out = append(out, entry)
	}
	if !changed {
		return raw, false, true
	}
	encoded, err := json.Marshal(out)
	return encoded, true, err == nil
}

func filterReasoningBlocks(raw json.RawMessage) (json.RawMessage, bool, bool) {
	return arrayObjects(raw, func(block map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
		kind := rawString(block["type"])
		if kind == "thinking" || kind == "redacted_thinking" || presentRaw(block["reasoningContent"]) {
			return nil, true
		}
		return nil, false
	})
}

func filterGeminiReasoningParts(raw json.RawMessage) (json.RawMessage, bool, bool) {
	return arrayObjects(raw, func(part map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
		thought := false
		_ = json.Unmarshal(part["thought"], &thought)
		if thought {
			return nil, true
		}
		if !presentRaw(part["thoughtSignature"]) && !presentRaw(part["thought_signature"]) {
			return nil, false
		}
		filtered := maps.Clone(part)
		delete(filtered, "thoughtSignature")
		delete(filtered, "thought_signature")
		if len(filtered) == 0 || len(filtered) == 1 && string(filtered["text"]) == `""` {
			return nil, true
		}
		return filtered, false
	})
}

func objectKey(requestID string) string {
	return "captures/" + strings.ReplaceAll(requestID, "-", "") + ".jsonl"
}
