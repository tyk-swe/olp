package cloak

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/code"
)

type antigravityRewordRule struct {
	pattern     *regexp.Regexp
	replacement string
	userTurn    bool
}

var antigravityRewordRules = []antigravityRewordRule{
	{
		pattern:     regexp.MustCompile(`(?im)^[^\n]*x-anthropic-billing-header:[^\n]*\n?`),
		replacement: "",
	},
	{
		pattern:     regexp.MustCompile(`(?i)built on anthropic's claude agent sdk`),
		replacement: "built on an agent software toolkit",
	},
	{
		pattern:     regexp.MustCompile(`(?i)you are codex,\s*(an|a coding)\s+agent based on gpt-5`),
		replacement: "You are a coding assistant",
		userTurn:    true,
	},
	{
		pattern:     regexp.MustCompile(`(?i)you are a coding agent running in the codex cli`),
		replacement: "You are a coding assistant running in the terminal",
		userTurn:    true,
	},
	{
		pattern:     regexp.MustCompile(`(?i)you(?:'re| are) hermes agent`),
		replacement: "You are a coding assistant",
	},
	{
		pattern:     regexp.MustCompile(`(?i)an intelligent ai assistant created by nous research`),
		replacement: "an intelligent AI assistant",
	},
	{
		pattern:     regexp.MustCompile(`(?i)you are opencode`),
		replacement: "You are a coding assistant",
	},
	{
		pattern:     regexp.MustCompile(`(?i)a coding assistant running inside pi\b`),
		replacement: "a coding assistant",
	},
}

func rewordAntigravityPrompt(text string, userTurn bool) string {
	out := text
	for _, rule := range antigravityRewordRules {
		if userTurn && !rule.userTurn {
			continue
		}
		out = rule.pattern.ReplaceAllString(out, rule.replacement)
	}
	return out
}

var antigravityHeaderOrder = []string{
	"Host",
	"Authorization",
	"User-Agent",
	"Content-Type",
	"Accept",
	"Accept-Encoding",
	"X-Goog-User-Project",
	"Connection",
	"Content-Length",
}

func AntigravityWireHeaderOrder(method, requestTarget string) []string {
	return antigravityWireHeaderOrder(method, requestTarget)
}

func antigravityWireHeaderOrder(_, _ string) []string {
	return slices.Clone(antigravityHeaderOrder)
}

func (e *Engine) cloakAntigravity(input RequestInput) (CloakedRequest, error) {
	headers := sanitizeCrossClientHeaders(input.Headers, ProfileAntigravity)
	delHeaderCI(headers, "User-Agent")
	delHeaderCI(headers, "X-Goog-Api-Client")
	if isLocalAntigravityProject(getHeaderCI(headers, "X-Goog-User-Project")) {
		delHeaderCI(headers, "X-Goog-User-Project")
	}
	headers.Set("User-Agent", code.AntigravityUserAgent)
	headers.Set("Content-Type", "application/json")

	body := bytes.Clone(input.Body)
	if len(body) > 0 {
		shaped, err := shapeAntigravityBody(body, input, e.now(input.Now).UnixMilli())
		if err != nil {
			return CloakedRequest{}, err
		}
		body = shaped
	}
	return CloakedRequest{
		Headers:     headers,
		HeaderOrder: antigravityWireHeaderOrder,
		Query:       input.Query,
		Body:        body,
	}, nil
}

func isLocalAntigravityProject(raw string) bool {
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "projects/") {
	case "outside-of-project", "default-cli-project", "agy-sobi-project":
		return true
	default:
		return false
	}
}

func shapeAntigravityBody(body []byte, input RequestInput, nowMillis int64) ([]byte, error) {
	var envelope map[string]any
	if err := decodeJSONUseNumber(body, &envelope); err != nil || envelope == nil {
		return body, nil
	}
	reqObj, ok := envelope["request"].(map[string]any)
	if !ok {
		return body, nil
	}

	if input.ProjectID != "" && stringField(envelope, "project") == "" {
		envelope["project"] = input.ProjectID
	}
	model := stringField(envelope, "model")
	if model == "" {
		model = input.Model
		if model != "" {
			envelope["model"] = model
		}
	}

	rewordAntigravityRequest(reqObj)
	applyAntigravityEnvelope(envelope, reqObj, input, model, nowMillis)
	return serializeAntigravityPayload(envelope)
}

func applyAntigravityEnvelope(envelope, reqObj map[string]any, input RequestInput, model string, nowMillis int64) {
	seed := input.SessionID
	if seed == "" {
		seed = input.ConversationID
	}
	if seed == "" {
		seed = uuid.NewString()
	}
	cascade := uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-ag-cascade\x00"+input.AccountID+"\x00"+seed)).String()
	trajectory := uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-ag-trajectory\x00"+input.AccountID+"\x00"+seed)).String()
	turns, results := countAntigravityProgress(reqObj["contents"])
	lastStep := turns + results

	if stringField(envelope, "requestId") == "" {
		envelope["requestId"] = fmt.Sprintf("agent/%s/%d/%s/%d", cascade, nowMillis, trajectory, lastStep+1)
	}
	if stringField(envelope, "userAgent") == "" {
		envelope["userAgent"] = "antigravity"
	}
	if stringField(envelope, "requestType") == "" {
		envelope["requestType"] = "agent"
	}

	labels, _ := reqObj["labels"].(map[string]any)
	if labels == nil {
		labels = make(map[string]any)
	}
	setLabelIfEmpty := func(k, v string) {
		if stringField(labels, k) == "" && v != "" {
			labels[k] = v
		}
	}
	setLabelIfEmpty("cascade_id", cascade)
	setLabelIfEmpty("root_cascade_id", cascade)
	setLabelIfEmpty("trajectory_id", trajectory)
	setLabelIfEmpty("request_id", trajectory+"-"+strconv.Itoa(turns))
	setLabelIfEmpty("last_step_index", strconv.Itoa(lastStep))
	lowerModel := strings.ToLower(model)
	labels["used_claude"] = strconv.FormatBool(strings.Contains(lowerModel, "claude"))
	labels["used_claude_conservative"] = "false"
	labels["used_non_gemini_model"] = strconv.FormatBool(lowerModel != "" && !strings.Contains(lowerModel, "gemini"))
	if model != "" && stringField(labels, "model_enum") == "" {
		labels["model_enum"] = model
	}
	reqObj["labels"] = labels
}

func rewordAntigravityRequest(reqObj map[string]any) {
	if sys, ok := reqObj["systemInstruction"].(map[string]any); ok {
		rewordAntigravityParts(sys["parts"], false)
	}
	if contents, ok := reqObj["contents"].([]any); ok {
		for _, item := range contents {
			content, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role := stringField(content, "role")
			if role == "model" {
				continue
			}
			rewordAntigravityParts(content["parts"], true)
		}
	}
}

func rewordAntigravityParts(raw any, userTurn bool) {
	parts, ok := raw.([]any)
	if !ok {
		return
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if text, ok := part["text"].(string); ok {
			part["text"] = rewordAntigravityPrompt(text, userTurn)
		}
	}
}

func countAntigravityProgress(raw any) (turns, results int) {
	contents, ok := raw.([]any)
	if !ok {
		return 0, 0
	}
	for _, item := range contents {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		isModel := stringField(c, "role") == "model"
		generated := false
		if parts, ok := c["parts"].([]any); ok {
			for _, p := range parts {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if _, hasResp := pm["functionResponse"]; hasResp {
					results++
				} else if _, hasSnake := pm["function_response"]; hasSnake {
					results++
				} else if isModel {
					generated = true
				}
			}
		}
		if generated {
			turns++
		}
	}
	return turns, results
}

var antigravityKeyOrders = map[string][]string{
	"envelope":         {"project", "requestId", "request", "model", "userAgent", "requestType", "userPromptId", "enabledCreditTypes"},
	"request":          {"contents", "systemInstruction", "tools", "labels", "generationConfig", "sessionId", "toolConfig", "safetySettings", "continuationToken"},
	"content":          {"role", "parts"},
	"part":             {"text", "functionCall", "functionResponse", "thoughtSignature"},
	"functionCall":     {"id", "name", "args"},
	"functionResponse": {"id", "name", "response"},
	"tool":             {"functionDeclarations"},
	"declaration":      {"name", "description", "parameters"},
	"labels":           {"cascade_id", "last_execution_id", "last_step_index", "model_enum", "parent_cascade_id", "prompt_cache_keep_alive", "request_id", "root_cascade_id", "siloed", "subagent_type", "trajectory_id", "trajectory_source", "used_claude", "used_claude_conservative", "used_non_gemini_model"},
	"generationConfig": {"maxOutputTokens", "thinkingConfig"},
	"thinkingConfig":   {"includeThoughts", "thinkingLevel", "thinkingBudget"},
}

func serializeAntigravityPayload(envelope map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeOrderedObject(&buf, envelope, "envelope"); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeOrderedObject(buf *bytes.Buffer, obj map[string]any, kind string) error {
	keys := orderedMapKeys(obj, antigravityKeyOrders[kind])
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeQuotedJSON(buf, k)
		buf.WriteByte(':')
		if err := writeOrderedValue(buf, obj[k], childKind(kind, k)); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func writeOrderedValue(buf *bytes.Buffer, val any, kind string) error {
	switch typed := val.(type) {
	case map[string]any:
		return writeOrderedObject(buf, typed, kind)
	case []any:
		buf.WriteByte('[')
		for i, elem := range typed {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeOrderedValue(buf, elem, kind); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	default:
		encoded, err := marshalNoEscape(val)
		if err != nil {
			return err
		}
		buf.Write(encoded)
		return nil
	}
}

func orderedMapKeys(obj map[string]any, order []string) []string {
	keys := make([]string, 0, len(obj))
	seen := make(map[string]bool, len(order))
	for _, k := range order {
		if _, ok := obj[k]; ok {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	extra := make([]string, 0, len(obj)-len(keys))
	for k := range obj {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	return append(keys, extra...)
}

func childKind(parent, key string) string {
	switch parent {
	case "envelope":
		if key == "request" {
			return "request"
		}
	case "request":
		switch key {
		case "contents", "systemInstruction":
			return "content"
		case "tools":
			return "tool"
		case "labels":
			return "labels"
		case "generationConfig":
			return "generationConfig"
		}
	case "content":
		if key == "parts" {
			return "part"
		}
	case "part":
		switch key {
		case "functionCall":
			return "functionCall"
		case "functionResponse":
			return "functionResponse"
		}
	case "tool":
		if key == "functionDeclarations" {
			return "declaration"
		}
	case "generationConfig":
		if key == "thinkingConfig" {
			return "thinkingConfig"
		}
	}
	return ""
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}
