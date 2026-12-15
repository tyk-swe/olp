package management

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRequestParameters(t *testing.T) {
	t.Parallel()
	op := Operation{Method: "PATCH", Path: "/api/v1/items/{id}", BodyRequired: true, Parameters: []Parameter{
		{In: "path", Name: "id", Type: "string", Required: true},
		{In: "query", Name: "count", Type: "integer", Required: true},
		{In: "query", Name: "enabled", Type: "boolean"},
		{In: "query", Name: "name", Type: "string"},
		{In: "header", Name: "If-Match", Required: true},
		{In: "header", Name: "Idempotency-Key", Required: true},
	}}
	arguments := func() Arguments {
		return Arguments{
			Path:           map[string]string{"id": "one ?#"},
			Query:          map[string]any{"count": json.Number("9007199254740993"), "enabled": false, "name": "a&b"},
			Body:           json.RawMessage(`{"x":true}`),
			IfMatch:        "tag",
			IdempotencyKey: "retry",
		}
	}
	for _, etag := range []string{"tag", `"tag"`, `W/"tag"`} {
		args := arguments()
		args.IfMatch = etag
		req, err := op.Request(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil || string(body) != string(args.Body) || req.Method != "PATCH" ||
			req.URL.EscapedPath() != "/api/v1/items/one%20%3F%23" || req.URL.Query().Get("count") != "9007199254740993" ||
			req.URL.Query().Get("enabled") != "false" || req.URL.Query().Get("name") != "a&b" {
			t.Error(req, err)
		}
		want := `"tag"`
		if strings.HasPrefix(etag, "W/") {
			want = etag
		}
		if req.Header.Get("If-Match") != want || req.Header.Get("Idempotency-Key") != "retry" ||
			req.Header.Get("Content-Type") != "application/json" {
			t.Error(req.Header)
		}
	}
	for _, id := range []string{"", ".", "..", "a/b", "a\\b", "a\x00", "a\n"} {
		args := arguments()
		args.Path["id"] = id
		if _, err := op.Request(t.Context(), args); err == nil {
			t.Errorf("accepted id %q", id)
		}
	}
	for _, value := range []any{nil, "3", json.Number("01"), json.Number("1e5"), json.Number("-"), 1.5, float64(1 << 53), math.Inf(1)} {
		args := arguments()
		args.Query["count"] = value
		if _, err := op.Request(t.Context(), args); err == nil {
			t.Errorf("accepted count %v", value)
		}
	}
	for name, change := range map[string]func(*Arguments){
		"path":         func(a *Arguments) { a.Path["extra"] = "x" },
		"query":        func(a *Arguments) { a.Query["extra"] = true },
		"boolean":      func(a *Arguments) { a.Query["enabled"] = "false" },
		"string":       func(a *Arguments) { a.Query["name"] = 1 },
		"missing body": func(a *Arguments) { a.Body = nil },
		"json":         func(a *Arguments) { a.Body = json.RawMessage("{") },
		"etag":         func(a *Arguments) { a.IfMatch = "" },
		"retry":        func(a *Arguments) { a.IdempotencyKey = "" },
		"injection":    func(a *Arguments) { a.IfMatch = "tag\r\nX: y" },
	} {
		args := arguments()
		change(&args)
		if _, err := op.Request(t.Context(), args); err == nil {
			t.Error(name)
		}
	}
	for _, path := range []string{"https://other.test/api/v1/items", "//other.test/api/v1/items", "/other"} {
		if _, err := (Operation{Method: "GET", Path: path}).Request(t.Context(), Arguments{}); err == nil {
			t.Error(path)
		}
	}
}

func TestClientRotatesTokenAndReadsResponseMetadata(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/items" || r.Header.Get("Accept") != "application/json" {
			t.Error(r.URL)
		}
		w.Header().Set("ETag", "item")
		w.Header().Set("OLP-Previous-Parent-ETag", "old")
		w.Header().Set("OLP-Parent-ETag", "new")
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(r.Header.Get("Authorization"))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, path)
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{
		Method:          "GET",
		Path:            "/api/v1/items",
		ResponseHeaders: map[string]string{"ETag": "etag", "OLP-Previous-Parent-ETag": "previous_parent_etag", "OLP-Parent-ETag": "parent_etag"},
	}
	if _, e := client.CallClassified(t.Context(), op, Arguments{}); e == nil || e.Kind != Local || strings.Contains(e.Error(), path) {
		t.Fatal(e)
	}
	for _, token := range []string{"one", "two"} {
		if err := os.WriteFile(path, []byte(token+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := client.Call(t.Context(), op, Arguments{})
		if err != nil || got.Status != 201 || got.ETag != "item" || got.PreviousParentETag != "old" ||
			got.ParentETag != "new" || strings.TrimSpace(string(got.Body)) != `"Bearer `+token+`"` {
			t.Error(got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := client.CallClassified(ctx, op, Arguments{}); e == nil || e.Kind != Transport {
		t.Error(e)
	}
	if _, e := client.CallClassified(ctx, Operation{}, Arguments{}); e == nil || e.Kind != InvalidInput {
		t.Error(e)
	}
}

func TestCallErrorClassification(t *testing.T) {
	t.Parallel()
	const known = "https://openllmproxy.dev/problems/not_found"
	for _, tc := range []struct {
		status int
		body   string
		kind   ErrorKind
		code   string
	}{
		{404, `{"type":"` + known + `","detail":"private"}`, API, "not_found"},
		{404, `{"TYPE":"` + known + `"}`, API, ""},
		{404, `{"type":"` + known + `","type":"` + known + `"}`, API, ""},
		{400, `{"type":"https://openllmproxy.dev/problems/unrecognized"}`, API, ""},
		{400, `{"type":"https://other.test/not_found"}`, API, ""},
		{503, "private", API, ""},
		{302, "", API, ""},
		{200, "private", InvalidResponse, ""},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect" {
				t.Error("followed redirect")
				return
			}
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		client, err := NewClientWithToken(server.URL, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		op := Operation{Method: "GET", Path: "/scim/v2/Users"}
		_, failure := client.CallClassified(t.Context(), op, Arguments{})
		server.Close()
		if failure == nil || failure.Kind != tc.kind || failure.Code != tc.code || strings.Contains(failure.Error(), "private") {
			t.Error(tc, failure)
			continue
		}
		if tc.kind == API {
			if cause, ok := errors.AsType[*APIError](failure); !ok || cause.Status != tc.status || failure.Status != tc.status {
				t.Error(tc, failure)
			}
		}
	}
}

func TestClientConfiguration(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"relative",
		"file://example.test",
		"https://user@example.test",
		"https://example.test/path",
		"https://example.test?q",
		"https://example.test#fragment",
	} {
		if _, err := NewClientWithToken(url, "token"); err == nil {
			t.Error(url)
		}
	}
	for _, token := range []string{" ", "a b", "a\nb", "a\x00b", strings.Repeat("x", 4097)} {
		if _, err := NewClientWithToken("https://example.test", token); err == nil {
			t.Error("accepted invalid token")
		}
	}
}
