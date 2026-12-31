package destination

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/contract"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "empty", value: "", want: 0},
		{name: "zero seconds", value: "0", want: 0},
		{name: "positive delta-seconds", value: "180", want: 180 * time.Second},
		{name: "delta-seconds capped at 3600", value: "9000", want: 3600 * time.Second},
		{name: "negative delta-seconds ignored", value: "-30", want: 0},
		{name: "http-date in future", value: now.Add(5 * time.Minute).Format(http.TimeFormat), want: 5 * time.Minute},
		{name: "http-date beyond cap clamped to 3600s", value: now.Add(3 * time.Hour).Format(http.TimeFormat), want: 3600 * time.Second},
		{name: "http-date in past ignored", value: now.Add(-1 * time.Minute).Format(http.TimeFormat), want: 0},
		{name: "malformed header ignored", value: "not-a-valid-header", want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseRetryAfter(tc.value, now); got != tc.want {
				t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestNonOTLPHTTPStatusClassification(t *testing.T) {
	const (
		s3Cred = `{"auth_mode":"static","region":"us-east-1","secret":{"access_key_id":"fixture-access-key","secret_access_key":"fixture-secret-key"}}`
	)
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	now := time.Now().UTC()
	envelopeRecord := Record{
		ID:        "evt-1",
		Stream:    "metering",
		At:        now,
		ObjectKey: "metering/2026-12-29/evt-1.jsonl",
		Data:      json.RawMessage(`{"source_id":"11111111-1111-4111-8111-111111111111","project_id":"22222222-2222-4222-8222-222222222222","occurred_at":"2026-12-29T12:00:00Z","data":{"charge":"1.25"}}`),
	}

	transports := []struct {
		name string
		send func(t *testing.T, baseURL string) error
	}{
		{
			name: "json_webhook",
			send: func(t *testing.T, baseURL string) error {
				t.Helper()
				spec, err := ParseSpec(contract.CreateExportSinkRequestTypeHttps, contract.CreateExportSinkRequestFormatJson, nil)
				if err != nil {
					t.Fatal(err)
				}
				target, err := Load("sink-1", baseURL+"/hook", spec, nil)
				if err != nil {
					t.Fatal(err)
				}
				return sender.Send(t.Context(), target, envelopeRecord)
			},
		},
		{
			name: "cloudevents_webhook",
			send: func(t *testing.T, baseURL string) error {
				t.Helper()
				spec, err := ParseSpec(contract.CreateExportSinkRequestTypeHttps, contract.CreateExportSinkRequestFormatCloudevents, nil)
				if err != nil {
					t.Fatal(err)
				}
				target, err := Load("sink-1", baseURL+"/events", spec, nil)
				if err != nil {
					t.Fatal(err)
				}
				return sender.Send(t.Context(), target, envelopeRecord)
			},
		},
		{
			name: "s3_stream_objectstore",
			send: func(t *testing.T, baseURL string) error {
				t.Helper()
				spec, err := ParseSpec(contract.CreateExportSinkRequestTypeS3, contract.CreateExportSinkRequestFormatJsonl, nil)
				if err != nil {
					t.Fatal(err)
				}
				target, err := Load("sink-1", baseURL+"/bucket", spec, []byte(s3Cred))
				if err != nil {
					t.Fatal(err)
				}
				return sender.Send(t.Context(), target, envelopeRecord)
			},
		},
		{
			name: "focus_objectstore_put_objects",
			send: func(t *testing.T, baseURL string) error {
				t.Helper()
				store, err := LoadStore(FOCUS{Provider: contract.CreateExportSinkRequestTypeS3}, baseURL+"/bucket", []byte(s3Cred))
				if err != nil {
					t.Fatal(err)
				}
				return sender.PutObjects(t.Context(), store, []Object{{
					Key:         "focus/2026-12-29/part-000.csv.gz",
					ContentType: "application/gzip",
					Body:        []byte("fixture"),
				}})
			},
		},
	}

	type statusCase struct {
		name           string
		status         int
		retryAfter     func() string
		wantRejected   bool
		wantRetryAfter time.Duration
		wantMinRetry   time.Duration
		wantMaxRetry   time.Duration
	}

	cases := []statusCase{
		{name: "400 is rejected", status: http.StatusBadRequest, retryAfter: func() string { return "120" }, wantRejected: true},
		{name: "404 is rejected", status: http.StatusNotFound, wantRejected: true},
		{name: "409 is rejected", status: http.StatusConflict, wantRejected: true},
		{name: "413 is rejected", status: http.StatusRequestEntityTooLarge, wantRejected: true},
		{name: "415 is rejected", status: http.StatusUnsupportedMediaType, wantRejected: true},
		{name: "422 is rejected", status: http.StatusUnprocessableEntity, wantRejected: true},
		{name: "401 is retryable", status: http.StatusUnauthorized, wantRejected: false},
		{name: "403 is retryable", status: http.StatusForbidden, wantRejected: false},
		{name: "408 is retryable", status: http.StatusRequestTimeout, wantRejected: false},
		{name: "429 without retry-after is retryable", status: http.StatusTooManyRequests, wantRejected: false},
		{name: "429 with delta-seconds retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "120" }, wantRejected: false, wantRetryAfter: 120 * time.Second},
		{name: "429 with http-date retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return time.Now().UTC().Add(5 * time.Minute).Format(http.TimeFormat) }, wantRejected: false, wantMinRetry: 4 * time.Minute, wantMaxRetry: 5*time.Minute + time.Second},
		{name: "429 caps retry-after at 3600s", status: http.StatusTooManyRequests, retryAfter: func() string { return "7200" }, wantRejected: false, wantRetryAfter: 3600 * time.Second},
		{name: "429 ignores negative retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "-10" }, wantRejected: false},
		{name: "429 ignores malformed retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "soon" }, wantRejected: false},
		{name: "500 is retryable and ignores retry-after", status: http.StatusInternalServerError, retryAfter: func() string { return "120" }, wantRejected: false},
		{name: "501 is retryable", status: http.StatusNotImplemented, wantRejected: false},
		{name: "502 is retryable and ignores retry-after", status: http.StatusBadGateway, retryAfter: func() string { return "120" }, wantRejected: false},
		{name: "503 without retry-after is retryable", status: http.StatusServiceUnavailable, wantRejected: false},
		{name: "503 with delta-seconds retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "90" }, wantRejected: false, wantRetryAfter: 90 * time.Second},
		{name: "503 with http-date beyond cap clamped to 3600s", status: http.StatusServiceUnavailable, retryAfter: func() string { return time.Now().UTC().Add(3 * time.Hour).Format(http.TimeFormat) }, wantRejected: false, wantRetryAfter: 3600 * time.Second},
		{name: "503 ignores negative retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "-5" }, wantRejected: false},
		{name: "503 ignores malformed retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "later" }, wantRejected: false},
		{name: "504 is retryable and ignores retry-after", status: http.StatusGatewayTimeout, retryAfter: func() string { return "120" }, wantRejected: false},
	}

	for _, tr := range transports {
		t.Run(tr.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if tc.retryAfter != nil {
							w.Header().Set("Retry-After", tc.retryAfter())
						}
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte("error body"))
					}))
					defer server.Close()

					err := tr.send(t, server.URL)
					if err == nil {
						t.Fatalf("expected error for HTTP %d, got nil", tc.status)
					}
					if got := DeliveryErrorCode(err); got != "status" {
						t.Errorf("DeliveryErrorCode = %q, want %q", got, "status")
					}
					if got := DeliveryRejected(err); got != tc.wantRejected {
						t.Errorf("DeliveryRejected = %v, want %v", got, tc.wantRejected)
					}
					gotRetry := DeliveryRetryAfter(err)
					if tc.wantMinRetry > 0 {
						if gotRetry < tc.wantMinRetry || gotRetry > tc.wantMaxRetry {
							t.Errorf("DeliveryRetryAfter = %v, want in [%v, %v]", gotRetry, tc.wantMinRetry, tc.wantMaxRetry)
						}
					} else if gotRetry != tc.wantRetryAfter {
						t.Errorf("DeliveryRetryAfter = %v, want %v", gotRetry, tc.wantRetryAfter)
					}
				})
			}
		})
	}
}

func TestS3PutErrorCodeClassification(t *testing.T) {
	const s3Cred = `{"auth_mode":"static","region":"us-east-1","secret":{"access_key_id":"fixture-access-key","secret_access_key":"fixture-secret-key"}}`
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")

	for _, tc := range []struct {
		name         string
		status       int
		code         string
		wantRejected bool
	}{
		{name: "400 expired token", status: http.StatusBadRequest, code: "ExpiredToken"},
		{name: "400 request timeout", status: http.StatusBadRequest, code: "RequestTimeout"},
		{name: "409 operation aborted", status: http.StatusConflict, code: "OperationAborted"},
		{name: "400 invalid argument", status: http.StatusBadRequest, code: "InvalidArgument", wantRejected: true},
		{name: "409 invalid bucket state", status: http.StatusConflict, code: "InvalidBucketState", wantRejected: true},
		{name: "400 operation aborted", status: http.StatusBadRequest, code: "OperationAborted", wantRejected: true},
		{name: "409 expired token", status: http.StatusConflict, code: "ExpiredToken", wantRejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>` + tc.code + `</Code><Message>fixture</Message></Error>`))
			}))
			defer server.Close()

			store, err := LoadStore(FOCUS{Provider: contract.CreateExportSinkRequestTypeS3}, server.URL+"/bucket", []byte(s3Cred))
			if err != nil {
				t.Fatal(err)
			}
			err = sender.PutObjects(t.Context(), store, []Object{{Key: "part-000.csv.gz", ContentType: "application/gzip", Body: []byte("fixture")}})
			if got := DeliveryErrorCode(err); got != "status" {
				t.Errorf("DeliveryErrorCode = %q, want %q", got, "status")
			}
			if got := DeliveryRejected(err); got != tc.wantRejected {
				t.Errorf("DeliveryRejected = %v, want %v", got, tc.wantRejected)
			}
			if got := DeliveryRetryAfter(err); got != 0 {
				t.Errorf("DeliveryRetryAfter = %v, want 0", got)
			}
		})
	}
}

func TestStripeMeterHTTPStatusClassification(t *testing.T) {
	const (
		projectID  = "22222222-2222-4222-8222-222222222222"
		unmappedID = "33333333-3333-4333-8333-333333333333"
		stripeCred = `{"api_key":"sk_test_fixture"}`
		settings   = `{"event_name":"olp_charge","value":"charge","customers":{"22222222-2222-4222-8222-222222222222":"cus_test123"}}`
	)

	spec, err := ParseSpec(contract.CreateExportSinkRequestTypeStripeMeter, contract.CreateExportSinkRequestFormatStripe, json.RawMessage(settings))
	if err != nil {
		t.Fatal(err)
	}
	sender := NewSender(loopbackTestPolicy(), func(string) string { return "" }, "inst-1")
	mappedRecord := Record{
		ID:     "evt-1",
		Stream: "metering",
		At:     time.Now().UTC(),
		Data:   json.RawMessage(`{"source_id":"11111111-1111-4111-8111-111111111111","project_id":"` + projectID + `","occurred_at":"2026-12-29T12:00:00Z","data":{"charge":"1.25"}}`),
	}

	t.Run("2xx and duplicate_meter_event succeed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "200 ok", status: http.StatusOK, body: `{"identifier":"ok"}`},
			{name: "201 created", status: http.StatusCreated, body: `{"identifier":"ok"}`},
			{name: "400 duplicate_meter_event", status: http.StatusBadRequest, body: `{"error":{"code":"duplicate_meter_event"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()

				target, err := Load("sink-1", server.URL, spec, []byte(stripeCred))
				if err != nil {
					t.Fatal(err)
				}
				if err := sender.Send(t.Context(), target, mappedRecord); err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
			})
		}
	})

	cases := []struct {
		name           string
		status         int
		body           string
		retryAfter     func() string
		wantRejected   bool
		wantRetryAfter time.Duration
		wantMinRetry   time.Duration
		wantMaxRetry   time.Duration
	}{
		{name: "400 other error code is rejected", status: http.StatusBadRequest, body: `{"error":{"code":"parameter_invalid_empty"}}`, retryAfter: func() string { return "120" }, wantRejected: true},
		{name: "400 non-json body is rejected", status: http.StatusBadRequest, body: `bad request`, wantRejected: true},
		{name: "404 is rejected", status: http.StatusNotFound, wantRejected: true},
		{name: "413 is rejected", status: http.StatusRequestEntityTooLarge, wantRejected: true},
		{name: "415 is rejected", status: http.StatusUnsupportedMediaType, wantRejected: true},
		{name: "422 is rejected", status: http.StatusUnprocessableEntity, wantRejected: true},
		{name: "401 is retryable", status: http.StatusUnauthorized, wantRejected: false},
		{name: "403 is retryable", status: http.StatusForbidden, wantRejected: false},
		{name: "408 is retryable", status: http.StatusRequestTimeout, wantRejected: false},
		{name: "409 conflict is retryable", status: http.StatusConflict, wantRejected: false},
		{name: "429 without retry-after is retryable", status: http.StatusTooManyRequests, wantRejected: false},
		{name: "429 with delta-seconds retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "120" }, wantRejected: false, wantRetryAfter: 120 * time.Second},
		{name: "429 with http-date retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return time.Now().UTC().Add(5 * time.Minute).Format(http.TimeFormat) }, wantRejected: false, wantMinRetry: 4 * time.Minute, wantMaxRetry: 5*time.Minute + time.Second},
		{name: "429 caps retry-after at 3600s", status: http.StatusTooManyRequests, retryAfter: func() string { return "7200" }, wantRejected: false, wantRetryAfter: 3600 * time.Second},
		{name: "429 ignores negative retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "-10" }, wantRejected: false},
		{name: "429 ignores malformed retry-after", status: http.StatusTooManyRequests, retryAfter: func() string { return "soon" }, wantRejected: false},
		{name: "500 is retryable and ignores retry-after", status: http.StatusInternalServerError, retryAfter: func() string { return "120" }, wantRejected: false},
		{name: "502 is retryable and ignores retry-after", status: http.StatusBadGateway, retryAfter: func() string { return "120" }, wantRejected: false},
		{name: "503 without retry-after is retryable", status: http.StatusServiceUnavailable, wantRejected: false},
		{name: "503 with delta-seconds retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "90" }, wantRejected: false, wantRetryAfter: 90 * time.Second},
		{name: "503 with http-date beyond cap clamped to 3600s", status: http.StatusServiceUnavailable, retryAfter: func() string { return time.Now().UTC().Add(3 * time.Hour).Format(http.TimeFormat) }, wantRejected: false, wantRetryAfter: 3600 * time.Second},
		{name: "503 ignores negative retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "-5" }, wantRejected: false},
		{name: "503 ignores malformed retry-after", status: http.StatusServiceUnavailable, retryAfter: func() string { return "later" }, wantRejected: false},
		{name: "504 is retryable and ignores retry-after", status: http.StatusGatewayTimeout, retryAfter: func() string { return "120" }, wantRejected: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.retryAfter != nil {
					w.Header().Set("Retry-After", tc.retryAfter())
				}
				w.WriteHeader(tc.status)
				if tc.body != "" {
					_, _ = w.Write([]byte(tc.body))
				}
			}))
			defer server.Close()

			target, err := Load("sink-1", server.URL, spec, []byte(stripeCred))
			if err != nil {
				t.Fatal(err)
			}
			err = sender.Send(t.Context(), target, mappedRecord)
			if err == nil {
				t.Fatalf("expected error for HTTP %d, got nil", tc.status)
			}
			if got := DeliveryErrorCode(err); got != "status" {
				t.Errorf("DeliveryErrorCode = %q, want %q", got, "status")
			}
			if got := DeliveryRejected(err); got != tc.wantRejected {
				t.Errorf("DeliveryRejected = %v, want %v", got, tc.wantRejected)
			}
			gotRetry := DeliveryRetryAfter(err)
			if tc.wantMinRetry > 0 {
				if gotRetry < tc.wantMinRetry || gotRetry > tc.wantMaxRetry {
					t.Errorf("DeliveryRetryAfter = %v, want in [%v, %v]", gotRetry, tc.wantMinRetry, tc.wantMaxRetry)
				}
			} else if gotRetry != tc.wantRetryAfter {
				t.Errorf("DeliveryRetryAfter = %v, want %v", gotRetry, tc.wantRetryAfter)
			}
		})
	}

	t.Run("unmapped project remains retryable without calling Stripe", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		target, err := Load("sink-1", server.URL, spec, []byte(stripeCred))
		if err != nil {
			t.Fatal(err)
		}
		unmappedRecord := Record{
			ID:     "evt-2",
			Stream: "metering",
			At:     time.Now().UTC(),
			Data:   json.RawMessage(`{"source_id":"11111111-1111-4111-8111-111111111111","project_id":"` + unmappedID + `","occurred_at":"2026-12-29T12:00:00Z","data":{"charge":"1.25"}}`),
		}
		err = sender.Send(t.Context(), target, unmappedRecord)
		if err == nil {
			t.Fatal("expected unmapped error, got nil")
		}
		if got := DeliveryErrorCode(err); got != "unmapped" {
			t.Errorf("DeliveryErrorCode = %q, want %q", got, "unmapped")
		}
		if DeliveryRejected(err) {
			t.Error("expected unmapped error not to be rejected")
		}
		if calls.Load() != 0 {
			t.Errorf("expected 0 HTTP requests for unmapped project, got %d", calls.Load())
		}
	})
}
