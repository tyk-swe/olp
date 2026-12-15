package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func (c *session) post(ctx context.Context, path string, input any, h http.Header) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://runner/"+path, body)
	if err != nil {
		return nil, err
	}
	for _, name := range protocol.ForwardHeaders {
		if value := h.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	return c.peer.RoundTrip(req)
}

func (c *session) request(ctx context.Context, path string, input any) (protocol.Snapshot, error) {
	resp, err := c.post(ctx, path, input, nil)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		const detail = "The provider could not complete this step. Check the selected sign-in method and the runner's local requirements."
		if resp.StatusCode == http.StatusBadRequest {
			return protocol.Snapshot{}, &problem.Problem{Status: http.StatusBadRequest, Code: "validation_failed", Field: "runner", Detail: detail}
		}
		return protocol.Snapshot{}, problem.Invalid("runner", detail)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxResponse+1))
	if err != nil || len(data) > protocol.MaxResponse {
		return protocol.Snapshot{}, errOffline
	}
	var result protocol.Snapshot
	if json.Unmarshal(data, &result) != nil || len(result.State) > protocol.MaxState || c.pairing.Placement == protocol.Paired && len(result.State) != 0 {
		return protocol.Snapshot{}, errors.New("invalid runner snapshot")
	}
	return result, nil
}

func (s *Service) initialize(parent context.Context, c *session, in protocol.Initialize) error {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	snap, err := c.request(ctx, "initialize", in)
	if err != nil {
		return err
	}
	return s.checkpoint(ctx, c, snap, "initialize")
}

func (s *Service) Command(ctx context.Context, id string, cmd protocol.Command) (protocol.Result, error) {
	c, node, err := s.online(ctx, id)
	if err != nil {
		return protocol.Result{}, err
	}
	if c == nil {
		return s.remoteCommand(ctx, node, cmd)
	}
	return s.command(ctx, c, cmd)
}

func (s *Service) command(ctx context.Context, c *session, cmd protocol.Command) (protocol.Result, error) {
	if err := c.acquire(ctx); err != nil {
		return protocol.Result{}, err
	}
	if c.pairing.Placement == protocol.Paired && (cmd.Kind == protocol.KindStart || cmd.Kind == protocol.KindAnswer || cmd.Kind == protocol.KindCancel) {
		c.done()
		return protocol.Result{}, problem.Invalid("kind", "Sign in on the paired computer.")
	}
	snap, err := c.request(ctx, "command", cmd)
	if err != nil {
		s.finish(ctx, c)
		return protocol.Result{}, err
	}
	defer c.done()
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.checkpoint(persist, c, snap, cmd.Kind); err != nil {
		_ = c.peer.Close()
		return protocol.Result{}, err
	}
	return snap.Result, nil
}
