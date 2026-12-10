package duplex

import (
	"context"
	"net/http"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/gateway/fault"
)

type CloseError struct {
	Fault  *fault.Error
	Code   websocket.StatusCode
	Reason string
}

func PolicyClose(e *fault.Error, reason string) *CloseError {
	return &CloseError{Fault: e, Code: websocket.StatusPolicyViolation, Reason: reason}
}

func FailClose(client *websocket.Conn, e *CloseError) *fault.Error {
	if e.Code != 0 {
		_ = client.Close(e.Code, e.Reason)
	}
	return e.Fault
}

func CloseNormally(peer Peer) {
	_ = peer.Close(websocket.StatusNormalClosure, "")
}

type SessionHandshake struct {
	OriginForbidden string
	UpgradeRequired string
	UpgradeFailed   string
}

type sessionGate interface {
	Admit(context.Context) bool
	Release(context.Context)
}

func (h SessionHandshake) ServeSession(r *http.Request, gate sessionGate, originAllowed func(*http.Request) bool, refuse func(*fault.Error), serve func()) {
	ctx := r.Context()
	if !gate.Admit(ctx) {
		refuse(fault.Overloaded)
		return
	}
	defer gate.Release(ctx)
	if !originAllowed(r) {
		refuse(fault.PermissionError("origin_forbidden", h.OriginForbidden))
		return
	}
	if !RealtimeUpgrade(r) {
		refuse(fault.InvalidRequest("websocket_upgrade_required", h.UpgradeRequired, nil))
		return
	}
	serve()
}

func (h SessionHandshake) WithClient(w http.ResponseWriter, r *http.Request, refuse func(*fault.Error), run func(*websocket.Conn)) {
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		refuse(fault.ServerError(http.StatusBadRequest, "websocket_upgrade_failed", h.UpgradeFailed))
		return
	}
	defer CloseNormally(client)
	run(client)
}
