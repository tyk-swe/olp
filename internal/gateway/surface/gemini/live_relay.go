package gemini

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
)

type liveRelay struct {
	liveSurface
	x                *kernel.Run
	p                *kernel.Pin
	token            string
	maxBytes         int
	mu               sync.Mutex
	observed         *wire.Usage
	turn             *wire.Usage
	ground           int64
	inFlight         bool
	missingTurnUsage bool
}

func (s liveSurface) relayLive(ctx context.Context, x *kernel.Run, p *kernel.Pin, client, upstream *websocket.Conn, token string, maxBytes int) (*wire.Usage, bool, error) {
	st := &liveRelay{liveSurface: s, x: x, p: p, token: token, maxBytes: maxBytes}
	res := duplex.Run(ctx, duplex.Config{
		Name:                "gemini live relay",
		Log:                 s.kernel.Log,
		Client:              client,
		Upstream:            upstream,
		Sensitive:           x.Accounting.Sensitive(),
		PingInterval:        livePing,
		WriteTimeout:        duplex.FrameWriteTimeout,
		OnClientFrame:       st.onClientFrame,
		OnProviderFrame:     st.onProviderFrame,
		OnProviderDelivered: func() { st.x.Delivered(st.kernel.Entry.Now()) },
		Reauthorize:         st.reauthorize,
		ResolveClose:        st.resolveClose,
	})
	return st.finalize(res)
}

func (st *liveRelay) onClientFrame(kind websocket.MessageType, payload []byte) ([]byte, error) {
	if kind != websocket.MessageText && kind != websocket.MessageBinary {
		return nil, duplex.ErrClientProtocol
	}
	if err := gemini.ValidateLiveClientFrame(payload, st.maxBytes); err != nil {
		return nil, fmt.Errorf("%w: %v", duplex.ErrClientProtocol, err)
	}
	if st.x.Plan.Strict() {
		st.mu.Lock()
		st.inFlight = true
		st.mu.Unlock()
	}
	return payload, nil
}

func (st *liveRelay) onProviderFrame(kind websocket.MessageType, payload []byte) (duplex.FrameAction, error) {
	if kind != websocket.MessageText && kind != websocket.MessageBinary {
		return duplex.FrameAction{}, duplex.ErrProtocol
	}
	out, providerError, err := st.providerPayload(payload)
	if err != nil {
		return duplex.FrameAction{}, err
	}
	var stopErr error
	if st.x.Plan.Strict() && providerError {
		stopErr = duplex.ErrProviderError
	}
	return duplex.FrameAction{Payload: out, StopErr: stopErr}, nil
}

func (st *liveRelay) providerPayload(payload []byte) ([]byte, bool, error) {
	frame, err := gemini.ObserveLiveServerFrame(payload, st.maxBytes)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", duplex.ErrProtocol, err)
	}
	if frame.Kind == "setupComplete" {
		return nil, false, fmt.Errorf("%w: repeated setup completion", duplex.ErrProtocol)
	}
	doc := frame.Source
	var usageValue *wire.Usage
	if u := frame.Usage; u != nil {
		usageValue = gemini.ExtendedUsage(*u.Input, *u.Output, u.Cached, u.Thoughts, u.ToolUse, u.Total)
		geminiLiveModality(usageValue, u)
	}
	out := payload
	if frame.Kind == "error" {
		scrubbed, err := fault.RedactNativeFailureDocument(doc, st.x.Accounting.Sensitive())
		if err != nil {
			return nil, false, fmt.Errorf("%w: provider error could not be redacted", duplex.ErrProtocol)
		}
		out = scrubbed.Bytes()
	}
	if frame.SearchQueries > 0 || (st.x.Plan.Strict() && (frame.Kind == "serverContent" || frame.Kind == "toolCall")) {
		st.mu.Lock()
		st.ground += frame.SearchQueries
		if st.x.Plan.Strict() && (frame.Kind == "serverContent" || frame.Kind == "toolCall") {
			st.inFlight = !frame.TurnComplete
		}
		st.mu.Unlock()
	}
	if usageValue != nil || frame.TurnComplete {
		st.commitTurn(usageValue, frame.TurnComplete)
	}
	return out, frame.Kind == "error", nil
}

func (st *liveRelay) commitTurn(usageValue *wire.Usage, turnComplete bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if usageValue != nil {
		st.turn = usageValue
	}
	if !turnComplete {
		return
	}
	if st.turn == nil {
		st.missingTurnUsage = true
		return
	}
	turn := st.turn
	turn.ToolCalls = gemini.SearchToolCalls(st.ground)
	st.ground = 0
	if st.observed == nil {
		st.observed = turn
		st.turn = nil
		return
	}
	merged := quota.MergeUsage(*st.observed, *turn)
	st.observed = &merged
	if len(turn.ToolCalls) > 0 {
		if st.observed.ToolCalls == nil {
			st.observed.ToolCalls = turn.ToolCalls
		} else {
			for tool, invocations := range turn.ToolCalls {
				st.observed.ToolCalls[tool] = quota.AddBounded(st.observed.ToolCalls[tool], invocations)
			}
			if st.observed.ToolCalls["google_search_prompt"] > 1 {
				st.observed.ToolCalls["google_search_prompt"] = 1
			}
		}
	}
	st.turn = nil
}

func (st *liveRelay) reauthorize(ctx context.Context) (string, error) {
	return st.kernel.Sessions.ReauthorizeDuplexSession(ctx, st.x, st.token, st.p)
}

func (st *liveRelay) resolveClose(first duplex.Result) (websocket.StatusCode, error) {
	st.mu.Lock()
	pending := st.inFlight
	st.mu.Unlock()
	err := first.FirstErr
	code := first.CloseCode
	if code == 0 {
		code = websocket.CloseStatus(err)
	}
	code = duplex.NormalizeCloseCode(code)
	if st.x.Plan.Strict() && first.FromProvider && pending && (code == websocket.StatusNormalClosure || code == websocket.StatusGoingAway) {
		err = fmt.Errorf("%w: %v", duplex.ErrIncomplete, err)
		code = websocket.StatusInternalError
	}
	if st.x.Plan.Strict() && errors.Is(err, duplex.ErrProviderError) {
		code = websocket.StatusInternalError
	}
	return code, err
}

func (st *liveRelay) finalize(res duplex.Result) (*wire.Usage, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.x.Plan.Strict() && !errors.Is(res.FirstErr, context.DeadlineExceeded) {
		if res.ClientFailed && (res.FromProvider || res.SourceClosed && (st.inFlight || res.DeliveryFailed)) {
			return st.observed, false, fmt.Errorf("%w: %v", duplex.ErrClientClosed, res.FirstErr)
		}
	}
	if res.CloseCode == websocket.StatusNormalClosure || res.CloseCode == websocket.StatusGoingAway {
		return st.observed, !st.missingTurnUsage && st.turn == nil && st.ground == 0 && st.observed != nil, nil
	}
	return st.observed, false, res.FirstErr
}

func geminiLiveModality(u *wire.Usage, native *gemini.LiveUsage) {
	if u == nil {
		return
	}
	if audio, image := gemini.UsageDetails(native.PromptDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.AudioInputTokens = &audio
		}
		if image > 0 {
			u.ImageInputTokens = &image
		}
	}
	if audio, image := gemini.UsageDetails(native.CacheDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.CachedAudioInputTokens = &audio
		}
		if image > 0 {
			u.CachedImageInputTokens = &image
		}
	}
	if audio, image := gemini.UsageDetails(native.ResponseDetails); audio > 0 || image > 0 {
		if audio > 0 {
			u.AudioOutputTokens = &audio
		}
		if image > 0 {
			u.ImageOutputTokens = &image
		}
	}
}
