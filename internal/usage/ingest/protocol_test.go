package ingest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/coordination"
)

func ingestEntry(id string, fields ...any) []any { return []any{id, fields} }

func TestParseReadReplyAcceptsBothProtocolShapes(t *testing.T) {
	t.Parallel()
	payload := `{"version":1}`
	cases := []struct {
		name    string
		reply   any
		entries []StreamEntry
		invalid bool
	}{
		{name: "nothing to read", reply: nil},
		{name: "empty page", reply: map[string]any{"stream": []any{}}},
		{name: "resp2 array", reply: []any{[]any{"stream",
			[]any{ingestEntry("1-1", "event", payload)}}},
			entries: []StreamEntry{{ID: "1-1", Payload: []byte(payload)}}},
		{name: "resp3 map", reply: map[string]any{"stream": []any{ingestEntry("1-1", "event", payload)}},
			entries: []StreamEntry{{ID: "1-1", Payload: []byte(payload)}}},
		{name: "deleted marker", reply: map[string]any{"stream": []any{
			ingestEntry("2-0", "deleted_pending_id", "1-9")}},
			entries: []StreamEntry{{ID: "2-0", DeletedPendingID: "1-9"}}},
		{name: "unknown field carries nothing", reply: map[string]any{"stream": []any{
			ingestEntry("2-0", "other", payload)}},
			entries: []StreamEntry{{ID: "2-0"}}},
		{name: "two fields carry nothing", reply: map[string]any{"stream": []any{
			ingestEntry("2-0", "event", payload, "other", "x")}},
			entries: []StreamEntry{{ID: "2-0"}}},
		{name: "nil field list carries nothing", reply: map[string]any{"stream": []any{
			[]any{"2-0", nil}}},
			entries: []StreamEntry{{ID: "2-0"}}},
		{name: "another stream", reply: map[string]any{"other": []any{}}, invalid: true},
		{name: "two streams", reply: map[string]any{"stream": []any{}, "other": []any{}}, invalid: true},
		{name: "wrong tuple length", reply: []any{[]any{"stream"}}, invalid: true},
		{name: "not a stream reply", reply: int64(1), invalid: true},
		{name: "entry is not a tuple", reply: map[string]any{"stream": []any{"1-1"}}, invalid: true},
		{name: "entry id is not a string", reply: map[string]any{"stream": []any{
			[]any{int64(1), []any{}}}}, invalid: true},
		{name: "malformed entry id", reply: map[string]any{"stream": []any{
			ingestEntry("nope", "event", payload)}}, invalid: true},
		{name: "odd field list", reply: map[string]any{"stream": []any{
			[]any{"1-1", []any{"event"}}}}, invalid: true},
		{name: "duplicate entry", reply: map[string]any{"stream": []any{
			ingestEntry("1-1", "event", payload), ingestEntry("1-1", "event", payload)}}, invalid: true},
		{name: "malformed deleted marker", reply: map[string]any{"stream": []any{
			ingestEntry("2-0", "deleted_pending_id", "nope")}}, invalid: true},
		{name: "over batch size", reply: map[string]any{"stream": []any{
			ingestEntry("1-1", "event", payload), ingestEntry("1-2", "event", payload),
			ingestEntry("1-3", "event", payload)}}, invalid: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			entries, err := parseReadReply(test.reply, "stream", 2)
			if test.invalid {
				if !errors.Is(err, errStreamProtocol) {
					t.Fatalf("parseReadReply = %v, want a protocol error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseReadReply: %v", err)
			}
			if len(entries) != len(test.entries) {
				t.Fatalf("got %d entries, want %d", len(entries), len(test.entries))
			}
			for index, want := range test.entries {
				got := entries[index]
				if got.ID != want.ID || string(got.Payload) != string(want.Payload) ||
					got.DeletedPendingID != want.DeletedPendingID {
					t.Fatalf("entry %d = %+v, want %+v", index, got, want)
				}
			}
		})
	}
}

func TestParseAutoClaimReplyBoundsWhatItTrusts(t *testing.T) {
	t.Parallel()
	entry := ingestEntry("1-1", "event", `{"version":1}`)
	cases := []struct {
		name             string
		reply            any
		nextStart        string
		entries, deleted int
		invalid          bool
	}{
		{name: "claimed page", reply: []any{"0-0", []any{entry}, []any{"9-9"}},
			nextStart: "0-0", entries: 1, deleted: 1},
		{name: "empty page", reply: []any{"0-0", nil, nil}, nextStart: "0-0"},
		{name: "not an array", reply: "0-0", invalid: true},
		{name: "wrong length", reply: []any{"0-0", nil}, invalid: true},
		{name: "malformed cursor", reply: []any{"nope", nil, nil}, invalid: true},
		{name: "cursor is not a string", reply: []any{int64(0), nil, nil}, invalid: true},
		{name: "malformed deleted id", reply: []any{"0-0", nil, []any{"nope"}}, invalid: true},
		{name: "duplicate deleted id", reply: []any{"0-0", nil, []any{"9-9", "9-9"}}, invalid: true},
		{name: "claimed and deleted overlap", reply: []any{"0-0", []any{entry}, []any{"1-1"}}, invalid: true},
		{name: "deleted scan beyond its bound",
			reply: []any{"0-0", nil, ingestManyIDs(21)}, invalid: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			page, err := parseAutoClaimReply(test.reply, 2)
			if test.invalid {
				if !errors.Is(err, errStreamProtocol) {
					t.Fatalf("parseAutoClaimReply = %v, want a protocol error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAutoClaimReply: %v", err)
			}
			if page.NextStart != test.nextStart || len(page.Entries) != test.entries ||
				len(page.DeletedIDs) != test.deleted {
				t.Fatalf("page = %+v", page)
			}
		})
	}
}

func ingestManyIDs(count int) []any {
	ids := make([]any, 0, count)
	for index := range count {
		ids = append(ids, "9-"+strconv.Itoa(index))
	}
	return ids
}

type fakeStreamClient struct {
	commands [][]string
	handler  func(args []string) (any, error)
}

func (f *fakeStreamClient) Do(_ context.Context, args ...string) (any, error) {
	f.commands = append(f.commands, slices.Clone(args))
	return f.handler(args)
}

func (f *fakeStreamClient) DoBlocking(ctx context.Context, args ...string) (any, error) {
	return f.Do(ctx, args...)
}

func TestGroupLagReadsSingleOldestEntryViaXRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		lastDelivered any
		wantCommand   []string
		reply         any
		wantMilli     int64
	}{
		{
			name:          "exclusive after last delivered id",
			lastDelivered: "1700000001000-0",
			wantCommand:   []string{"XRANGE", "olp:stream", "(1700000001000-0", "+", "COUNT", "1"},
			reply:         []any{[]any{"1700000002500-0", []any{"event", "{}"}}},
			wantMilli:     1700000002500,
		},
		{
			name:          "from beginning when group never delivered",
			lastDelivered: "0-0",
			wantCommand:   []string{"XRANGE", "olp:stream", "-", "+", "COUNT", "1"},
			reply:         []any{[]any{"1700000000100-0", []any{"event", "{}"}}},
			wantMilli:     1700000000100,
		},
		{
			name:          "fallback when last delivered id absent",
			lastDelivered: nil,
			wantCommand:   []string{"XREVRANGE", "olp:stream", "+", "-", "COUNT", "50000"},
			reply:         []any{[]any{"1700000009000-0", []any{}}, []any{"1700000003000-0", []any{}}},
			wantMilli:     1700000003000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeStreamClient{handler: func(args []string) (any, error) {
				if args[0] == "XINFO" {
					group := map[string]any{"name": consumerGroup, "lag": int64(50000)}
					if tc.lastDelivered != nil {
						group["last-delivered-id"] = tc.lastDelivered
					}
					return []any{group}, nil
				}
				if args[0] == "XPENDING" {
					return []any{int64(0), nil, nil, nil}, nil
				}
				return tc.reply, nil
			}}
			run := &consumerRun{client: client, stream: "olp:stream", consumer: "c1", policy: defaultConsumerPolicy()}
			sample, err := run.sampleHealth(t.Context())
			if err != nil {
				t.Fatalf("sampleHealth: %v", err)
			}
			if sample.lag != 50000 || sample.oldestLagged == nil || !sample.oldestLagged.Equal(time.UnixMilli(tc.wantMilli).UTC()) {
				t.Fatalf("got lag=%d oldest=%v, want 50000 and %v", sample.lag, sample.oldestLagged, time.UnixMilli(tc.wantMilli).UTC())
			}
			if len(client.commands) != 3 || !slices.Equal(client.commands[2], tc.wantCommand) {
				t.Fatalf("got command %v, want %v", client.commands, tc.wantCommand)
			}
		})
	}
}

func TestConsumerHealthKeepsOutstandingWorkDuringConcurrentDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		knownLag      bool
		pendingBefore int64
		pendingAfter  int64
	}{
		{name: "last unread delivery becomes pending", knownLag: true, pendingAfter: 1},
		{name: "unknown lag with another delivery acknowledged", pendingBefore: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const earlierID, unreadID = "1-0", "2-0"
			var firstRead time.Time
			client := &fakeStreamClient{handler: func(args []string) (any, error) {
				first := firstRead.IsZero()
				if first {
					firstRead = time.Now().UTC()
				}
				pending := tc.pendingAfter
				if first {
					pending = tc.pendingBefore
				}
				switch args[0] {
				case "XINFO":
					group := map[string]any{"name": consumerGroup, "lag": nil, "pending": pending, "last-delivered-id": earlierID}
					if tc.knownLag {
						group["lag"] = int64(1) - pending
						if pending != 0 {
							group["last-delivered-id"] = unreadID
						}
					}
					return []any{group}, nil
				case "XPENDING":
					if pending == 0 {
						return []any{int64(0), nil, nil, nil}, nil
					}
					if first {
						return []any{pending, earlierID, earlierID, nil}, nil
					}
					return []any{pending, unreadID, unreadID, nil}, nil
				case "XLEN":
					return int64(1), nil
				case "XRANGE":
					return []any{ingestEntry(unreadID)}, nil
				default:
					return nil, errors.New("unexpected stream command")
				}
			}}
			run := &consumerRun{client: client, stream: "olp:stream"}
			start := time.Now().UTC()
			sample, err := run.sampleHealth(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if sample.pending+sample.lag == 0 {
				t.Fatal("health sample lost the outstanding delivery")
			}
			if sample.checkedAt.Before(start) || sample.checkedAt.After(firstRead) {
				t.Fatalf("sample time %v is outside the start of sampling [%v, %v]", sample.checkedAt, start, firstRead)
			}
		})
	}
}

func TestAcknowledgeAndAutoClaimUseEvalSHAWithFallback(t *testing.T) {
	t.Parallel()
	var calls int
	client := &fakeStreamClient{handler: func(args []string) (any, error) {
		calls++
		if args[0] == "EVALSHA" && calls == 1 {
			return nil, &coordination.CommandError{Cause: errors.New("NOSCRIPT No matching script")}
		}
		if args[1] == ackDeleteScript.digest || args[1] == ackDeleteScript.source {
			return []any{int64(1), int64(1)}, nil
		}
		return []any{"0-0", nil, nil}, nil
	}}
	run := &consumerRun{client: client, stream: "olp:stream", consumer: "c1", policy: defaultConsumerPolicy()}
	if err := run.acknowledge(t.Context(), "1-0"); err != nil {
		t.Fatalf("acknowledge with NOSCRIPT fallback: %v", err)
	}
	if len(client.commands) != 2 || client.commands[0][0] != "EVALSHA" || client.commands[0][1] != ackDeleteScript.digest || client.commands[1][0] != "EVAL" {
		t.Fatalf("unexpected ack commands: %v", client.commands)
	}
	if err := run.acknowledge(t.Context(), "2-0"); err != nil {
		t.Fatalf("cached acknowledge: %v", err)
	}
	if len(client.commands) != 3 || client.commands[2][0] != "EVALSHA" {
		t.Fatalf("expected cached EVALSHA on second ack, got %v", client.commands[2])
	}
	if _, err := run.autoClaim(t.Context(), "0-0"); err != nil {
		t.Fatalf("autoClaim: %v", err)
	}
	if len(client.commands) != 4 || client.commands[3][0] != "EVALSHA" || client.commands[3][1] != claimScript.digest {
		t.Fatalf("expected EVALSHA for autoClaim, got %v", client.commands[3])
	}
}

func TestSingleAttemptMarkersMatchWindowSemantics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		single        bool
		status        string
		unpriced      bool
		usageComplete bool
		want          attemptMarkers
	}{
		{"multi attempt defers to recompute", false, chargeBillable, true, false, attemptMarkers{}},
		{"billable priced complete", true, chargeBillable, false, true, attemptMarkers{counted: true}},
		{"billable unpriced complete", true, chargeBillable, true, true, attemptMarkers{counted: true, unpricedCounted: true}},
		{"uncertain unpriced incomplete", true, chargeBillingUncertain, true, false, attemptMarkers{counted: true, unpricedCounted: true, incompleteCounted: true}},
		{"not billable ignores unpriced and incomplete", true, chargeNotBillable, true, false, attemptMarkers{counted: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := singleAttemptMarkers(tc.single, tc.status, tc.unpriced, tc.usageComplete); got != tc.want {
				t.Fatalf("singleAttemptMarkers = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAcknowledgeBatchSendsSingleEvalSHAWithAllIDs(t *testing.T) {
	t.Parallel()
	client := &fakeStreamClient{handler: func(args []string) (any, error) {
		return []any{int64(3), int64(3)}, nil
	}}
	run := &consumerRun{client: client, stream: "olp:stream", consumer: "c1", policy: defaultConsumerPolicy()}
	if err := run.acknowledgeBatch(t.Context(), []string{"1-0", "2-0", "3-0"}); err != nil {
		t.Fatalf("acknowledgeBatch: %v", err)
	}
	if len(client.commands) != 1 {
		t.Fatalf("command count = %d, want 1", len(client.commands))
	}
	want := []string{"EVALSHA", ackDeleteScript.digest, "1", "olp:stream", consumerGroup, "1-0", "2-0", "3-0"}
	if !slices.Equal(client.commands[0], want) {
		t.Fatalf("command = %v, want %v", client.commands[0], want)
	}
}

func TestSumFactChargesMatchesExactDecimalTotals(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	c1, c2 := "0.0000015", "0.0000025"
	b1 := "0.000004"
	delta, err := sumFactCharges(now, []factCharge{
		{billable: true, cost: &c1, charge: &b1},
		{billable: true, cost: &c2, cacheBudgetCost: "0.000001", uncharged: true},
		{billable: true, unpriced: true, uncharged: true, budgetExempt: true},
	})
	if err != nil {
		t.Fatalf("sumFactCharges: %v", err)
	}
	if delta.Cost != "0.000005" || delta.Charge != "0.000004" || delta.Unpriced != 0 || delta.Uncharged != 1 {
		t.Fatalf("delta = %+v, want cost=0.000005 charge=0.000004 unpriced=0 uncharged=1", delta)
	}
}
