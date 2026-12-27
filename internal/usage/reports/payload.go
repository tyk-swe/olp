package reports

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
)

// RequestPayload holds the non-expired locally retained redacted payload for a
// single request from olp.request_captured_payloads.
type RequestPayload struct {
	RequestID  string          `json:"request_id"`
	PolicyID   *string         `json:"policy_id"`
	Input      json.RawMessage `json:"input"`
	Output     *string         `json:"output"`
	ToolCalls  json.RawMessage `json:"tool_calls"`
	ByteSize   int32           `json:"byte_size"`
	CapturedAt time.Time       `json:"captured_at"`
	ExpiresAt  time.Time       `json:"expires_at"`
}

// ReadRequestPayload fetches a non-expired locally retained redacted payload
// for requestID. Expired or missing rows return pgx.ErrNoRows.
func ReadRequestPayload(ctx context.Context, q database.Queryer, requestID string) (RequestPayload, error) {
	var p RequestPayload
	var inputRaw []byte
	var toolCallsRaw []byte
	err := q.QueryRow(ctx, `SELECT request_id::text, policy_id::text, input, output, tool_calls, byte_size, captured_at, expires_at
		FROM olp.request_captured_payloads
		WHERE request_id = $1 AND expires_at > now()`, requestID).
		Scan(&p.RequestID, &p.PolicyID, &inputRaw, &p.Output, &toolCallsRaw, &p.ByteSize, &p.CapturedAt, &p.ExpiresAt)
	if err != nil {
		return RequestPayload{}, err
	}
	if len(inputRaw) > 0 {
		p.Input = json.RawMessage(inputRaw)
	}
	if len(toolCallsRaw) > 0 {
		p.ToolCalls = json.RawMessage(toolCallsRaw)
	}
	p.CapturedAt = p.CapturedAt.UTC()
	p.ExpiresAt = p.ExpiresAt.UTC()
	return p, nil
}
