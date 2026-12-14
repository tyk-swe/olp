package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type remoteRequest struct {
	Command    *protocol.Command
	Fetch      *remoteAttempt
	RevokePool *string
}

type remoteAttempt struct {
	ID, Model, RevisionID, KeyID, RootID string
	Protocol                             code.Protocol
	Body                                 []byte
	Headers                              http.Header
}

func (s *Service) listen(ctx context.Context, c *session) (<-chan struct{}, func(), error) {
	if s.relay == nil {
		return nil, func() {}, nil
	}
	return s.relay.Listen(ctx, c.id, func(ctx context.Context, data []byte) (*http.Response, error) {
		var in remoteRequest
		if json.Unmarshal(data, &in) != nil || s.session(c.runnerID) != c {
			return nil, errOffline
		}
		switch {
		case in.Fetch != nil:
			f := in.Fetch
			attempt := code.Attempt{ID: f.ID, AccountID: c.runnerID, Model: f.Model, APIKeyID: f.KeyID, RouteRevisionID: f.RevisionID}
			return s.fetch(ctx, c, attempt, f.Protocol, f.RootID, f.Headers, f.Body)
		case in.Command != nil:
			result, err := s.command(ctx, c, *in.Command)
			if err != nil {
				return nil, err
			}
			return controlResponse(result)
		case in.RevokePool != nil:
			c.revoke(*in.RevokePool)
			return controlResponse(struct{}{})
		default:
			return nil, errOffline
		}
	})
}

func controlResponse(result any) (*http.Response, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func (s *Service) remoteSession(ctx context.Context, id string) (string, error) {
	var node string
	err := s.pool.QueryRow(ctx, `SELECT session_id::text FROM olp.code_plugin_runners
		WHERE id=$1 AND online_until>now() AND session_id IS NOT NULL`, id).Scan(&node)
	return node, err
}

func (s *Service) remote(ctx context.Context, id string, in remoteRequest) (*http.Response, error) {
	if s.relay == nil {
		return nil, errOffline
	}
	node, err := s.remoteSession(ctx, id)
	if err != nil {
		return nil, errOffline
	}
	data, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return s.relay.Call(ctx, node, data)
}

func (s *Service) remoteCommand(ctx context.Context, id string, cmd protocol.Command) (protocol.Result, error) {
	res, err := s.remote(ctx, id, remoteRequest{Command: &cmd})
	if err != nil {
		return protocol.Result{}, err
	}
	defer func() { _ = res.Body.Close() }()
	var out protocol.Result
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, protocol.MaxResponse)).Decode(&out) != nil {
		return protocol.Result{}, errOffline
	}
	return out, nil
}

func (s *Service) remoteRevoke(ctx context.Context, node, pool string) {
	data, err := json.Marshal(remoteRequest{RevokePool: &pool})
	if err != nil {
		return
	}
	res, err := s.relay.Call(ctx, node, data)
	if err == nil {
		_ = res.Body.Close()
	}
}
