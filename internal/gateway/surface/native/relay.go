package native

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	duplexrelay "github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

func (s surface) duplexDial(ctx context.Context, x *kernel.Run, p *kernel.Pin, template *duplex.Template) (kernel.DuplexPeer, *fault.Error) {
	switch template.Transport() {
	case duplex.TransportBedrockBidi:
		return s.dialBedrockDuplex(ctx, x, p)
	case duplex.TransportWebSocket:
		endpoint, err := p.Provider.Connector().DuplexURL(p.Model)
		if err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The duplex profile cannot address this model.")
		}
		if err := duplexrelay.ValidateWebSocketEndpoint(s.kernel.Egress, endpoint); err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The duplex provider address is not permitted.")
		}
		dialCtx, cancel := context.WithCancel(ctx)
		dialTimer := time.AfterFunc(p.Timeout(), cancel)
		conn, e := s.kernel.Sessions.RealtimeDial(dialCtx, x, p, endpoint)
		dialTimer.Stop()
		cancel()
		if e != nil {
			return nil, e
		}
		limit := s.kernel.Entry.Config.MaxEventBytes
		if limit <= 0 {
			limit = 1 << 20
		}
		conn.SetReadLimit(limit)
		return conn, nil
	}
	return nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The duplex transport is unavailable.")
}

const (
	duplexPing = 30 * time.Second
)

type duplexRelay struct {
	surface
	x         *kernel.Run
	p         *kernel.Pin
	token     string
	observer  *duplex.Observer
	transport duplex.Transport
	maxBytes  int
}

func (s surface) relayNativeDuplex(ctx context.Context, x *kernel.Run, p *kernel.Pin, client, upstream kernel.DuplexPeer, token string, observer *duplex.Observer, transport duplex.Transport, maxBytes int) (*wire.Usage, bool, error) {
	st := &duplexRelay{surface: s, x: x, p: p, token: token, observer: observer, transport: transport, maxBytes: maxBytes}
	res := duplexrelay.Run(ctx, duplexrelay.Config{
		Name:                "duplex relay",
		Log:                 s.kernel.Log,
		Client:              client,
		Upstream:            upstream,
		Sensitive:           x.Accounting.Sensitive(),
		PingInterval:        duplexPing,
		WriteTimeout:        duplexrelay.FrameWriteTimeout,
		OnClientFrame:       st.onClientFrame,
		OnProviderFrame:     st.onProviderFrame,
		OnProviderDelivered: func() { st.x.Delivered(st.kernel.Entry.Now()) },
		Reauthorize:         st.reauthorize,
		ResolveClose:        st.resolveClose,
	})
	return st.finalize(res)
}

func (st *duplexRelay) onClientFrame(kind websocket.MessageType, payload []byte) ([]byte, error) {
	if kind != websocket.MessageText && kind != websocket.MessageBinary {
		return nil, duplexrelay.ErrClientProtocol
	}
	if err := st.observer.ClientFrame(payload); err != nil {
		return nil, fmt.Errorf("%w: %v", duplexrelay.ErrClientProtocol, err)
	}
	return payload, nil
}

func (st *duplexRelay) onProviderFrame(kind websocket.MessageType, payload []byte) (duplexrelay.FrameAction, error) {
	if kind != websocket.MessageText && kind != websocket.MessageBinary {
		return duplexrelay.FrameAction{}, duplexrelay.ErrProtocol
	}
	frame, err := st.observer.ServerFrame(payload)
	if err != nil {
		return duplexrelay.FrameAction{}, fmt.Errorf("%w: %v", duplexrelay.ErrProtocol, err)
	}
	if !frame.ProviderError {
		return duplexrelay.FrameAction{Payload: payload}, nil
	}
	doc, parseErr := oif.ParseJSON(payload, oif.Limits{MaxBytes: st.maxBytes, AllowDuplicateKeys: true})
	if parseErr != nil {
		return duplexrelay.FrameAction{}, fmt.Errorf("%w: provider error could not be parsed", duplexrelay.ErrProtocol)
	}
	scrubbed, redactErr := fault.RedactNativeFailureDocument(doc, st.x.Accounting.Sensitive())
	if redactErr != nil {
		return duplexrelay.FrameAction{}, fmt.Errorf("%w: provider error could not be redacted", duplexrelay.ErrProtocol)
	}
	return duplexrelay.FrameAction{Payload: scrubbed.Bytes(), StopErr: duplexrelay.ErrProviderError}, nil
}

func (st *duplexRelay) reauthorize(ctx context.Context) (string, error) {
	return st.kernel.Sessions.ReauthorizeDuplexSession(ctx, st.x, st.token, st.p)
}

func (st *duplexRelay) resolveClose(first duplexrelay.Result) (websocket.StatusCode, error) {
	err := first.FirstErr
	code := first.CloseCode
	if code == 0 {
		code = websocket.CloseStatus(err)
	}
	code = duplexrelay.NormalizeCloseCode(code)
	if st.transport == duplex.TransportBedrockBidi && !first.ClientFailed && st.observer.PendingResponse() && (code == websocket.StatusNormalClosure || code == websocket.StatusGoingAway) {
		err = fmt.Errorf("%w: %v", duplexrelay.ErrIncomplete, err)
		code = websocket.StatusInternalError
	}
	if errors.Is(err, duplexrelay.ErrProviderError) {
		code = websocket.StatusInternalError
	}
	return code, err
}

func (st *duplexRelay) finalize(res duplexrelay.Result) (*wire.Usage, bool, error) {
	if st.transport == duplex.TransportBedrockBidi && res.ClientFailed && !errors.Is(res.FirstErr, context.Canceled) && !errors.Is(res.FirstErr, context.DeadlineExceeded) && (st.observer.PendingResponse() || res.DeliveryFailed) {
		return st.observer.Usage(), false, fmt.Errorf("%w: %v", duplexrelay.ErrClientClosed, res.FirstErr)
	}
	if res.CloseCode == websocket.StatusNormalClosure || res.CloseCode == websocket.StatusGoingAway {
		return st.observer.Usage(), st.observer.Complete(), nil
	}
	return st.observer.Usage(), false, res.FirstErr
}
