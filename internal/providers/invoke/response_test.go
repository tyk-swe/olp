package invoke

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestResponseReaderBoundsUnaryBodies(t *testing.T) {
	reader := NewResponseReader(connectors.Config{}, wire.Chat, false, 8192, 2)
	if result, err := reader.Read(&http.Response{Body: io.NopCloser(strings.NewReader(`{}`))}); err != nil || string(result.Body) != `{}` {
		t.Fatalf("exact body limit refused: %+v %v", result, err)
	}
	if _, err := reader.Read(&http.Response{Body: io.NopCloser(strings.NewReader(`{} `))}); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized body accepted: %v", err)
	}
}

func TestResponseReaderValidateStreamTolerance(t *testing.T) {
	reader := NewResponseReader(connectors.Config{}, wire.Chat, true, 8192, 8192)
	for _, ct := range []string{"", "text/plain", "text/plain; charset=utf-8", "text/event-stream; charset=utf-8"} {
		if err := reader.ValidateStream(http.Header{"Content-Type": []string{ct}}); err != nil {
			t.Errorf("ValidateStream(%q) rejected: %v", ct, err)
		}
	}
	if err := reader.ValidateStream(http.Header{"Content-Type": []string{"application/json"}}); err == nil {
		t.Fatal("ValidateStream accepted application/json")
	}
}
