package httpkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type routingValidation struct{ error }

func (routingValidation) RoutingValidation() (string, string) { return "route", "invalid route" }

type routingRefusal struct{ error }

func (routingRefusal) RoutingRefusal() (string, string) { return "blocked", "blocked route" }

func TestProblemResponses(t *testing.T) {
	t.Parallel()
	secret := errors.New("sensitive")
	for _, tc := range []struct {
		err                error
		status             int
		code, field, retry string
	}{
		{secret, 503, "service_unavailable", "", ""},
		{pgx.ErrNoRows, 404, "not_found", "", ""},
		{&pgconn.PgError{Code: "23505", Message: "sensitive"}, 409, "already_exists", "", ""},
		{routingValidation{secret}, 422, "validation_failed", "route", ""},
		{routingRefusal{secret}, 422, "blocked", "", ""},
		{problem.Fail(409, "management_write_busy", "wait"), 409, "management_write_busy", "", "1"},
		{problem.Fail(429, "limited", "slow down"), 429, "limited", "", "60"},
	} {
		err := fmt.Errorf("sensitive: %w", tc.err)
		p, known := ProblemFor(err)
		w := httptest.NewRecorder()
		WriteProblem(w, err)
		var body struct {
			Type, Detail string
			Status       int
			Errors       map[string][]struct{ Code, Message string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if known != (tc.err != secret) || w.Code != tc.status || body.Status != tc.status ||
			body.Type != "https://openllmproxy.dev/problems/"+tc.code || body.Detail == "" || body.Detail != p.Detail ||
			strings.Contains(w.Body.String(), "sensitive") ||
			w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Retry-After") != tc.retry {
			t.Errorf("%v gave %v %s", tc.err, w.Header(), w.Body)
		}
		if tc.field != "" {
			entries := body.Errors[tc.field]
			if len(entries) != 1 || entries[0].Code != tc.code || entries[0].Message != body.Detail {
				t.Errorf("field errors %v", body.Errors)
			}
		}
	}
}

func TestPaginationRoundTrip(t *testing.T) {
	t.Parallel()
	const id = "abcdefff-ffff-ffff-ffff-ffffffffffff"
	p, err := Page(httptest.NewRequest("GET", "/?limit=1", nil))
	if err != nil {
		t.Fatal(err)
	}
	key := func(s string) string { return s }
	page := ListPage([]string{id, "next"}, p, key)
	if len(page.Items) != 1 || page.Items[0] != id || page.NextCursor == nil {
		t.Fatal(page)
	}
	next, err := Page(httptest.NewRequest("GET", "/?cursor="+*page.NextCursor, nil))
	if err != nil || next.Before != id || next.Limit != 50 {
		t.Fatal(next, err)
	}
	for _, items := range [][]string{nil, {id}} {
		last := ListPage(items, p, key)
		if last.NextCursor != nil || last.Items == nil {
			t.Fatal(last)
		}
	}
	for _, q := range []string{"limit=-1", "limit=201", "limit=x", "cursor=!", "cursor=YQ"} {
		_, err := Page(httptest.NewRequest("GET", "/?"+q, nil))
		if p, ok := ProblemFor(err); !ok || p.Field != strings.Split(q, "=")[0] {
			t.Error(q, err)
		}
	}
	at := time.Unix(123, 789).In(time.FixedZone("east", 3600))
	cursor := FormatTimeUUIDCursor(at, id)
	pair, err := TimeUUIDPage(httptest.NewRequest("GET", "/?limit=200&cursor="+cursor, nil))
	if err != nil || pair.Limit != 200 || pair.Cursor == nil || pair.Cursor.ID.String() != id || !pair.Cursor.At.Equal(at) {
		t.Fatal(pair, err)
	}
	for _, raw := range []string{id, "bad|" + id, cursor + "x"} {
		_, err := TimeUUIDPage(httptest.NewRequest("GET", "/?cursor="+raw, nil))
		if p, ok := ProblemFor(err); !ok || p.Code != "invalid_cursor" {
			t.Error(raw, err)
		}
	}
}

func TestRequestBoundaries(t *testing.T) {
	t.Parallel()
	for _, match := range []string{"", "*", `"v1"`, ` W/"v1" `, `"v2"`} {
		r := httptest.NewRequest("PATCH", "/", nil)
		r.Header.Set("If-Match", match)
		err := Match(r, "v1")
		if match == `"v2"` {
			if p, ok := ProblemFor(err); !ok || p.Status != 412 {
				t.Error(err)
			}
		} else if err != nil {
			t.Error(match, err)
		}
	}
	const valid = `{"n":1}`
	for _, raw := range []string{valid, valid + " ", `{"n":}`, `{}{}`} {
		r := httptest.NewRequestWithContext(WithMaxBody(t.Context(), int64(len(valid))), "POST", "/", strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		var dst struct{ N int }
		if err := DecodeUnique(r, &dst); (err == nil) != (raw == valid) || err == nil && dst.N != 1 {
			t.Errorf("%s got %v %v", raw, dst, err)
		}
	}
}

func TestReplyPersistence(t *testing.T) {
	t.Parallel()
	reply := Reply{
		Status:         201,
		Location:       "/new",
		ETag:           "v2",
		ParentMutation: &ParentMutation{Previous: "one", Current: "two"},
		Cookies:        []*http.Cookie{{Name: "session", Value: "sensitive"}},
		CSRF:           "sensitive",
	}
	data, err := json.Marshal(reply)
	if err != nil || strings.Contains(string(data), "sensitive") {
		t.Fatal(string(data), err)
	}
	var got Reply
	if err := json.Unmarshal(data, &got); err != nil || got.Status != 201 || got.Location != reply.Location ||
		got.ETag != reply.ETag || got.ParentMutation == nil || *got.ParentMutation != *reply.ParentMutation {
		t.Fatal(got, err)
	}
	if v := Pointer(Nullable(new(0))); v == nil || *v != 0 || Pointer(Nullable[int](nil)) != nil || !Nullable[int](nil).IsNull() {
		t.Fatal("lost zero or explicit null")
	}
}

func TestOptionalFilters(t *testing.T) {
	t.Parallel()
	const id = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	r := httptest.NewRequest("GET", "/", nil)
	r.SetPathValue("item", strings.ToUpper(id))
	if got, err := IDParam(r, "item"); err != nil || got != id {
		t.Error(got, err)
	}
	if _, err := IDParam(r, "missing"); err == nil {
		t.Error("accepted missing path identifier")
	}
	if got, err := OptionalUUID(id, "item", "bad"); err != nil || got == nil || got.String() != id {
		t.Error(got, err)
	}
	if got, err := OptionalTime("2024-01-01T01:00:00+01:00", "from"); err != nil || got == nil || got.UTC().Hour() != 0 {
		t.Error(got, err)
	}
	parse := func(raw string) (bool, bool) { return raw == "on", raw == "on" || raw == "off" }
	if got, err := OptionalEnum("off", "enabled", "bad", parse); err != nil || got == nil || *got {
		t.Error(got, err)
	}
	if got, err := OptionalEnum("", "enabled", "bad", parse); err != nil || got != nil {
		t.Error(got, err)
	}
	_, uuidErr := OptionalUUID("bad", "item", "bad")
	_, timeErr := OptionalTime("yesterday", "from")
	_, enumErr := OptionalEnum("unknown", "enabled", "bad", parse)
	for field, err := range map[string]error{"item": uuidErr, "from": timeErr, "enabled": enumErr} {
		if p, ok := ProblemFor(err); !ok || p.Field != field || p.Status != 422 {
			t.Error(field, err)
		}
	}
}
