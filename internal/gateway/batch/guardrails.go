package batch

import (
	"bufio"
	"bytes"
	"context"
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

func guardrailActionStrictness(action GuardrailAction) int {
	switch action {
	case GuardrailActionMonitor:
		return 0
	case GuardrailActionRedactLine:
		return 1
	case GuardrailActionDropLine:
		return 2
	case GuardrailActionBlockBatch:
		return 3
	default:
		return -1
	}
}

// WeakerThan reports whether a is strictly less restrictive than floor.
func (a GuardrailAction) WeakerThan(floor GuardrailAction) bool {
	return guardrailActionStrictness(a) < guardrailActionStrictness(floor)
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
	// StartRewrite returns a writer for the changed suffix when out is nil.
	// The caller retains the first prefixBytes of the original stream.
	StartRewrite func(prefixBytes int64) io.Writer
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
		raw, ok, err := batches.ReadBoundedLine(reader)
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

		redactions := summary.RedactedLines
		updated, drop, blocked, err := scanLine(ctx, trimmed, lineNumber, engine, phase, action, opts, &summary)
		if err != nil {
			return summary, err
		}
		if blocked {
			return summary, guardrails.ErrBlocked
		}
		if out == nil && opts.StartRewrite != nil && (drop || summary.RedactedLines != redactions) {
			out = opts.StartRewrite(totalBytes - int64(len(raw)))
			if out == nil {
				return summary, errors.New("missing batch rewrite destination")
			}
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

// DocumentScanResult holds the outcome of evaluating an already-parsed JSONL
// object document through a guardrail engine.
type DocumentScanResult struct {
	Document oif.Document
	Changed  bool
	Dropped  bool
	Blocked  bool
}

// IsGuardrailParseLimitError reports whether err is an oif parser depth or node
// limit error that must fail closed when guardrails are enforced.
func IsGuardrailParseLimitError(err error) bool {
	cause, ok := errors.AsType[*oif.SourceError](err)
	return ok && (cause.Code == "depth_limit" || cause.Code == "node_limit")
}

// ScanDocument evaluates an already-parsed JSONL object document through engine
// for the given phase and action, updating summary in place. When Changed is
// true, Document holds the redacted oif.Document produced by surface.Apply;
// otherwise Document is the original input document.
func ScanDocument(
	ctx context.Context,
	doc oif.Document,
	lineNumber int64,
	engine *guardrails.Engine,
	phase guardrail.Phase,
	action GuardrailAction,
	opts ScanOptions,
	summary *GuardrailSummary,
) (DocumentScanResult, error) {
	customID, pointer := batchPayload(doc, phase == guardrail.Output)
	surface, surfErr := guardrails.NativeSurfaceAt(doc, pointer, phase == guardrail.Output)
	if surfErr != nil {
		// Unrecognized or non-text payload: let pass if monitor, otherwise respect engine unavailability.
		if action == GuardrailActionMonitor {
			return DocumentScanResult{Document: doc}, nil
		}
		unavail, uErr := engine.Unavailable(phase)
		recordTriggers(summary, lineNumber, customID, unavail.Decisions)
		if uErr != nil {
			summary.FlaggedLines++
			switch action {
			case GuardrailActionDropLine:
				summary.DroppedLines++
				return DocumentScanResult{Dropped: true}, nil
			default:
				summary.BlockedLines++
				return DocumentScanResult{Blocked: true}, nil
			}
		}
		return DocumentScanResult{Document: doc}, nil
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
			return DocumentScanResult{Document: doc}, nil
		case GuardrailActionDropLine:
			summary.DroppedLines++
			return DocumentScanResult{Dropped: true}, nil
		case GuardrailActionRedactLine:
			if res.Changed {
				rewritten, applyErr := surface.Apply(res.Segments)
				if applyErr == nil {
					summary.RedactedLines++
					return DocumentScanResult{Document: rewritten, Changed: true}, nil
				}
			}
			// If a blocking rule triggered without redaction spans, redact via
			// dropping or blocking safely instead of leaking unredacted text.
			summary.BlockedLines++
			return DocumentScanResult{Blocked: true}, nil
		default: // block_batch
			summary.BlockedLines++
			return DocumentScanResult{Blocked: true}, nil
		}
	}
	if evalErr != nil {
		return DocumentScanResult{}, evalErr
	}

	if res.Changed {
		switch action {
		case GuardrailActionMonitor:
			return DocumentScanResult{Document: doc}, nil
		case GuardrailActionDropLine:
			summary.DroppedLines++
			return DocumentScanResult{Dropped: true}, nil
		case GuardrailActionBlockBatch:
			summary.BlockedLines++
			return DocumentScanResult{Blocked: true}, nil
		default: // redact_line
			rewritten, applyErr := surface.Apply(res.Segments)
			if applyErr != nil {
				return DocumentScanResult{}, applyErr
			}
			summary.RedactedLines++
			return DocumentScanResult{Document: rewritten, Changed: true}, nil
		}
	}

	if flagged && action == GuardrailActionDropLine {
		summary.DroppedLines++
		return DocumentScanResult{Dropped: true}, nil
	}

	return DocumentScanResult{Document: doc}, nil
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
	doc, parseErr := oif.ParseJSON(line, oif.Limits{AllowDuplicateKeys: true, MaxBytes: batches.MaxLineBytes})
	if parseErr != nil || doc.Root().Kind() != oif.Object {
		// An oversized or too deeply nested envelope must not hide an otherwise
		// inspectable payload behind a parser limit.
		if IsGuardrailParseLimitError(parseErr) && action != GuardrailActionMonitor {
			return nil, false, false, guardrails.ErrSurface
		}
		return line, false, false, nil
	}
	res, err := ScanDocument(ctx, doc, lineNumber, engine, phase, action, opts, summary)
	if err != nil {
		return nil, false, false, err
	}
	if res.Blocked || res.Dropped {
		return nil, res.Dropped, res.Blocked, nil
	}
	if res.Changed {
		return res.Document.Bytes(), false, false, nil
	}
	return line, false, false, nil
}

// batchPayload resolves native payloads and provider-specific batch envelopes
// in precedence order. The empty pointer denotes a top-level native payload.
func batchPayload(doc oif.Document, output bool) (string, string) {
	id := ""
	for _, name := range []string{"custom_id", "key", "recordId"} {
		v, _ := doc.Root().Lookup(name)
		if id, _ = v.Text(); id != "" {
			break
		}
	}
	paths := []string{"/body", "/params", "/request", "/modelInput"}
	if output {
		paths = []string{"/response/body", "/response", "/result/message", "/modelOutput"}
	}
	for _, path := range paths {
		if v, ok := doc.Lookup(path); ok && v.Kind() == oif.Object {
			return id, path
		}
	}
	return id, ""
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

func writeLine(w io.Writer, line []byte) error {
	if _, err := w.Write(line); err != nil {
		return err
	}
	_, err := w.Write([]byte{'\n'})
	return err
}
