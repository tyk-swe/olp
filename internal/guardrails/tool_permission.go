package guardrails

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

// ToolPermissionConfig evaluates ordered rules against captured function tool
// definitions and calls. The policy entry controls blocking or annotation;
// tools and arguments are never executed or rewritten by this detector.
type toolPermissionConfig struct {
	Rules         []toolPermissionRule `json:"rules,omitempty"`
	DefaultAction string               `json:"default_action,omitempty"`
}

type toolPermissionRule struct {
	ID                   string            `json:"id"`
	ToolName             *string           `json:"tool_name,omitempty"`
	ToolType             *string           `json:"tool_type,omitempty"`
	Decision             string            `json:"decision"`
	AllowedParamPatterns map[string]string `json:"allowed_param_patterns,omitempty"`
}

type compiledToolPermissionRule struct {
	name, kind *regexp.Regexp
	allow      bool
	parameters map[string]*regexp.Regexp
}

type toolPermissionDetector struct {
	rules        []compiledToolPermissionRule
	defaultAllow bool
}

func compileToolPermission(raw json.RawMessage) (detector, error) {
	var config toolPermissionConfig
	if err := DecodeConfig(raw, &config); err != nil {
		return nil, err
	}
	action := strings.ToLower(config.DefaultAction)
	if action == "" {
		action = "deny"
	}
	if (action != "allow" && action != "deny") || len(config.Rules) > 256 {
		return nil, errors.New("invalid tool permission configuration")
	}
	rules := make([]compiledToolPermissionRule, 0, len(config.Rules))
	ids := map[string]bool{}
	for _, rule := range config.Rules {
		if !guardrail.ValidIdentifier(rule.ID) || ids[rule.ID] || len(rule.AllowedParamPatterns) > 64 {
			return nil, errors.New("invalid tool permission rule")
		}
		ids[rule.ID] = true
		compiled, err := compileToolPermissionRule(rule)
		if err != nil {
			return nil, err
		}
		rules = append(rules, compiled)
	}
	return &toolPermissionDetector{rules: rules, defaultAllow: action == "allow"}, nil
}

func compileToolPermissionRule(rule toolPermissionRule) (compiledToolPermissionRule, error) {
	decision := strings.ToLower(rule.Decision)
	if decision != "allow" && decision != "deny" {
		return compiledToolPermissionRule{}, errors.New("invalid tool permission decision")
	}
	var name, kind *regexp.Regexp
	var err error
	if rule.ToolName != nil {
		name, err = toolPermissionPattern(*rule.ToolName)
		if err != nil {
			return compiledToolPermissionRule{}, err
		}
	}
	if rule.ToolType != nil {
		kind, err = toolPermissionPattern(*rule.ToolType)
		if err != nil {
			return compiledToolPermissionRule{}, err
		}
	}
	// In the upstream contract, parameter rules only apply to named tools.
	// Reject an inert constraint rather than silently ignoring it.
	if len(rule.AllowedParamPatterns) > 0 && rule.ToolName == nil {
		return compiledToolPermissionRule{}, errors.New("tool parameter patterns require a tool name")
	}
	parameters := make(map[string]*regexp.Regexp, len(rule.AllowedParamPatterns))
	for path, pattern := range rule.AllowedParamPatterns {
		if path == "" || len(path) > 256 || !utf8.ValidString(path) {
			return compiledToolPermissionRule{}, errors.New("invalid tool parameter path")
		}
		parameters[path], err = toolPermissionPattern(pattern)
		if err != nil {
			return compiledToolPermissionRule{}, err
		}
	}
	return compiledToolPermissionRule{name: name, kind: kind, allow: decision == "allow", parameters: parameters}, nil
}

func toolPermissionPattern(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > 2048 || !utf8.ValidString(pattern) {
		return nil, errors.New("invalid tool permission pattern")
	}
	compiled, err := regexp.Compile(`\A(?:` + pattern + `)\z`)
	if err != nil {
		return nil, errors.New("invalid tool permission pattern")
	}
	return compiled, nil
}

func (*toolPermissionDetector) width() int { return 0 }

func (d *toolPermissionDetector) detect(ctx context.Context, evaluation Evaluation) (Verdict, error) {
	segments, projectionErr := jsonToolSegments(evaluation.Segments)
	if projectionErr != nil {
		return Verdict{}, projectionErr
	}
	for _, segment := range segments {
		if err := ctx.Err(); err != nil {
			return Verdict{}, err
		}
		if segment.Kind != ToolCall && segment.Kind != ToolDefinition {
			continue
		}
		verdict, err := d.evaluateSegment(ctx, segment)
		if err != nil || verdict.Flagged() {
			return verdict, err
		}
	}
	return Verdict{}, nil
}

func (d *toolPermissionDetector) evaluateSegment(ctx context.Context, segment Segment) (Verdict, error) {
	var values map[string][]string
	for _, rule := range d.rules {
		if err := ctx.Err(); err != nil {
			return Verdict{}, err
		}
		if !rule.matchesTool(segment.ToolName) {
			continue
		}
		if segment.Kind != ToolCall || len(rule.parameters) == 0 {
			return flagIf(!rule.allow, "tool.denied"), nil
		}
		parsed, invalid, err := loadToolPermissionValues(ctx, segment.Text, values)
		if err != nil {
			return Verdict{}, err
		}
		if invalid {
			return flagIf(true, "tool.arguments_invalid"), nil
		}
		values = parsed
		if parametersMatch(rule.parameters, values) {
			return flagIf(!rule.allow, "tool.denied"), nil
		}
	}
	return flagIf(!d.defaultAllow, "tool.denied"), nil
}

func loadToolPermissionValues(ctx context.Context, raw string, cached map[string][]string) (map[string][]string, bool, error) {
	if cached != nil {
		return cached, false, nil
	}
	parsed, err := toolPermissionValues(raw)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, false, ctxErr
	}
	if err != nil {
		return nil, true, nil
	}
	return parsed, false, nil
}

// Native captured tools are function tools. Other provider tool types do
// not have a compatible argument surface and cannot match these captures.
func (r compiledToolPermissionRule) matchesTool(toolName string) bool {
	if r.name != nil && !r.name.MatchString(toolName) {
		return false
	}
	return r.kind == nil || r.kind.MatchString("function")
}

func parametersMatch(patterns map[string]*regexp.Regexp, values map[string][]string) bool {
	for path, pattern := range patterns {
		if !allLeavesMatch(values[path], pattern) {
			return false
		}
	}
	return true
}

func allLeavesMatch(leaves []string, pattern *regexp.Regexp) bool {
	if len(leaves) == 0 {
		return false
	}
	for _, leaf := range leaves {
		if !pattern.MatchString(leaf) {
			return false
		}
	}
	return true
}

// Argument paths use the native dotted object/[] array notation. Every leaf
// at a configured path must match, including every item of nested arrays.
func toolPermissionValues(raw string) (map[string][]string, error) {
	if len(raw) > MaxContentBytes {
		return nil, ErrEvaluation
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.UseNumber()
	var value map[string]any
	if decoder.Decode(&value) != nil || len(value) == 0 {
		return nil, ErrEvaluation
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return nil, ErrEvaluation
	}
	result := map[string][]string{}
	count := 0
	var walk func(any, string, int) error
	walk = func(current any, path string, depth int) error {
		if depth > 64 {
			return ErrEvaluation
		}
		switch typed := current.(type) {
		case map[string]any:
			for key, child := range typed {
				// Empty keys and literal separators can alias another structural path.
				if key == "" || strings.ContainsAny(key, ".[]") {
					return ErrEvaluation
				}
				next := key
				if path != "" {
					next = path + "." + key
				}
				if err := walk(child, next, depth+1); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range typed {
				if err := walk(child, path+"[]", depth+1); err != nil {
					return err
				}
			}
		default:
			count++
			if count > MaxFindings {
				return ErrEvaluation
			}
			text := fmt.Sprint(current)
			switch current {
			case nil:
				text = "None"
			case true:
				text = "True"
			case false:
				text = "False"
			}
			result[path] = append(result[path], text)
		}
		return nil
	}
	if err := walk(value, "", 0); err != nil {
		return nil, err
	}
	return result, nil
}
