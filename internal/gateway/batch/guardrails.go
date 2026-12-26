package batch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

// GuardrailAction controls how violations discovered while streaming a batch
// JSONL file are handled.
type GuardrailAction string

const (
	GuardrailActionBlockBatch GuardrailAction = "block_batch"
	GuardrailActionDropLine   GuardrailAction = "drop_line"
	GuardrailActionRedactLine GuardrailAction = "redact_line"
	GuardrailActionMonitor    GuardrailAction = "monitor"
)

const (
	// MaxSampleTriggers caps the number of sample rule triggers stored in a
	// content-free batch guardrail summary.
	MaxSampleTriggers = 25
	// HeaderBatchGuardrailAction allows callers to request an explicit batch
	// guardrail enforcement action on purpose=batch uploads.
	HeaderBatchGuardrailAction = "X-OLP-Batch-Guardrail-Action"
)

// ParseGuardrailAction validates a configured or caller-supplied batch
// guardrail action string.
func ParseGuardrailAction(raw string) (GuardrailAction, bool) {
	switch GuardrailAction(strings.ToLower(strings.TrimSpace(raw))) {
	case GuardrailActionBlockBatch:
		return GuardrailActionBlockBatch, true
	case GuardrailActionDropLine:
		return GuardrailActionDropLine, true
	case GuardrailActionRedactLine:
		return GuardrailActionRedactLine, true
	case GuardrailActionMonitor:
		return GuardrailActionMonitor, true
	default:
		return "", false
	}
}

// DefaultGuardrailAction derives the default batch guardrail action for a phase
// from the compiled guardrail engine when no explicit override is configured.
func DefaultGuardrailAction(engine *guardrails.Engine, phase guardrail.Phase) GuardrailAction {
	if engine == nil {
		return GuardrailActionMonitor
	}
	if engine.HasAction(phase, guardrail.Block) {
		return GuardrailActionBlockBatch
	}
	if engine.HasAction(phase, guardrail.Redact) || engine.HasAction(phase, guardrail.Mask) {
		return GuardrailActionRedactLine
	}
	return GuardrailActionMonitor
}

// GuardrailTrigger records a single content-free rule trigger on a JSONL line.
// Raw prompt/response payloads and PII are never persisted here.
type GuardrailTrigger struct {
	LineNumber  int64           `json:"line_number"`
	CustomID    string          `json:"custom_id,omitempty"`
	GuardrailID string          `json:"guardrail_id"`
	RevisionID  string          `json:"revision_id"`
	Phase       guardrail.Phase `json:"phase"`
	Outcome     string          `json:"outcome"`
	Categories  []string        `json:"categories,omitempty"`
}

// GuardrailSummary aggregates per-job guardrail scan counters and bounded
// content-free sample triggers.
type GuardrailSummary struct {
	Action         GuardrailAction    `json:"action"`
	Phase          guardrail.Phase    `json:"phase"`
	ScannedLines   int64              `json:"scanned_lines"`
	FlaggedLines   int64              `json:"flagged_lines"`
	BlockedLines   int64              `json:"blocked_lines"`
	DroppedLines   int64              `json:"dropped_lines"`
	RedactedLines  int64              `json:"redacted_lines"`
	SampleTriggers []GuardrailTrigger `json:"sample_triggers,omitempty"`
}

// ScanOptions configures streaming JSONL guardrail evaluation.
type ScanOptions struct {
	RequestID string
	Route     string
	Action    GuardrailAction
	MaxBytes  int64
}

// ScanJSONLInput streams a batch input JSONL file line by line using bounded
// memory (batches.MaxLineBytes), evaluates each record's payload through the
// route guardrail engine via NativeSurface, and writes the resulting JSONL to
// out according to opts.Action.
func ScanJSONLInput(ctx context.Context, in io.Reader, out io.Writer, engine *guardrails.Engine, opts ScanOptions) (GuardrailSummary, error) {
	return scanJSONL(ctx, in, out, engine, guardrail.Input, opts)
}

// ScanJSONLOutput streams a batch output JSONL file line by line using bounded
// memory (batches.MaxLineBytes), evaluates each record's response payload
// through the route guardrail engine via NativeSurface, and writes the
// resulting JSONL to out according to opts.Action.
func ScanJSONLOutput(ctx context.Context, in io.Reader, out io.Writer, engine *guardrails.Engine, opts ScanOptions) (GuardrailSummary, error) {
	return scanJSONL(ctx, in, out, engine, guardrail.Output, opts)
}

func scanJSONL(ctx context.Context, in io.Reader, out io.Writer, engine *guardrails.Engine, phase guardrail.Phase, opts ScanOptions) (GuardrailSummary, error) {
	action := opts.Action
	if action == "" {
		action = DefaultGuardrailAction(engine, phase)
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = batches.MaxBatchBytes
	}
	summary := GuardrailSummary{
		Action: action,
		Phase:  phase,
	}
	if in == nil {
		return summary, errors.New("batch jsonl input stream is nil")
	}

	reader := bufio.NewReaderSize(in, 64<<10)
	var totalBytes, lineNumber int64

	for {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		raw, ok, err := readBoundedLine(reader)
		if err != nil {
			return summary, err
		}
		if !ok {
			break
		}
		totalBytes += int64(len(raw))
		if totalBytes > maxBytes {
			return summary, batches.ErrBatchTooLarge
		}
		lineNumber++
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		summary.ScannedLines++

		if engine == nil || !engine.HasPhase(phase) {
			if out != nil {
				if err := writeLine(out, trimmed); err != nil {
					return summary, err
				}
			}
			continue
		}

		updated, drop, blocked, err := scanLine(ctx, trimmed, lineNumber, engine, phase, action, opts, &summary)
		if err != nil {
			return summary, err
		}
		if blocked {
			return summary, guardrails.ErrBlocked
		}
		if drop {
			continue
		}
		if out != nil {
			if err := writeLine(out, updated); err != nil {
				return summary, err
			}
		}
	}
	return summary, nil
}

func scanLine(
	ctx context.Context,
	line []byte,
	lineNumber int64,
	engine *guardrails.Engine,
	phase guardrail.Phase,
	action GuardrailAction,
	opts ScanOptions,
	summary *GuardrailSummary,
) (outLine []byte, drop bool, blocked bool, err error) {
	customID, pointer, payload, found := extractBatchPayload(line, phase == guardrail.Output)
	if !found {
		return line, false, false, nil
	}

	doc, parseErr := oif.ParseJSON(payload, oif.Limits{AllowDuplicateKeys: true, MaxBytes: batches.MaxLineBytes})
	if parseErr != nil {
		return line, false, false, nil
	}
	surface, surfErr := guardrails.NativeSurface(doc, phase == guardrail.Output)
	if surfErr != nil {
		// Unrecognized or non-text payload: let pass if monitor, otherwise respect engine unavailability.
		if action == GuardrailActionMonitor {
			return line, false, false, nil
		}
		unavail, uErr := engine.Unavailable(phase)
		recordTriggers(summary, lineNumber, customID, unavail.Decisions)
		if uErr != nil {
			summary.FlaggedLines++
			switch action {
			case GuardrailActionDropLine:
				summary.DroppedLines++
				return nil, true, false, nil
			default:
				summary.BlockedLines++
				return nil, false, true, nil
			}
		}
		return line, false, false, nil
	}

	evalReq := guardrails.Evaluation{
		RequestID: opts.RequestID,
		Route:     opts.Route,
		Phase:     phase,
		Segments:  surface.Segments,
	}
	res, evalErr := engine.Evaluate(ctx, evalReq, nil)
	flagged := hasViolation(res.Decisions) || errors.Is(evalErr, guardrails.ErrBlocked)
	if flagged {
		summary.FlaggedLines++
		recordTriggers(summary, lineNumber, customID, res.Decisions)
	}

	if errors.Is(evalErr, guardrails.ErrBlocked) {
		switch action {
		case GuardrailActionMonitor:
			return line, false, false, nil
		case GuardrailActionDropLine:
			summary.DroppedLines++
			return nil, true, false, nil
		case GuardrailActionRedactLine:
			if res.Changed {
				rewritten, applyErr := applyPayloadRewrite(line, pointer, surface, res.Segments)
				if applyErr == nil {
					summary.RedactedLines++
					return rewritten, false, false, nil
				}
			}
			// If a blocking rule triggered without redaction spans, redact via
			// dropping or blocking safely instead of leaking unredacted text.
			summary.BlockedLines++
			return nil, false, true, nil
		default: // block_batch
			summary.BlockedLines++
			return nil, false, true, nil
		}
	}
	if evalErr != nil {
		return nil, false, false, evalErr
	}

	if res.Changed {
		switch action {
		case GuardrailActionMonitor:
			return line, false, false, nil
		case GuardrailActionDropLine:
			summary.DroppedLines++
			return nil, true, false, nil
		case GuardrailActionBlockBatch:
			summary.BlockedLines++
			return nil, false, true, nil
		default: // redact_line
			rewritten, applyErr := applyPayloadRewrite(line, pointer, surface, res.Segments)
			if applyErr != nil {
				return nil, false, false, applyErr
			}
			summary.RedactedLines++
			return rewritten, false, false, nil
		}
	}

	if flagged && action == GuardrailActionDropLine {
		summary.DroppedLines++
		return nil, true, false, nil
	}

	return line, false, false, nil
}

// extractBatchPayload extracts the custom_id and the inner request/response
// JSON payload across OpenAI, Anthropic, Gemini, Vertex, and Bedrock JSONL
// batch schemas.
func extractBatchPayload(line []byte, output bool) (customID string, pointer []string, payload []byte, ok bool) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(line, &envelope); err != nil || envelope == nil {
		return "", nil, nil, false
	}
	for _, key := range []string{"custom_id", "key", "recordId"} {
		if raw, exists := envelope[key]; exists {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				customID = s
				break
			}
		}
	}

	if !output {
		// OpenAI / Together / Mistral: {"custom_id":..., "body": {...}}
		if body, exists := envelope["body"]; exists && isJSONObject(body) {
			return customID, []string{"body"}, body, true
		}
		// Anthropic: {"custom_id":..., "params": {...}}
		if params, exists := envelope["params"]; exists && isJSONObject(params) {
			return customID, []string{"params"}, params, true
		}
		// Gemini / Vertex: {"key":..., "request": {...}}
		if req, exists := envelope["request"]; exists && isJSONObject(req) {
			return customID, []string{"request"}, req, true
		}
		// Bedrock: {"recordId":..., "modelInput": {...}}
		if modelInput, exists := envelope["modelInput"]; exists && isJSONObject(modelInput) {
			return customID, []string{"modelInput"}, modelInput, true
		}
		// Top-level native request object
		return customID, nil, line, true
	}

	// Output schemas:
	// OpenAI / Together / Mistral: {"custom_id":..., "response": {"status_code": 200, "body": {...}}}
	if respRaw, exists := envelope["response"]; exists && isJSONObject(respRaw) {
		var respObj map[string]json.RawMessage
		if json.Unmarshal(respRaw, &respObj) == nil {
			if body, hasBody := respObj["body"]; hasBody && isJSONObject(body) {
				return customID, []string{"response", "body"}, body, true
			}
		}
		// Gemini / Vertex output: {"response": {"candidates": [...]}}
		return customID, []string{"response"}, respRaw, true
	}
	// Anthropic output: {"custom_id":..., "result": {"type": "succeeded", "message": {...}}}
	if resultRaw, exists := envelope["result"]; exists && isJSONObject(resultRaw) {
		var resultObj map[string]json.RawMessage
		if json.Unmarshal(resultRaw, &resultObj) == nil {
			if msg, hasMsg := resultObj["message"]; hasMsg && isJSONObject(msg) {
				return customID, []string{"result", "message"}, msg, true
			}
		}
	}
	// Bedrock output: {"recordId":..., "modelOutput": {...}}
	if modelOutput, exists := envelope["modelOutput"]; exists && isJSONObject(modelOutput) {
		return customID, []string{"modelOutput"}, modelOutput, true
	}
	return customID, nil, line, true
}

func applyPayloadRewrite(line []byte, pointer []string, surface *guardrails.Surface, segments []guardrails.Segment) ([]byte, error) {
	rewrittenDoc, err := surface.Apply(segments)
	if err != nil {
		return nil, err
	}
	rewrittenBytes := rewrittenDoc.Bytes()
	if len(pointer) == 0 {
		return rewrittenBytes, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(line, &root); err != nil {
		return nil, err
	}
	if len(pointer) == 1 {
		root[pointer[0]] = rewrittenBytes
		return json.Marshal(root)
	}
	if len(pointer) == 2 {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(root[pointer[0]], &nested); err != nil {
			return nil, err
		}
		nested[pointer[1]] = rewrittenBytes
		encodedNested, err := json.Marshal(nested)
		if err != nil {
			return nil, err
		}
		root[pointer[0]] = encodedNested
		return json.Marshal(root)
	}
	return rewrittenBytes, nil
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func hasViolation(decisions []guardrail.Evidence) bool {
	return slices.ContainsFunc(decisions, func(d guardrail.Evidence) bool {
		return d.Outcome != guardrail.Passed && d.Outcome != guardrail.Skipped
	})
}

func recordTriggers(summary *GuardrailSummary, lineNumber int64, customID string, decisions []guardrail.Evidence) {
	for _, d := range decisions {
		if d.Outcome == guardrail.Passed || d.Outcome == guardrail.Skipped {
			continue
		}
		if len(summary.SampleTriggers) >= MaxSampleTriggers {
			return
		}
		summary.SampleTriggers = append(summary.SampleTriggers, GuardrailTrigger{
			LineNumber:  lineNumber,
			CustomID:    customID,
			GuardrailID: d.GuardrailID,
			RevisionID:  d.Revision,
			Phase:       d.Phase,
			Outcome:     string(d.Outcome),
			Categories:  slices.Clone(d.Categories),
		})
	}
}

func readBoundedLine(reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > batches.MaxLineBytes+1 {
			return nil, false, batches.ErrLineTooLarge
		}
		line = append(line, part...)
		switch err {
		case nil:
			return line, true, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if len(line) == 0 {
				return nil, false, nil
			}
			if len(bytes.TrimSuffix(line, []byte{'\r'})) > batches.MaxLineBytes {
				return nil, false, batches.ErrLineTooLarge
			}
			return line, true, nil
		default:
			return nil, false, err
		}
	}
}

func writeLine(w io.Writer, line []byte) error {
	if _, err := w.Write(line); err != nil {
		return err
	}
	_, err := w.Write([]byte{'\n'})
	return err
}
