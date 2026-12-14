package httpwire

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type uniqueInner struct {
	Name string `json:"name"`
}

type uniqueDocument struct {
	Options map[string]string              `json:"options,omitempty"`
	Zone    nullable.Nullable[string]      `json:"zone,omitempty"`
	Inner   nullable.Nullable[uniqueInner] `json:"inner,omitempty"`
	At      time.Time                      `json:"at,omitempty"`
	ID      uuid.UUID                      `json:"id,omitempty"`
}

func decodeUniqueBody(body string) (uniqueDocument, error) {
	request, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	var document uniqueDocument
	err := DecodeUnique(request, &document, 1<<10)
	return document, err
}

func TestDecodeJSONMediaTypes(t *testing.T) {
	t.Parallel()
	const body = `{"zone":"Europe/Berlin","future":true,"at":null}`
	for _, decode := range []struct {
		name string
		run  func(*http.Request, *uniqueDocument) error
	}{
		{"DecodeJSON", func(request *http.Request, document *uniqueDocument) error { return DecodeJSON(request, document) }},
		{"DecodeUnique", func(request *http.Request, document *uniqueDocument) error {
			return DecodeUnique(request, document, 1<<10)
		}},
	} {
		for _, mediaType := range []string{"", "Application/JSON; charset=utf-8", "application/merge-patch+json", "text/json", "text/plain"} {
			t.Run(decode.name+"/"+mediaType, func(t *testing.T) {
				t.Parallel()
				request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
				if mediaType != "" {
					request.Header.Set("Content-Type", mediaType)
				}
				var document uniqueDocument
				if err := decode.run(request, &document); err != nil {
					t.Fatal(err)
				}
				if zone, _ := document.Zone.Get(); zone != "Europe/Berlin" || !document.At.IsZero() {
					t.Fatalf("decoded %+v", document)
				}
			})
		}
		for _, tc := range []struct{ body, field, detail string }{
			{`{"options": "secret"}`, "options", "map[string]string"},
			{`{"options": "secret",}`, "", "byte"},
			{`{"options": {"key":"secret"}} {}`, "", ""},
		} {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body))
			err := decode.run(request, &uniqueDocument{})
			p, ok := errors.AsType[*problem.Problem](err)
			if !ok || p.Status != 400 || p.Code != "invalid_json" || !strings.Contains(p.Detail, tc.detail) || strings.Contains(p.Detail, "secret") {
				t.Fatalf("%s returned %+v for %s", decode.name, p, tc.body)
			}
			if !strings.Contains(p.Detail, tc.field) {
				t.Fatalf("%s omitted the field name in %q", decode.name, p.Detail)
			}
		}
		t.Run(decode.name+"/jsonx rejected", func(t *testing.T) {
			t.Parallel()
			request, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/jsonx")
			var document uniqueDocument
			err := decode.run(request, &document)
			p, ok := errors.AsType[*problem.Problem](err)
			if err == nil || !ok || p.Status != 415 || p.Code != "unsupported_media_type" {
				t.Fatalf("application/jsonx err = %v, want 415 unsupported_media_type", err)
			}
		})
	}
}

func TestDecodeUniqueGeneratedContractShapes(t *testing.T) {
	t.Parallel()
	document, err := decodeUniqueBody(`{"zone":"Europe/Berlin","inner":{"name":"a"},"at":"2026-01-02T03:04:05Z","id":"6f1c1a52-6d1f-4f5c-9a51-0d8f1b5c2e10"}`)
	if err != nil {
		t.Fatalf("contract values: %v", err)
	}
	zone, _ := document.Zone.Get()
	inner, _ := document.Inner.Get()
	if zone != "Europe/Berlin" || inner.Name != "a" || document.At.IsZero() || document.ID == uuid.Nil {
		t.Fatalf("decoded %+v", document)
	}
	cleared, err := decodeUniqueBody(`{"zone":null}`)
	if err != nil || !cleared.Zone.IsNull() {
		t.Fatalf("explicit null: %v %+v", err, cleared)
	}
	relaxed, err := decodeUniqueBody(`{"inner":{"Name":"a","name":"b"},"id":null,"options":null}`)
	nested, _ := relaxed.Inner.Get()
	if err != nil || nested.Name != "b" || relaxed.ID != uuid.Nil || relaxed.Options != nil {
		t.Fatalf("decoded %+v, %v", relaxed, err)
	}
}

func TestDecodeUniqueByteLimit(t *testing.T) {
	t.Parallel()
	const sample = `{"zone":"west","inner":{"\u006eame":"worker"}}`
	for _, tc := range []struct {
		name, body string
		limit      int64
		accepted   bool
	}{
		{"at the byte limit", sample, int64(len(sample)), true},
		{"over the byte limit", sample + " ", int64(len(sample)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			var document uniqueDocument
			err := DecodeUnique(request, &document, tc.limit)
			if tc.accepted {
				zone, _ := document.Zone.Get()
				inner, _ := document.Inner.Get()
				if err != nil || zone != "west" || inner.Name != "worker" {
					t.Fatalf("DecodeUnique = %+v, %v, want zone west and inner name worker", document, err)
				}
				return
			}
			p, ok := errors.AsType[*problem.Problem](err)
			if !ok || p.Status != http.StatusBadRequest || p.Code != "invalid_json" {
				t.Fatalf("DecodeUnique = %v, want 400 invalid_json", err)
			}
			if document.Zone.IsSpecified() || document.Inner.IsSpecified() {
				t.Fatalf("DecodeUnique changed the destination on refusal: %+v", document)
			}
		})
	}
}

func TestNormalizeJSONSortsKeysPreservesNumbersAndRejectsTrailingData(t *testing.T) {
	t.Parallel()
	normalized, err := NormalizeJSON([]byte(" \n { \"b\" : 9007199254740993 , \"a\" : [ 1.0 , true , null ] } \t "))
	if err != nil {
		t.Fatalf("NormalizeJSON returned error: %v", err)
	}
	const want = `{"a":[1.0,true,null],"b":9007199254740993}`
	if string(normalized) != want {
		t.Fatalf("NormalizeJSON = %s, want %s", normalized, want)
	}
	for _, tc := range []struct {
		name     string
		raw      string
		trailing bool
	}{
		{"empty", "", false},
		{"whitespace only", "   \n\t ", false},
		{"malformed", `{"a":`, false},
		{"second object", `{"a":1}{"b":2}`, true},
		{"trailing number", `{"a":1} 42`, true},
		{"trailing null", `{"a":1} null`, true},
		{"trailing comma", `{"a":1},`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NormalizeJSON([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error for %q", tc.raw)
			}
			if tc.trailing && !errors.Is(err, oif.ErrTrailingData) {
				t.Fatalf("got error %v, want ErrTrailingData", err)
			}
		})
	}
}
