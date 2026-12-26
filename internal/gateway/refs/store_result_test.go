package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/resources"
)

func assertJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("unmarshal got %s: %v", got, err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		t.Fatalf("unmarshal want %s: %v", want, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("JSON mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func makeTestResponse(svc *Service, kind, localID string, prev *resources.Resource) *Response {
	r := &Response{
		service: svc,
		spec: ResponseSpec{
			Identity: resources.NativeIdentity{Kind: kind, RouteSlug: "team-route"},
			Previous: prev,
		},
	}
	r.bindFn = func(_ context.Context, upstream, _ string, _ oif.Value, _ *events.AttemptFact) error {
		r.upstreamID = upstream
		r.localID = localID
		return nil
	}
	return r
}

func makeRefsPayload(size int, extra string) []byte {
	padding := ""
	if size > 0 {
		padding = strings.Repeat("x", size)
	}
	return fmt.Appendf(nil, `{"id":"resp_up_1","object":"response","status":"completed","model":"team-route",%s"output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, extra, padding)
}

func TestResponseReuseRequiresBothModels(t *testing.T) {
	t.Parallel()
	r := Response{requestedModel: "team/a", spec: ResponseSpec{Model: "gpt-a"}}
	for _, tc := range []struct {
		slug, pattern, metadata string
		match                   bool
	}{
		{"team/a", "gpt-a", `{"upstream_model":"gpt-a"}`, true},
		{"team/*", "gpt-a", `{"upstream_model":"gpt-a","public_model":"team/a"}`, true},
		{"team/*", "gpt-a", `{"upstream_model":"gpt-a","public_model":"team/b"}`, false},
		{"team/*", "gpt-*", `{"upstream_model":"gpt-b","public_model":"team/a"}`, false},
		{"team/*", "gpt-*", `{"upstream_model":"gpt-a"}`, true},
		{"team/*", "gpt-a", `{"upstream_model":"gpt-a"}`, false},
	} {
		r.spec.TargetPattern = tc.pattern
		if got := r.matchesModel(&resources.Resource{RouteSlug: tc.slug, Metadata: []byte(tc.metadata)}); got != tc.match {
			t.Errorf("route %q target %q metadata %s: matched=%v", tc.slug, tc.pattern, tc.metadata, got)
		}
	}
}

func TestResponseStoreReusesDocumentAndFallsBack(t *testing.T) {
	t.Parallel()
	svc := &Service{maxResponseBytes: 1 << 20}

	for _, tc := range []struct {
		name    string
		kind    string
		localID string
	}{
		{"non_strict", resources.KindResponse, "response_local_1"},
		{"strict", resources.KindStrictResponse, "strict_response_local_1"},
	} {
		t.Run(tc.name+"/reuses valid document without reparsing body", func(t *testing.T) {
			t.Parallel()
			raw := makeRefsPayload(128, "")
			doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			r := makeTestResponse(svc, tc.kind, tc.localID, nil)
			// Pass invalid raw bytes alongside a valid document; Store must not re-parse body.
			out, outDoc, faultErr := r.Store(t.Context(), []byte("{invalid"), doc, &events.AttemptFact{})
			if faultErr != nil {
				t.Fatalf("Store failed: %+v", faultErr)
			}
			if !outDoc.Valid() || outDoc.Raw() != string(out) {
				t.Fatalf("expected valid returned document matching output bytes")
			}
			idVal, ok := outDoc.Root().Lookup("id")
			if gotID, valid := idVal.Text(); !ok || !valid || gotID != tc.localID {
				t.Fatalf("got id=%q, want %q", gotID, tc.localID)
			}
		})

		t.Run(tc.name+"/falls back to ParseJSON when document is unset", func(t *testing.T) {
			t.Parallel()
			raw := makeRefsPayload(128, "")
			r := makeTestResponse(svc, tc.kind, tc.localID, nil)
			out, outDoc, faultErr := r.Store(t.Context(), raw, oif.Document{}, &events.AttemptFact{})
			if faultErr != nil {
				t.Fatalf("Store fallback failed: %+v", faultErr)
			}
			if !outDoc.Valid() || outDoc.Raw() != string(out) {
				t.Fatalf("expected valid returned document matching output bytes")
			}
			idVal, ok := outDoc.Root().Lookup("id")
			if gotID, valid := idVal.Text(); !ok || !valid || gotID != tc.localID {
				t.Fatalf("got id=%q, want %q", gotID, tc.localID)
			}
		})

		t.Run(tc.name+"/enforces maxResponseBytes on carried document", func(t *testing.T) {
			t.Parallel()
			smallSvc := &Service{maxResponseBytes: 64}
			raw := makeRefsPayload(128, "")
			doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			r := makeTestResponse(smallSvc, tc.kind, tc.localID, nil)
			_, _, faultErr := r.Store(t.Context(), raw, doc, &events.AttemptFact{})
			if faultErr == nil || faultErr.Code != "upstream_error" {
				t.Fatalf("expected malformedResponse fault for oversized doc, got %+v", faultErr)
			}
		})
	}
}

func TestResponseStoreNonStrictMatchesRewriteIDAndMapPrevious(t *testing.T) {
	t.Parallel()
	svc := &Service{maxResponseBytes: 1 << 20}
	pin := &resources.Resource{ID: "response_prior_local", UpstreamID: "resp_prior_up"}

	for _, tc := range []struct {
		name  string
		extra string
		pin   *resources.Resource
	}{
		{"no_previous", "", nil},
		{"null_previous", `"previous_response_id":null,`, nil},
		{"empty_previous", `"previous_response_id":"",`, nil},
		{"mapped_previous", `"previous_response_id":"resp_prior_up",`, pin},
		{"unmapped_previous_to_null", `"previous_response_id":"resp_unknown_up",`, pin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := makeRefsPayload(32, tc.extra)
			doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			r := makeTestResponse(svc, resources.KindResponse, "response_local_1", tc.pin)
			got, gotDoc, faultErr := r.Store(t.Context(), raw, doc, &events.AttemptFact{})
			if faultErr != nil {
				t.Fatalf("Store failed: %+v", faultErr)
			}
			if !gotDoc.Valid() || gotDoc.Raw() != string(got) {
				t.Fatalf("returned document does not match bytes")
			}

			// Reference output from legacy RewriteID + MapPreviousResponse.
			want, err := RewriteID(raw, "id", "response_local_1")
			if err != nil {
				t.Fatal(err)
			}
			want, err = svc.MapPreviousResponse(t.Context(), want, r.spec.Identity, tc.pin)
			if err != nil {
				t.Fatal(err)
			}
			assertJSONEqual(t, got, want)
		})
	}
}

func TestMapResultAndProjectBody(t *testing.T) {
	t.Parallel()
	svc := &Service{maxResponseBytes: 1 << 20}
	identity := resources.NativeIdentity{Kind: resources.KindResponse, RouteSlug: "team-route"}

	t.Run("MapResult reuses valid document without reparsing body", func(t *testing.T) {
		t.Parallel()
		raw := makeRefsPayload(128, "")
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		sentinel := []byte("{invalid")
		out, outDoc, err := svc.MapResult(t.Context(), nil, identity, sentinel, doc, true)
		if err != nil {
			t.Fatalf("MapResult failed: %v", err)
		}
		if string(out) != string(sentinel) || !outDoc.Valid() || outDoc.Raw() != doc.Raw() {
			t.Fatalf("expected unchanged body and carried document")
		}
	})

	t.Run("MapResult rewrites reference on carried document", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`{"id":"resp_1","conversation":"up_conv_1","output":[]}`)
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		bindings := &Bindings{bound: map[string]*resources.Resource{
			"conversation\x00up_conv_1": {ID: "conv_local_1"},
		}}
		out, outDoc, err := svc.MapResult(t.Context(), bindings, identity, []byte("{invalid"), doc, true)
		if err != nil {
			t.Fatalf("MapResult failed: %v", err)
		}
		if !outDoc.Valid() || outDoc.Raw() != string(out) {
			t.Fatalf("expected updated document matching output bytes")
		}
		if !strings.Contains(string(out), `"conv_local_1"`) {
			t.Fatalf("expected conversation id to be mapped, got %s", out)
		}
	})

	t.Run("MapResult enforces maxResponseBytes on carried document", func(t *testing.T) {
		t.Parallel()
		smallSvc := &Service{maxResponseBytes: 32}
		raw := makeRefsPayload(128, "")
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = smallSvc.MapResult(t.Context(), nil, identity, raw, doc, true)
		var srcErr *oif.SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "byte_limit" {
			t.Fatalf("expected byte_limit SourceError, got %v", err)
		}
	})

	t.Run("ProjectBody fast-path, byte-limit, and unicode-escaped markers", func(t *testing.T) {
		t.Parallel()
		resolve := func(kind, upstream string) (string, error) {
			return kind + ":" + upstream, nil
		}
		// Plain response without candidates skips parsing.
		plain := []byte(`{"id":"resp_1","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}`)
		got, err := ProjectBody(plain, oif.Limits{MaxBytes: 1 << 16}, resolve, false)
		if err != nil || string(got) != string(plain) {
			t.Fatalf("plain ProjectBody = %q, %v", got, err)
		}
		// Byte-limit is enforced before fast-path skip.
		_, err = ProjectBody(plain, oif.Limits{MaxBytes: 16}, resolve, false)
		var srcErr *oif.SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "byte_limit" {
			t.Fatalf("expected byte_limit SourceError, got %v", err)
		}
		// Escaped reference marker triggers parsing and projection.
		escaped := []byte(`{"id":"resp_1","convers\u0061tion":"up_c"}`)
		got, err = ProjectBody(escaped, oif.Limits{MaxBytes: 1 << 16}, resolve, false)
		if err != nil || !strings.Contains(string(got), `"conversation:up_c"`) {
			t.Fatalf("escaped conversation was not projected: %q, err=%v", got, err)
		}
		// Escaped container call is still rejected when provider state is disallowed.
		escapedContainer := []byte(`{"output":[{"type":"code_interpreter_\u0063all"}]}`)
		if _, err := ProjectBody(escapedContainer, oif.Limits{MaxBytes: 1 << 16}, resolve, false); !errors.Is(err, resources.ErrContract) {
			t.Fatalf("expected ErrContract for escaped code_interpreter_call, got %v", err)
		}
	})
}

func BenchmarkResponseStoreAndMapResult(b *testing.B) {
	svc := &Service{maxResponseBytes: 1 << 20}
	pin := &resources.Resource{ID: "response_prior_local", UpstreamID: "resp_prior_up"}
	identity := resources.NativeIdentity{Kind: resources.KindResponse, RouteSlug: "team-route"}
	resolve := func(kind, upstream string) (string, error) { return kind + ":" + upstream, nil }

	for _, size := range []int{4 << 10, 64 << 10} {
		raw := makeRefsPayload(size, `"previous_response_id":"resp_prior_up",`)
		doc, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("%dKiB/Store/carried_doc", size>>10), func(b *testing.B) {
			r := makeTestResponse(svc, resources.KindResponse, "response_local_1", pin)
			fact := &events.AttemptFact{}
			b.ReportAllocs()
			for b.Loop() {
				if _, _, faultErr := r.Store(b.Context(), raw, doc, fact); faultErr != nil {
					b.Fatal(faultErr)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKiB/Store/bytes_only", size>>10), func(b *testing.B) {
			r := makeTestResponse(svc, resources.KindResponse, "response_local_1", pin)
			fact := &events.AttemptFact{}
			b.ReportAllocs()
			for b.Loop() {
				if _, _, faultErr := r.Store(b.Context(), raw, oif.Document{}, fact); faultErr != nil {
					b.Fatal(faultErr)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKiB/MapResult/carried_doc", size>>10), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := svc.MapResult(b.Context(), nil, identity, raw, doc, true); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKiB/MapResult/bytes_only", size>>10), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := svc.MapResult(b.Context(), nil, identity, raw, oif.Document{}, true); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%dKiB/ProjectBody/plain_fast_path", size>>10), func(b *testing.B) {
			limits := oif.Limits{MaxBytes: 1 << 20}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := ProjectBody(raw, limits, resolve, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
