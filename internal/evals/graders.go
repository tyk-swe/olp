package evals

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// JudgeFunc runs a model-based rubric evaluation against a gateway route.
type JudgeFunc func(ctx context.Context, routeSlug, systemPrompt, userPrompt string) (string, error)

// EvaluateGraders scores a model output against all configured graders.
// It returns each grader's individual result and true iff every grader passed.
func EvaluateGraders(ctx context.Context, graders []GraderConfig, defaultRoute, input, output, expected string, judge JudgeFunc) ([]GraderResult, bool) {
	results := make([]GraderResult, 0, len(graders))
	allPassed := true
	for _, cfg := range graders {
		res := evaluateSingleGrader(ctx, cfg, defaultRoute, input, output, expected, judge)
		if !res.Passed {
			allPassed = false
		}
		results = append(results, res)
	}
	return results, allPassed
}

func evaluateSingleGrader(ctx context.Context, cfg GraderConfig, defaultRoute, input, output, expected string, judge JudgeFunc) GraderResult {
	switch cfg.Type {
	case GraderExactMatch:
		return gradeExactMatch(cfg, output, expected)
	case GraderSubstring:
		return gradeSubstring(cfg, output, expected)
	case GraderRegex:
		return gradeRegex(cfg, output, expected)
	case GraderJSONSchema:
		return gradeJSONSchema(cfg, output)
	case GraderLLMRubric:
		return gradeLLMRubric(ctx, cfg, defaultRoute, input, output, expected, judge)
	default:
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: fmt.Sprintf("unsupported grader type %q", cfg.Type)}
	}
}

func gradeExactMatch(cfg GraderConfig, output, expected string) GraderResult {
	target := cmp.Or(cfg.Value, expected)
	actual := output
	trim := cfg.TrimWhitespace == nil || *cfg.TrimWhitespace
	if trim {
		target = strings.TrimSpace(target)
		actual = strings.TrimSpace(actual)
	}
	caseSensitive := cfg.CaseSensitive == nil || *cfg.CaseSensitive
	var matched bool
	if caseSensitive {
		matched = actual == target
	} else {
		matched = strings.EqualFold(actual, target)
	}
	if matched {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Output matched expected value."}
	}
	return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Output did not exactly match expected value."}
}

func gradeSubstring(cfg GraderConfig, output, expected string) GraderResult {
	needle := cmp.Or(cfg.Value, expected)
	haystack := output
	if cfg.CaseSensitive != nil && !*cfg.CaseSensitive {
		needle = strings.ToLower(needle)
		haystack = strings.ToLower(haystack)
	}
	if needle == "" {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Empty target substring matched."}
	}
	if strings.Contains(haystack, needle) {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Expected substring found in output."}
	}
	return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Expected substring not found in output."}
}

func gradeRegex(cfg GraderConfig, output, expected string) GraderResult {
	pattern := cmp.Or(cfg.Pattern, expected)
	if pattern == "" {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Regex pattern is empty."}
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Invalid regex pattern: " + err.Error()}
	}
	if re.MatchString(output) {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Output matched regex pattern."}
	}
	return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Output did not match regex pattern."}
}

func gradeJSONSchema(cfg GraderConfig, output string) GraderResult {
	var schemaDoc any
	if err := json.Unmarshal(cfg.Schema, &schemaDoc); err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Invalid schema JSON: " + err.Error()}
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("schema.json", schemaDoc); err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Failed to register JSON schema: " + err.Error()}
	}
	compiled, err := compiler.Compile("schema.json")
	if err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Failed to compile JSON schema: " + err.Error()}
	}
	cleaned := stripMarkdownCodeFence(strings.TrimSpace(output))
	var instance any
	if err := json.Unmarshal([]byte(cleaned), &instance); err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Output is not valid JSON: " + err.Error()}
	}
	if err := compiled.Validate(instance); err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "JSON schema validation failed: " + err.Error()}
	}
	return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Output satisfied JSON schema."}
}

func gradeLLMRubric(ctx context.Context, cfg GraderConfig, defaultRoute, input, output, expected string, judge JudgeFunc) GraderResult {
	if judge == nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Model-based rubric judge is unavailable."}
	}
	route := cmp.Or(strings.TrimSpace(cfg.JudgeRoute), defaultRoute)
	systemPrompt := `You are an evaluation judge. Grade the candidate output strictly against the rubric. Respond ONLY with a JSON object: {"pass": boolean, "score": number between 0 and 1, "reason": string}.`
	var userPrompt strings.Builder
	userPrompt.WriteString("Rubric:\n")
	userPrompt.WriteString(cfg.Rubric)
	if input != "" {
		userPrompt.WriteString("\n\nInput:\n")
		userPrompt.WriteString(input)
	}
	if expected != "" {
		userPrompt.WriteString("\n\nExpected Output:\n")
		userPrompt.WriteString(expected)
	}
	userPrompt.WriteString("\n\nCandidate Output:\n")
	userPrompt.WriteString(output)

	raw, err := judge(ctx, route, systemPrompt, userPrompt.String())
	if err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Rubric judge failed: " + err.Error()}
	}
	cleaned := stripMarkdownCodeFence(strings.TrimSpace(raw))
	var verdict struct {
		Pass   bool    `json:"pass"`
		Score  float64 `json:"score"`
		Reason string  `json:"reason"`
	}
	if err := json.Unmarshal([]byte(cleaned), &verdict); err != nil {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Judge returned unparseable verdict."}
	}
	score := verdict.Score
	if score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	if verdict.Pass && score == 0 {
		score = 1
	}
	return GraderResult{
		Name:   cfg.Name,
		Type:   cfg.Type,
		Passed: verdict.Pass,
		Score:  score,
		Reason: strings.TrimSpace(verdict.Reason),
	}
}

func stripMarkdownCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 3 {
		return s
	}
	end := len(lines) - 1
	for end > 0 && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	if strings.HasPrefix(strings.TrimSpace(lines[end]), "```") {
		return strings.TrimSpace(strings.Join(lines[1:end], "\n"))
	}
	return s
}
