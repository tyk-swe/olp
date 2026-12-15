package upstream

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestExchangeOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		e    Evidence
		want Outcome
	}{
		{Evidence{Err: io.EOF}, Outcome{Connect, NotSent, false}},
		{Evidence{Reached: true, Err: io.EOF}, Outcome{Ambiguous, Unknown, false}},
		{Evidence{Accepted: true, Committed: true}, Outcome{Protocol, Accepted, false}},
		{Evidence{Status: 503}, Outcome{Ambiguous, Unknown, false}},
		{Evidence{Status: 503, Settled: true}, Outcome{ServerError, Terminal, false}},
		{Evidence{Status: 401}, Outcome{Credential, Terminal, true}},
		{Evidence{Status: 403, Interrupted: context.Canceled}, Outcome{Cancelled, Terminal, false}},
		{Evidence{Status: 429}, Outcome{RateLimit, Terminal, false}},
		{Evidence{Status: 400}, Outcome{ClientError, Terminal, false}},
		{Evidence{Err: wire.ErrEventTooLarge}, Outcome{Protocol, NotSent, false}},
		{Evidence{Interrupted: context.DeadlineExceeded}, Outcome{Timeout, NotSent, false}},
		{Evidence{Accepted: true, Error: &wire.UpstreamError{Code: "invalid_api_key"}}, Outcome{Ambiguous, Accepted, true}},
	} {
		if got := (Classifier{AtMostOnce: true}).Classify(tc.e); got != tc.want {
			t.Errorf("%+v gave %+v, want %+v", tc.e, got, tc.want)
		}
	}
}

func TestTypedFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code              string
		status            int
		committed, window bool
		want              Class
	}{
		{"Prompt-Too_Long", 400, false, true, ContextWindow},
		{"prompt_too_long", 0, false, false, ClientError},
		{"context_length_exceeded", 429, false, true, RateLimit},
		{"CONTENT_filter", 0, true, false, ContentFilter},
		{"content_filter_extra", 400, false, false, ClientError},
		{"RESOURCE_EXHAUSTED", 0, true, false, RateLimit},
		{"deadline_exceeded", 0, false, false, Timeout},
		{"invalid_argument", 0, false, false, ClientError},
		{"other", 0, false, false, ServerError},
		{"other", 0, true, false, Protocol},
	} {
		got := (Classifier{ContextWindow: tc.window}).Classify(Evidence{Status: tc.status, Committed: tc.committed, Error: &wire.UpstreamError{Type: tc.code}})
		if got.Class != tc.want {
			t.Errorf("%+v got %v", tc, got)
		}
	}
	c := Classifier{
		AtMostOnce: true,
		Declared:   []Rule{{Status: 502, Code: "bad", Type: "key", Class: Credential}, {Code: "bad", Class: ContentFilter}, {Class: ClientError}},
	}
	for _, tc := range []struct {
		e    Evidence
		want Class
	}{
		{Evidence{Status: 502, Error: &wire.UpstreamError{Code: "bad", Type: "key"}}, Ambiguous},
		{Evidence{Status: 502, Error: &wire.UpstreamError{Code: "bad"}}, ContentFilter},
		{Evidence{Error: &wire.UpstreamError{Code: "bad", Type: "key"}}, ContentFilter},
		{Evidence{Status: 502}, ClientError},
		{Evidence{}, Connect},
	} {
		if got := c.Classify(tc.e); got.Class != tc.want || got.CredentialRefused != (tc.want == Ambiguous) {
			t.Errorf("%+v gave %+v", tc, got)
		}
	}
}

func TestFailedWritePreservesReachability(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	trace := Trace(&reached)
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	if reached.Load() {
		t.Fatal("failed write alone marked reached")
	}
	trace.WroteHeaders()
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	if !reached.Load() {
		t.Fatal("lost header write")
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Unix(100, 0).UTC()
	for _, tc := range []struct {
		raw   string
		want  time.Duration
		valid bool
	}{
		{" 12 ", 12 * time.Second, true},
		{"0", 0, true},
		{now.Add(3 * time.Second).Format(http.TimeFormat), 3 * time.Second, true},
		{now.Add(-time.Second).Format(http.TimeFormat), 0, true},
		{"999999999999999999999999", time.Duration(math.MaxInt64).Truncate(time.Second), true},
		{"999999999999999999999999x", 0, false},
		{"-1", 0, false},
		{"1.2", 0, false},
		{"", 0, false},
	} {
		if got, ok := ParseRetryAfter(tc.raw, now); got != tc.want || ok != tc.valid || RetryAfter(tc.raw, now) != tc.want {
			t.Errorf("%q got %v %t", tc.raw, got, ok)
		}
	}
}
