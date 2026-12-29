package evals

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	return compileGraders(graders).evaluate(ctx, defaultRoute, input, output, expected, judge)
}

// Compiled once per run, then shared read-only by its item workers.
type compiledGrader struct {
	cfg     GraderConfig
	pattern *regexp.Regexp
	schema  *jsonschema.Schema
	failure string
}
type compiledGraders []compiledGrader

func compileGraders(configs []GraderConfig) compiledGraders {
	graders := make(compiledGraders, len(configs))
	for i, cfg := range configs {
		g := &graders[i]
		g.cfg = cfg
		var err error
		switch cfg.Type {
		case GraderRegex:
			if cfg.Pattern != "" {
				g.pattern, err = regexp.Compile(cfg.Pattern)
				if err != nil {
					g.failure = "Invalid regex pattern: " + err.Error()
				}
			}
		case GraderJSONSchema:
			g.schema, err = compileEvalJSONSchema(cfg.Schema)
			if err != nil {
				g.failure = err.Error()
			}
		}
	}
	return graders
}

func (graders compiledGraders) evaluate(ctx context.Context, defaultRoute, input, output, expected string, judge JudgeFunc) ([]GraderResult, bool) {
	results := make([]GraderResult, 0, len(graders))
	allPassed := true
	for _, g := range graders {
		res := g.evaluate(ctx, defaultRoute, input, output, expected, judge)
		if !res.Passed {
			allPassed = false
		}
		results = append(results, res)
	}
	return results, allPassed
}

func (g compiledGrader) evaluate(ctx context.Context, defaultRoute, input, output, expected string, judge JudgeFunc) GraderResult {
	cfg := g.cfg
	if g.failure != "" {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Reason: g.failure}
	}
	switch cfg.Type {
	case GraderExactMatch:
		return gradeExactMatch(cfg, output, expected)
	case GraderSubstring:
		return gradeSubstring(cfg, output, expected)
	case GraderRegex:
		return gradeRegex(cfg, g.pattern, output, expected)
	case GraderJSONSchema:
		return gradeJSONSchema(cfg, g.schema, output)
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

func gradeRegex(cfg GraderConfig, re *regexp.Regexp, output, expected string) GraderResult {
	if re == nil {
		// With no configured pattern the expected value varies per item.
		if expected == "" {
			return GraderResult{Name: cfg.Name, Type: cfg.Type, Reason: "Regex pattern is empty."}
		}
		var err error
		re, err = regexp.Compile(expected)
		if err != nil {
			return GraderResult{Name: cfg.Name, Type: cfg.Type, Reason: "Invalid regex pattern: " + err.Error()}
		}
	}
	if re.MatchString(output) {
		return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: true, Score: 1, Reason: "Output matched regex pattern."}
	}
	return GraderResult{Name: cfg.Name, Type: cfg.Type, Passed: false, Score: 0, Reason: "Output did not match regex pattern."}
}

type noExternalSchemas struct{}

func (noExternalSchemas) Load(string) (any, error) {
	return nil, errors.New("external schema references are disabled")
}

// Use the same restricted compiler for request validation and stored runs.
// Never surface loader errors, which can contain filesystem paths.
func compileEvalJSONSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	const uri = "https://olp.invalid/eval-schema"
	if len(raw) == 0 || len(raw) > 64<<10 {
		return nil, errors.New("Invalid schema JSON: supply a schema of at most 64 KiB")
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("Invalid schema JSON: malformed document")
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(noExternalSchemas{})
	if compiler.AddResource(uri, doc) != nil {
		return nil, errors.New("Failed to register JSON schema: invalid document")
	}
	schema, err := compiler.Compile(uri)
	if err != nil {
		return nil, errors.New("Failed to compile JSON schema: invalid schema or external reference")
	}
	return schema, nil
}

func gradeJSONSchema(cfg GraderConfig, compiled *jsonschema.Schema, output string) GraderResult {
	cleaned := stripMarkdownCodeFence(strings.TrimSpace(output))
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(cleaned))
	if err != nil {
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
