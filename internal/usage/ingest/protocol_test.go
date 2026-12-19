package ingest

import (
	"errors"
	"strconv"
	"testing"
)

func ingestEntry(id string, fields ...any) []any { return []any{id, fields} }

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
