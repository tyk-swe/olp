package openai

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestRetainedFilePurposeAndUploadBounds(t *testing.T) {
	t.Parallel()
	s, file := stagedInput(t, "a\x00b")
	allowed := authority.Authority{Policy: authority.KeyPolicy{AllowProviderState: true}}
	for purpose, operation := range map[string]string{"assistants": "vector_store", "evals": "eval", "fine-tune": "fine_tuning", "user_data": "generation"} {
		r := httptest.NewRequest("POST", "/v1/files", nil)
		key := strings.Repeat("x", 128)
		r.Header.Set("Idempotency-Key", key)
		route := &routing.Route{Operations: []string{operation}}
		op, id, bad := s.validateRetainedUpload(r, allowed, route, file, purpose)
		if bad != nil || op != operation || id != key {
			t.Errorf("purpose %s returned %s %s %v", purpose, op, id, bad)
		}
		if _, _, bad := s.validateRetainedUpload(r, allowed, &routing.Route{}, file, purpose); bad == nil {
			t.Errorf("accepted %s without operation", purpose)
		}
	}
	route := &routing.Route{Operations: []string{"eval"}}
	r := httptest.NewRequest("POST", "/v1/files", nil)
	if _, _, bad := s.validateRetainedUpload(r, authority.Authority{}, route, file, "evals"); bad == nil || bad.Code != "provider_state_forbidden" {
		t.Errorf("state gate %v", bad)
	}
	if _, _, bad := s.validateRetainedUpload(r, allowed, route, &staging.Part{Size: file.Limit + 1}, "evals"); bad == nil {
		t.Error("accepted oversized upload")
	}
	r.Header.Set("Idempotency-Key", strings.Repeat("k", 129))
	if _, _, bad := s.validateRetainedUpload(r, allowed, route, file, "evals"); bad == nil || bad.Code != "invalid_idempotency_key" {
		t.Errorf("key gate %v", bad)
	}
	body, ct, err := s.retainedUploadBody(file, "evals", map[string]string{"tag": "preserved"})
	if err != nil {
		t.Fatal(err)
	}
	sent := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	sent.Header.Set("Content-Type", ct)
	part, h, err := sent.FormFile("file")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = part.Close() }()
	data, err := io.ReadAll(part)
	if err != nil || string(data) != "a\x00b" || h.Filename != file.Filename ||
		h.Header.Get("Content-Type") != file.ContentType || sent.FormValue("purpose") != "evals" ||
		sent.FormValue("tag") != "preserved" {
		t.Fatalf("multipart %s %v", body, err)
	}
	if _, _, err := s.retainedUploadBody(&staging.Part{Handle: file.Handle, Size: file.Size + 1}, "evals", nil); err == nil {
		t.Error("accepted changed file size")
	}
}
