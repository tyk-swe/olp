package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type managementRecorder struct {
	*httptest.ResponseRecorder
}

func (managementRecorder) SetReadDeadline(time.Time) error { return nil }

func TestManagementNativeJSONFitsPlaygroundEnvelope(t *testing.T) {
	t.Parallel()
	native := `{"text":"` + strings.Repeat("&", 3<<20) + `"}`
	s := &Server{}
	handler := s.serve(routeOptions{maxBody: 65536, timeout: time.Second}, func(*http.Request) (httpkit.Reply, error) {
		return httpkit.Reply{
			Status:              http.StatusOK,
			Body:                map[string]any{"response": json.RawMessage(native), "response_raw": native},
			DisableHTMLEscaping: true,
		}, nil
	})
	res := managementRecorder{httptest.NewRecorder()}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/playground", nil)
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Header().Get("Content-Type"))
	}
	if size := res.Body.Len(); size > 32<<20 {
		t.Fatalf("management response exceeds the Playground envelope limit: %d bytes", size)
	}
	var response struct {
		Parsed json.RawMessage `json:"response"`
		Raw    string          `json:"response_raw"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if string(response.Parsed) != native || response.Raw != native {
		t.Fatal("management response changed native JSON")
	}
}

func TestConsumeRecentForwardsDigestAndRequiresConsumer(t *testing.T) {
	t.Parallel()
	auth := secrets.NewAuthKey(make([]byte, 32), "installation")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/test", nil)
	req.AddCookie(&http.Cookie{Name: RecentCookie, Value: "recent-token"})
	principal := authz.Principal{SessionID: "session-1"}

	unconfigured := New(Config{Auth: auth})
	if err := unconfigured.ConsumeRecent(req, nil, principal, "mfa_manage", "res-1"); err == nil {
		t.Fatal("unconfigured ConsumeRecent succeeded, want error")
	}

	var gotDigest []byte
	var gotSession, gotPurpose, gotResource string
	sentinel := errors.New("refused")
	configured := New(Config{
		Auth: auth,
		ConsumeRecent: func(_ context.Context, _ pgx.Tx, digest []byte, sessionID, purpose, resource string) error {
			gotDigest, gotSession, gotPurpose, gotResource = digest, sessionID, purpose, resource
			return sentinel
		},
	})
	if err := configured.ConsumeRecent(req, nil, principal, "mfa_manage", "res-1"); !errors.Is(err, sentinel) {
		t.Fatalf("ConsumeRecent err = %v, want %v", err, sentinel)
	}
	wantDigest := auth.Digest(secrets.RecentAuthDigest, "recent-token")
	if !bytes.Equal(gotDigest, wantDigest) || gotSession != "session-1" || gotPurpose != "mfa_manage" || gotResource != "res-1" {
		t.Fatalf("forwarded (%x, %q, %q, %q), want (%x, %q, %q, %q)", gotDigest, gotSession, gotPurpose, gotResource, wantDigest, "session-1", "mfa_manage", "res-1")
	}
}
