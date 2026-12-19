package refs_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	genrefs "github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
)

func document(t *testing.T, raw string) oif.Document {
	t.Helper()
	parsed, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 1 << 16})
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return parsed
}

func owned(kind, upstream string) (string, error) {
	if !strings.HasPrefix(upstream, "provider-") {
		return "", resources.ErrNotFound
	}
	return kind + ":" + strings.TrimPrefix(upstream, "provider-"), nil
}

func same(t *testing.T, got []byte, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("result %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("expectation %s: %v", want, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestProjectFrameFastPathAndEscapedKeys(t *testing.T) {
	limits := oif.Limits{MaxBytes: 1 << 16}
	delta := []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\\nworld\"}\n\n")
	got, err := genrefs.ProjectFrame(delta, limits, owned, false)
	if err != nil || string(got) != string(delta) {
		t.Fatalf("delta frame: got %q, err %v", got, err)
	}
	escaped := []byte("event: response.completed\ndata: {\"response\":{\"convers\\u0061tion\":\"provider-c\"}}\n\n")
	got, err = genrefs.ProjectFrame(escaped, limits, owned, false)
	if err != nil || !strings.Contains(string(got), `"conversation:c"`) {
		t.Fatalf("escaped conversation key was not projected: got %q, err %v", got, err)
	}
	escapedContainer := []byte("event: response.output_item.done\ndata: {\"item\":{\"type\":\"code_interpreter_\\u0063all\"}}\n\n")
	if got, err := genrefs.ProjectFrame(escapedContainer, limits, owned, true); err != nil || string(got) != string(escapedContainer) {
		t.Fatalf("authorized container frame = %s, %v", got, err)
	}
	if _, err := genrefs.ProjectFrame(escapedContainer, limits, owned, false); !errors.Is(err, resources.ErrContract) {
		t.Fatalf("escaped container call was not refused: err %v", err)
	}
}

func TestNativeResponseValidationAndProjection(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"id":"other"}`,
		`{"id":"up","object":"file"}`,
		`{"id":"up","status":"unknown"}`,
		`{"id":"up","status":"completed"}`,
		`{"id":"up","output":{}}`,
	} {
		if _, err := genrefs.ValidateNativeResponse(document(t, raw), "", "up"); !errors.Is(err, resources.ErrContract) {
			t.Fatal(raw, err)
		}
	}
	const raw = `{"response":{"id":"up","model":"private","previous_response_id":"parent","status":"completed","output":[{"id":"up"}]},"sequence_number":4}`
	source := document(t, raw)
	native, err := genrefs.ValidateNativeResponse(source, "/response", "up")
	if err != nil {
		t.Fatal(err)
	}
	projection := genrefs.ResponseProjection{UpstreamID: "up", LocalID: "local", Route: "public", PreviousUpstream: "wrong", PreviousLocal: "prior"}
	if _, err := native.Project(projection); !errors.Is(err, resources.ErrContract) {
		t.Fatal(err)
	}
	projection.PreviousUpstream = "parent"
	projected, err := native.Project(projection)
	if err != nil || source.Raw() != raw {
		t.Fatal(err, source.Raw())
	}
	same(t, projected.Bytes(), `{"response":{"id":"local","model":"public","previous_response_id":"prior","status":"completed","output":[{"id":"up"}]},"sequence_number":4}`)
	response, _ := source.Lookup("/response")
	transformed, err := projection.ProjectEvent(source, response, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, transformed.Bytes(), `{"response":{"id":"local","model":"private","previous_response_id":null,"status":"completed","output":[{"id":"up"}]},"sequence_number":4}`)
}

func TestFailedFrameRedaction(t *testing.T) {
	t.Parallel()
	var sensitive egress.Sensitive
	sensitive.Add("private-value")
	const prefix = "event: response.failed\ndata: "
	raw := prefix + `{"error":{"items":["private\u002dvalue","safe"]}}` + "\n\n"
	out, err := genrefs.RedactFailedResponseFrame([]byte(raw), sensitive)
	if err != nil || !strings.HasPrefix(string(out), prefix) || !strings.HasSuffix(string(out), "\n\n") {
		t.Fatal(string(out), err)
	}
	var payload struct{ Error struct{ Items []string } }
	if err := json.Unmarshal(out[len(prefix):], &payload); err != nil ||
		len(payload.Error.Items) != 2 ||
		strings.Contains(payload.Error.Items[0], "private-value") ||
		payload.Error.Items[1] != "safe" {
		t.Fatal(payload, err)
	}
	for _, frame := range []string{"id: private-value\n" + raw, prefix + `{"private-value":1}`, prefix + "[]", "data: {}"} {
		if result, err := genrefs.RedactFailedResponseFrame([]byte(frame), sensitive); err == nil || len(result) != 0 {
			t.Fatal(string(result), err)
		}
	}
}

func TestResponseStateBeforeStorage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field         string
		allow, strict bool
		code          string
	}{
		{`"store":true`, false, false, "policy_conflict"},
		{`"conversation":"c"`, false, false, "unsupported_stateful_reference"},
		{`"previous_response_id":"p"`, false, false, "unsupported_stateful_reference"},
		{`"background":true`, false, false, "unsupported_parameter"},
		{`"background":true,"store":false`, true, true, "state_carrier"},
		{`"input":"hi"`, true, true, "provider_state_unavailable"},
		{`"input":"hi"`, false, false, ""},
	} {
		parsed, err := wire.NewRequest(wire.Responses, "route", false, document(t, "{"+tc.field+"}"))
		if err != nil {
			t.Fatal(err)
		}
		caller := authority.Authority{Policy: authority.KeyPolicy{AllowProviderState: tc.allow}}
		state, e := new(genrefs.Service).ResponseState(t.Context(), &caller, parsed, tc.strict)
		if tc.code != "" {
			if e == nil || e.Code != tc.code || state.Retained {
				t.Fatal(tc, state, e)
			}
			continue
		}
		if e != nil ||
			state.Request == nil ||
			genrefs.StoreRequested(state.Request) ||
			!genrefs.StoreRequested(parsed) ||
			string(state.Request.Field("input")) != `"hi"` {
			t.Fatal(state, e)
		}
	}
}
