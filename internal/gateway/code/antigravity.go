package code

import (
	"errors"
	"io"
	"log/slog"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/panics"
)

type antigravityStateError struct {
	*codemode.Refusal
	completion *wire.Completion
}

func (e *antigravityStateError) Unwrap() error { return e.Refusal }

func antigravityStream(log *slog.Logger, source io.Reader, model string) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		defer panics.Recover(log, "antigravity stream", func(err error) { _ = writer.CloseWithError(err) })
		err := sse.Decode(source, codewire.MaxBody, func(frame sse.Frame) error {
			if frame.Control {
				_, err := writer.Write(frame.Encode())
				return err
			}
			body, err := antigravityResult([]byte(frame.Data))
			if err != nil {
				if refusal, ok := errors.AsType[*codemode.Refusal](err); ok && refusal.Code == "code_upstream_unsupported_state" {
					completion, _ := protocols.Decode(wire.Gemini, wire.Gemini, body, model, "")
					return &antigravityStateError{Refusal: refusal, completion: completion}
				}
				return err
			}
			_, writeErr := writer.Write((sse.Frame{Data: string(body)}).Encode())
			return writeErr
		})
		writer.CloseWithError(err)
	}()
	return reader
}

func antigravityResult(body []byte) ([]byte, error) {
	refused := codemode.Refuse(502, "code_upstream_invalid")
	document, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, refused
	}
	result, found := document.Root().Lookup("response")
	if !found || result.Kind() != oif.Object {
		return nil, refused
	}
	return result.Bytes(), nil
}

func antigravityObservation(completion *wire.Completion, complete bool) codemode.Observation {
	if completion == nil || !complete && !completion.UsageComplete {
		return codemode.Observation{}
	}
	usage := func() codemode.Usage {
		if completion.Usage == nil {
			return codemode.Usage{}
		}
		return codemode.Usage{Total: new(completion.Usage.TotalTokens), Input: new(completion.Usage.InputTokens), Output: new(completion.Usage.OutputTokens), Cached: completion.Usage.CachedInputTokens, Reasoning: completion.Usage.ReasoningTokens}
	}()
	kind := func() string {
		if completion.FinishReason == "length" || completion.Failure != nil {
			return "incomplete"
		}
		return "completed"
	}()
	return codemode.Observation{Terminal: true, Successful: complete && kind == "completed", Usage: usage, Outcome: &codemode.Outcome{Origin: "upstream", Kind: kind, ObservedAt: time.Now().UTC()}}
}
