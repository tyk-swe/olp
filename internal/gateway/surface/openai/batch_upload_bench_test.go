package openai

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/routing"
)

func buildGuardedBatchFixture(lineCount int, model string) string {
	var buf strings.Builder
	buf.Grow(lineCount * 220)
	for i := range lineCount {
		fmt.Fprintf(&buf, `{"custom_id":"req-%05d","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[{"role":"user","content":"Summarize item %05d cleanly."}]}}`+"\n", i, model, i)
	}
	return buf.String()
}

func stageBenchForm(b *testing.B, spool *staging.Spool, body string) (*staging.Form, uploadFields) {
	b.Helper()
	limit := max(int64(64<<10), int64(len(body))+1024)
	artifact, err := spool.Put(b.Context(), staging.Upload{
		Filename:      "batch.jsonl",
		ContentType:   "application/jsonl",
		MaximumLength: limit,
		Body:          strings.NewReader(body),
	})
	if err != nil {
		b.Fatal(err)
	}
	part := staging.Part{
		Handle:      artifact.Handle,
		Digest:      artifact.Digest,
		Filename:    "batch.jsonl",
		ContentType: artifact.ContentType,
		Size:        artifact.ContentLength,
		Limit:       limit,
	}
	form := staging.FormOf([]staging.Field{
		{Name: "purpose", Value: staging.Text("batch")},
		{Name: "file", Value: part},
	}, false)
	fields, e := readUploadFields(form)
	if e != nil {
		b.Fatalf("readUploadFields failed: %+v", e)
	}
	return form, fields
}

func BenchmarkGuardedBatchUpload(b *testing.B) {
	for _, lines := range []int{10000, 50000} {
		for _, mode := range []string{"openai_non_strict", "strict_native"} {
			b.Run(fmt.Sprintf("%s_%d", mode, lines), func(b *testing.B) {
				fidelity := routing.FidelityTransformed
				action := guardrail.Redact
				if mode == "strict_native" {
					fidelity = routing.FidelityStrict
					action = guardrail.Block
				}
				h := newBatchUploadHarness(b, fidelity, action)
				spool, err := staging.NewSpool(b.TempDir(), 64<<20, h.surface.kernel.Log)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = spool.Close() })
				h.spool = spool
				h.surface.spool = spool
				h.surface.lineDigest = func(id string) ([]byte, bool) { return []byte(id), true }
				payload := buildGuardedBatchFixture(lines, "gpt-4o")
				_, fields := stageBenchForm(b, h.spool, payload)
				defer h.surface.unstage(fields.file, "bench cleanup")

				req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
				req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
				x := h.entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
				h.entry.BindAuthority(x, h.auth)
				route := h.route
				x.Plan.Leg.BindRoute(&route, "")

				engine := x.Snapshot().GuardrailEngine(route.Slug, h.auth.ID)
				guardrailAction, e := resolveBatchGuardrailAction(req, engine, guardrail.Input)
				if e != nil {
					b.Fatalf("resolveBatchGuardrailAction: %+v", e)
				}

				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					prepared, e := h.surface.prepareBatchUpload(b.Context(), x, &route, h.pin, connectors.BatchOpenAI, fields, engine, guardrailAction)
					if e != nil {
						b.Fatalf("prepareBatchUpload: %+v", e)
					}
					if prepared.sending.file != fields.file {
						h.surface.unstage(prepared.sending.file, "bench processed cleanup")
					}
				}
			})
		}
	}
}
