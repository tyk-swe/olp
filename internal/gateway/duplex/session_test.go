package duplex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/gateway/fault"
)

func TestSessionHandshakeWithClientSubprotocols(t *testing.T) {
	t.Parallel()

	t.Run("echoes configured subprotocol in 101 response", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()

		var serverSubprotocol string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := SessionHandshake{
				UpgradeFailed: "upgrade failed",
				Subprotocols:  []string{"realtime"},
			}
			h.WithClient(w, r, func(e *fault.Error) {
				t.Errorf("unexpected refuse: %v", e)
			}, func(client *websocket.Conn) {
				serverSubprotocol = client.Subprotocol()
			})
		}))
		defer server.Close()

		conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{
			Subprotocols: []string{"realtime", "openai-beta.realtime-v1"},
		})
		if err != nil {
			t.Fatalf("websocket.Dial() error = %v", err)
		}
		defer func() { _ = conn.CloseNow() }()

		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
		}
		if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "realtime" {
			t.Fatalf("Sec-WebSocket-Protocol header = %q, want %q", got, "realtime")
		}
		if got := conn.Subprotocol(); got != "realtime" {
			t.Fatalf("client conn.Subprotocol() = %q, want %q", got, "realtime")
		}
		// Wait for server handler to finish normal close so serverSubprotocol is populated.
		_, _, _ = conn.Read(ctx)
		if serverSubprotocol != "realtime" {
			t.Fatalf("server conn.Subprotocol() = %q, want %q", serverSubprotocol, "realtime")
		}
	})

	t.Run("omits subprotocol header when Subprotocols is unset", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := SessionHandshake{UpgradeFailed: "upgrade failed"}
			h.WithClient(w, r, func(e *fault.Error) {
				t.Errorf("unexpected refuse: %v", e)
			}, func(*websocket.Conn) {})
		}))
		defer server.Close()

		conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatalf("websocket.Dial() error = %v", err)
		}
		defer func() { _ = conn.CloseNow() }()

		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusSwitchingProtocols)
		}
		if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "" {
			t.Fatalf("Sec-WebSocket-Protocol header = %q, want empty", got)
		}
	})

	t.Run("calls refuse when upgrade fails", func(t *testing.T) {
		t.Parallel()
		var refused *fault.Error
		h := SessionHandshake{UpgradeFailed: "upgrade failed"}
		req := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		rec := httptest.NewRecorder()
		h.WithClient(rec, req, func(e *fault.Error) {
			refused = e
		}, func(*websocket.Conn) {
			t.Error("run should not be called when upgrade fails")
		})
		if refused == nil || refused.Code != "websocket_upgrade_failed" {
			t.Fatalf("refused = %v, want websocket_upgrade_failed", refused)
		}
	})
}
