package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

type stagedDownloadWriter struct {
	*httptest.ResponseRecorder
	deadlineErr        error
	writeErr           error
	deadlineCalls      int
	headersAtDeadline  bool
	partialBeforeError string
}

func (w *stagedDownloadWriter) SetWriteDeadline(time.Time) error {
	w.deadlineCalls++
	h := w.Header()
	w.headersAtDeadline = h.Get("Content-Length") != "" || h.Get("Content-Type") != "" || h.Get("Content-Disposition") != "" || h.Get("X-OLP-Content-SHA256") != ""
	return w.deadlineErr
}

func (w *stagedDownloadWriter) Write(p []byte) (int, error) {
	if w.writeErr == nil {
		return w.ResponseRecorder.Write(p)
	}
	if w.partialBeforeError != "" {
		n, _ := w.ResponseRecorder.Write([]byte(w.partialBeforeError))
		w.partialBeforeError = ""
		return n, w.writeErr
	}
	return 0, w.writeErr
}

func TestDeliverStagedResponseClassifiesStageFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		body       io.Reader
		nilSpool   bool
		closeSpool bool
		wantStatus int
		wantCode   string
	}{
		{"body exceeds limit", strings.NewReader("0123456789"), false, false, http.StatusBadGateway, "upstream_response_too_large"},
		{"upstream read failure", iotest.ErrReader(errors.New("reset")), false, false, http.StatusBadGateway, "media_content_unavailable"},
		{"nil spool", strings.NewReader("ok"), true, false, http.StatusServiceUnavailable, "media_content_unavailable"},
		{"closed spool", strings.NewReader("ok"), false, true, http.StatusServiceUnavailable, "media_content_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var spool *staging.Spool
			if !tc.nilSpool {
				s, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				if tc.closeSpool {
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
				}
				spool = s
			}
			k, x, resp := kernel.StagedResponseFixture(t, 4, &http.Response{Header: http.Header{}, Body: io.NopCloser(tc.body)})
			w := &stagedDownloadWriter{ResponseRecorder: httptest.NewRecorder()}
			failure := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Log: k.Services.Log}, nil, nil).DeliverStagedResponse(t.Context(), w, x, resp, resourcehttp.StagedDownload{
				Spool:    spool,
				Filename: "file-content",
				Label:    "file",
			})
			if failure == nil || failure.Status != tc.wantStatus || failure.Code != tc.wantCode {
				t.Fatalf("failure = %+v, want status %d code %q", failure, tc.wantStatus, tc.wantCode)
			}
			if w.deadlineCalls != 0 || w.Header().Get("Content-Length") != "" {
				t.Fatalf("unexpected write setup on stage failure: deadlineCalls=%d headers=%v", w.deadlineCalls, w.Header())
			}
		})
	}
}

func TestDeliverStagedResponseSetsWriteDeadlineBeforeDownloadHeaders(t *testing.T) {
	t.Parallel()
	t.Run("deadline failure leaves download headers unset", func(t *testing.T) {
		t.Parallel()

		spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = spool.Close() })
		k, x, resp := kernel.StagedResponseFixture(t, 1024, &http.Response{Header: http.Header{"Content-Type": {"text/plain"}}, Body: io.NopCloser(strings.NewReader("payload"))})
		w := &stagedDownloadWriter{ResponseRecorder: httptest.NewRecorder(), deadlineErr: io.ErrClosedPipe}
		failure := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Log: k.Services.Log}, nil, nil).DeliverStagedResponse(t.Context(), w, x, resp, resourcehttp.StagedDownload{
			Spool:    spool,
			Filename: "file-content",
			Label:    "file",
			ExtraHeaders: func(header http.Header, artifact *staging.Artifact) {
				header.Set("X-OLP-Content-SHA256", artifact.Digest)
			},
		})
		if failure == nil || failure.Status != http.StatusInternalServerError || failure.Code != "internal_error" {
			t.Fatalf("failure = %+v, want 500 internal_error", failure)
		}
		if failure.Message != "The file response could not be bounded." {
			t.Fatalf("message = %q, want file-labeled message", failure.Message)
		}
		if w.headersAtDeadline {
			t.Fatal("download headers were set before SetWriteDeadline")
		}
		for _, name := range []string{"Content-Length", "Content-Type", "Content-Disposition", "Content-Security-Policy", "X-OLP-Content-SHA256"} {
			if got := w.Header().Get(name); got != "" {
				t.Errorf("header %s = %q after deadline failure, want empty", name, got)
			}
		}
	})

	t.Run("success transforms, bounds before headers, delivers, and cleans up spool", func(t *testing.T) {
		t.Parallel()

		spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = spool.Close() })
		k, x, resp := kernel.StagedResponseFixture(t, 1024, &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader("raw-bytes"))})
		var rawHandle, transformedHandle staging.Handle
		w := &stagedDownloadWriter{ResponseRecorder: httptest.NewRecorder()}
		failure := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Log: k.Services.Log}, nil, nil).DeliverStagedResponse(t.Context(), w, x, resp, resourcehttp.StagedDownload{
			Spool:              spool,
			Filename:           "file-content",
			DefaultContentType: "application/jsonl",
			Label:              "file",
			Transform: func(ctx context.Context, raw *staging.Artifact) (*staging.Artifact, *fault.Error) {
				rawHandle = raw.Handle
				out, putErr := spool.Put(ctx, staging.Upload{
					Filename:      "translated",
					ContentType:   "application/jsonl",
					MaximumLength: 1024,
					Body:          strings.NewReader("translated-line\n"),
				})
				if putErr != nil {
					t.Fatal(putErr)
				}
				transformedHandle = out.Handle
				return out, nil
			},
			ExtraHeaders: func(header http.Header, artifact *staging.Artifact) {
				header.Set("X-OLP-Content-SHA256", artifact.Digest)
			},
		})
		if failure != nil {
			t.Fatalf("unexpected failure: %+v", failure)
		}
		if w.deadlineCalls != 1 || w.headersAtDeadline {
			t.Fatalf("deadlineCalls=%d headersAtDeadline=%v, want 1 and false", w.deadlineCalls, w.headersAtDeadline)
		}
		if w.Code != http.StatusOK || w.Body.String() != "translated-line\n" {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "application/jsonl" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := w.Header().Get("Content-Length"); got != fmt.Sprint(len("translated-line\n")) {
			t.Errorf("Content-Length = %q", got)
		}
		if got := w.Header().Get("X-OLP-Content-SHA256"); got == "" {
			t.Error("X-OLP-Content-SHA256 was not set")
		}
		if _, err := spool.Open(rawHandle); !errors.Is(err, staging.ErrNotFound) {
			t.Errorf("raw handle still openable: %v", err)
		}
		if _, err := spool.Open(transformedHandle); !errors.Is(err, staging.ErrNotFound) {
			t.Errorf("transformed handle still openable: %v", err)
		}
		if fact := resp.Exchange.Fact(); fact.Class != kernel.ClassSuccess || !fact.Committed {
			t.Errorf("attempt fact = %+v, want committed success", fact)
		}
	})

	t.Run("delivery failure reports configured label", func(t *testing.T) {
		t.Parallel()

		spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = spool.Close() })
		k, x, resp := kernel.StagedResponseFixture(t, 1024, &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader("payload"))})
		w := &stagedDownloadWriter{ResponseRecorder: httptest.NewRecorder(), writeErr: io.ErrClosedPipe, partialBeforeError: "pay"}
		failure := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Log: k.Services.Log}, nil, nil).DeliverStagedResponse(t.Context(), w, x, resp, resourcehttp.StagedDownload{
			Spool:    spool,
			Filename: "file-content",
			Label:    "file",
		})
		if failure != nil {
			t.Fatalf("unexpected pre-commit failure: %+v", failure)
		}
		if x.Accounting.Failure == nil || x.Accounting.Failure.Code != "client_delivery_failed" || x.Accounting.Failure.Message != "The file response ended before all bytes were delivered." {
			t.Fatalf("call failure = %+v", x.Accounting.Failure)
		}
	})
}

func TestRetainedPageOnlyAdmitsCostsForEntriesBeingRead(t *testing.T) {
	s, x, key, route, prepare := kernel.RetainedPageFixture(t)
	entry := func(model string) kernel.RetainedListEntry {
		pin, admission := prepare(model)
		return kernel.RetainedListEntry{Pin: pin, Route: route, Admission: admission}
	}
	free, paid := entry("free"), entry("paid")
	for _, tc := range []struct {
		name    string
		entries []kernel.RetainedListEntry
		limit   int
		blocked bool
	}{
		{"free page with paid continuation", []kernel.RetainedListEntry{free, paid}, 1, false},
		{"mixed page", []kernel.RetainedListEntry{free, paid}, 2, true},
		{"paid page with free continuation", []kernel.RetainedListEntry{paid, free}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, failure := s.ReserveRetainedPage(context.Background(), x, key, tc.entries, tc.limit, time.Second)
			if tc.blocked && (failure == nil || failure.Code != "cost_accounting_incomplete") {
				t.Fatalf("paid page admission = %v", failure)
			}
			if tc.blocked {
				return
			}
			if failure != nil {
				t.Fatalf("free page admission = %v", failure)
			}
			if _, failure := ledger.Admit(context.Background(), paid, time.Second); failure == nil || failure.Code != "cost_accounting_incomplete" {
				t.Fatalf("paid refill admission = %v", failure)
			}
		})
	}
}
