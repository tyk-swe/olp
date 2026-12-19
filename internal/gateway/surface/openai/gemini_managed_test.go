package openai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

func TestManagedUploadFinalization(t *testing.T) {
	t.Parallel()
	const payload = "line one\nline two\n"
	for _, tc := range []struct {
		name, status, body string
		valid              bool
	}{
		{"final", "final", `{"file":{"name":"files/native"}}`, true},
		{"still active", "active", `{"file":{"name":"files/native"}}`, false},
		{"wrong resource", "final", `{"file":{"name":"batches/native"}}`, false},
		{"nested path", "final", `{"file":{"name":"files/nested/name"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, part := stagedInput(t, payload)
			h := newPinnedProviderWithHandler(t, kernel.Options{}, s.spool, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload || r.ContentLength != part.Size ||
					r.Header.Get("X-Goog-Upload-Command") != "upload, finalize" || r.Header.Get("X-Goog-Upload-Offset") != "0" {
					t.Errorf("chunk %q %v %v", body, r.Header, err)
				}
				w.Header().Set("X-Goog-Upload-Status", tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			w := httptest.NewRecorder()
			x := h.surface.kernel.Entry.SessionCall(w, httptest.NewRequest("POST", "/v1/files", nil), wire.File, "unary")
			got, bad := h.surface.finishGeminiUpload(t.Context(), x, h.pin, part, h.pin.Provider.Endpoint)
			if tc.valid {
				if bad != nil || got.upstreamID != "files/native" || string(got.body) != tc.body {
					t.Fatalf("upload %s %v", got.body, bad)
				}
				return
			}
			if bad == nil || bad.Status != 502 || got.upstreamID != "" {
				t.Fatalf("unexpected acceptance %s %v", got.upstreamID, bad)
			}
		})
	}
}

func TestManagedUploadRejectsForeignSession(t *testing.T) {
	t.Parallel()
	s, part := stagedInput(t, "fixture\n")
	h := newPinnedProviderWithHandler(t, kernel.Options{}, s.spool, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start struct {
			File struct {
				DisplayName string `json:"display_name"`
			}
		}
		if json.NewDecoder(r.Body).Decode(&start) != nil || start.File.DisplayName != part.Filename ||
			r.Header.Get("X-Goog-Upload-Command") != "start" || r.Header.Get("X-Goog-Upload-Header-Content-Length") != strconv.FormatInt(part.Size, 10) {
			t.Errorf("unexpected upload start %+v %v", start, r.Header)
		}
		w.Header().Set("X-Goog-Upload-URL", "https://other.invalid/upload")
	}))
	h.pin.Provider.Kind, h.pin.Provider.ProfileID = "gemini", "gemini-generation"
	w := httptest.NewRecorder()
	x := h.surface.kernel.Entry.SessionCall(w, httptest.NewRequest("POST", "/v1/files", nil), wire.File, "unary")
	session, bad := h.surface.startGeminiUpload(t.Context(), x, h.pin, part)
	if session != "" || bad == nil || bad.Status != 502 || x.Accounting.LastAttemptFact() == nil || x.Accounting.LastAttemptFact().Status != 200 {
		t.Fatalf("session %q refusal %v attempt %+v", session, bad, x.Accounting.LastAttemptFact())
	}
}
