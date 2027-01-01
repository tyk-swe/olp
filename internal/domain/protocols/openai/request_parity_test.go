package openai

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

// validateFields reads the conversation of a request from its parsed document
// when it has one and from the copies in fields when it has not, which is what a
// request with a provider's defaults merged into it is validated by. The two are
// held to the same answer for any envelope, the same error to the code, message
// and parameter or none, and the same members read off it.

// legacyParseDocument is parseDocument as it validated an envelope when all of
// its fields, the conversation among them, were copied out of the document as
// json.RawMessage and read from the copies.
func legacyParseDocument(family wire.Format, doc oif.Document) (*wire.Request, error) {
	fields := doc.Fields()
	if fields == nil {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	r, err := wire.NewRequest(family, "", false, doc)
	if err != nil {
		return nil, err
	}
	if err := validateFields(r, fields, oif.Value{}, ""); err != nil {
		return nil, err
	}
	r = r.Validated()
	return r, nil
}

// sameValidation fails the test if the two readings of one envelope differ, and
// says whether it was accepted.
func sameValidation(t testing.TB, family wire.Format, doc oif.Document) bool {
	t.Helper()
	got, gotErr := parseDocument(family, doc, "")
	want, wantErr := legacyParseDocument(family, doc)
	if !reflect.DeepEqual(gotErr, wantErr) || (got == nil) != (want == nil) {
		t.Fatalf("%s\nrequest %.1500s\ndocument: %v\nfields:   %v", family, doc.Raw(), gotErr, wantErr)
	}
	if got != nil && (got.Family != want.Family || got.Route != want.Route || got.Stream != want.Stream || got.IncludeUsage != want.IncludeUsage || !got.IsValidated()) {
		t.Fatalf("%s\nrequest %.1500s\ndocument: %+v\nfields:   %+v", family, doc.Raw(), got, want)
	}
	return got != nil
}

func FuzzTheConversationIsValidatedAsTheFieldsAreValidated(f *testing.F) {
	f.Add([]byte(`{"model":"route","messages":[{"role":"user","content":"hi"},{"role":"assistant"}]}`))
	f.Add([]byte(`{"model":"route","messages":[{"role":"user"},[]]}`))
	f.Add([]byte(`{"model":"route","input":[{"type":"message","content":[{"type":"input_file","file_id":"f"}]},"x"],"stream":true}`))
	f.Add([]byte(`{"model":"route","input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","file_id":null}},{"id":"i"}]}`))
	f.Add([]byte(`{"model":"route","input":"text","max_output_tokens":5,"tools":[{}]}`))
	f.Add([]byte(`{"model":"route","messages":[{"role":"user","content":"x"}],"stream":true,"stream_options":{"include_usage":true}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := oif.ParseJSON(data, oif.Limits{MaxBytes: 16 << 10, MaxNodes: 1024, MaxDepth: 32})
		if err != nil {
			return
		}
		for _, family := range []wire.Format{wire.Chat, wire.Responses, wire.InputTokens, wire.Embeddings} {
			sameValidation(t, family, doc)
		}
	})
}

func TestChatTokenLimitsValidation(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantCode  string
		wantParam string
	}{
		{
			name:      "both numeric rejected",
			body:      `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"max_completion_tokens":32}`,
			wantCode:  "invalid_value",
			wantParam: "max_completion_tokens",
		},
		{
			name: "max_tokens numeric with null max_completion_tokens",
			body: `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"max_completion_tokens":null}`,
		},
		{
			name: "null max_tokens with max_completion_tokens numeric",
			body: `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":null,"max_completion_tokens":32}`,
		},
		{
			name: "both null",
			body: `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":null,"max_completion_tokens":null}`,
		},
		{
			name: "max_tokens only",
			body: `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`,
		},
		{
			name: "max_completion_tokens only",
			body: `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseSource([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseSource: %v", err)
			}
			accepted := sameValidation(t, wire.Chat, doc)
			_, err = Parse(wire.Chat, []byte(tc.body))
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("expected valid request, got error: %v", err)
				}
				if !accepted {
					t.Fatalf("expected sameValidation to accept request")
				}
				return
			}
			if accepted {
				t.Fatalf("expected sameValidation to reject request")
			}
			var reqErr *wire.RequestError
			if !errors.As(err, &reqErr) {
				t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
			}
			if reqErr.Code != tc.wantCode || reqErr.Param != tc.wantParam {
				t.Fatalf("got code=%q param=%q, want code=%q param=%q", reqErr.Code, reqErr.Param, tc.wantCode, tc.wantParam)
			}
		})
	}
}

func TestEncodeFieldsChatTokenLimits(t *testing.T) {
	t.Run("defensive guard rejects unvalidated request with both numeric limits", func(t *testing.T) {
		doc, err := ParseSource([]byte(`{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"max_completion_tokens":32}`))
		if err != nil {
			t.Fatalf("ParseSource: %v", err)
		}
		req, err := wire.NewRequest(wire.Chat, "route", false, doc)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		_, _, err = EncodeFieldsWithProvenance(req, "upstream-model", nil)
		var reqErr *wire.RequestError
		if !errors.As(err, &reqErr) {
			t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
		}
		if reqErr.Code != "invalid_value" || reqErr.Param != "max_completion_tokens" {
			t.Fatalf("got code=%q param=%q, want code=%q param=%q", reqErr.Code, reqErr.Param, "invalid_value", "max_completion_tokens")
		}
	})

	cases := []struct {
		name              string
		body              string
		defaults          map[string]json.RawMessage
		wantMaxTokens     string
		wantMaxCompletion string
	}{
		{
			name:              "caller max_tokens with null max_completion_tokens drops default max_completion_tokens",
			body:              `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"max_completion_tokens":null}`,
			defaults:          map[string]json.RawMessage{"max_completion_tokens": json.RawMessage(`64`)},
			wantMaxTokens:     "16",
			wantMaxCompletion: "",
		},
		{
			name:              "caller max_completion_tokens with null max_tokens drops default max_tokens",
			body:              `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":null,"max_completion_tokens":32}`,
			defaults:          map[string]json.RawMessage{"max_tokens": json.RawMessage(`64`)},
			wantMaxTokens:     "",
			wantMaxCompletion: "32",
		},
		{
			name:              "caller max_tokens drops default max_completion_tokens",
			body:              `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`,
			defaults:          map[string]json.RawMessage{"max_completion_tokens": json.RawMessage(`64`)},
			wantMaxTokens:     "16",
			wantMaxCompletion: "",
		},
		{
			name:              "caller max_completion_tokens drops default max_tokens",
			body:              `{"model":"route","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32}`,
			defaults:          map[string]json.RawMessage{"max_tokens": json.RawMessage(`64`)},
			wantMaxTokens:     "",
			wantMaxCompletion: "32",
		},
		{
			name:              "provider default applies when caller omits both",
			body:              `{"model":"route","messages":[{"role":"user","content":"hi"}]}`,
			defaults:          map[string]json.RawMessage{"max_completion_tokens": json.RawMessage(`64`)},
			wantMaxTokens:     "",
			wantMaxCompletion: "64",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := Parse(wire.Chat, []byte(tc.body))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			out, _, err := EncodeFieldsWithProvenance(req, "upstream-model", tc.defaults)
			if err != nil {
				t.Fatalf("EncodeFieldsWithProvenance: %v", err)
			}
			gotMax := string(out["max_tokens"])
			gotMaxCompletion := string(out["max_completion_tokens"])
			if gotMax != tc.wantMaxTokens || gotMaxCompletion != tc.wantMaxCompletion {
				t.Fatalf("got max_tokens=%q max_completion_tokens=%q, want max_tokens=%q max_completion_tokens=%q", gotMax, gotMaxCompletion, tc.wantMaxTokens, tc.wantMaxCompletion)
			}
		})
	}
}

func TestEmbeddingsEncodingFormatValidation(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantCode  string
		wantParam string
	}{
		{
			name: "omitted",
			body: `{"model":"route","input":"hello"}`,
		},
		{
			name: "null",
			body: `{"model":"route","input":"hello","encoding_format":null}`,
		},
		{
			name: "float",
			body: `{"model":"route","input":"hello","encoding_format":"float"}`,
		},
		{
			name: "base64",
			body: `{"model":"route","input":"hello","encoding_format":"base64"}`,
		},
		{
			name:      "empty string",
			body:      `{"model":"route","input":"hello","encoding_format":""}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "unsupported int8",
			body:      `{"model":"route","input":"hello","encoding_format":"int8"}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "unsupported binary",
			body:      `{"model":"route","input":"hello","encoding_format":"binary"}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "number",
			body:      `{"model":"route","input":"hello","encoding_format":123}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "boolean",
			body:      `{"model":"route","input":"hello","encoding_format":true}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "array",
			body:      `{"model":"route","input":"hello","encoding_format":[]}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
		{
			name:      "object",
			body:      `{"model":"route","input":"hello","encoding_format":{}}`,
			wantCode:  "invalid_value",
			wantParam: "encoding_format",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseSource([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseSource: %v", err)
			}
			accepted := sameValidation(t, wire.Embeddings, doc)
			_, err = Parse(wire.Embeddings, []byte(tc.body))
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("expected valid request, got error: %v", err)
				}
				if !accepted {
					t.Fatalf("expected sameValidation to accept request")
				}
				return
			}
			if accepted {
				t.Fatalf("expected sameValidation to reject request")
			}
			var reqErr *wire.RequestError
			if !errors.As(err, &reqErr) {
				t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
			}
			if reqErr.Code != tc.wantCode || reqErr.Param != tc.wantParam {
				t.Fatalf("got code=%q param=%q, want code=%q param=%q", reqErr.Code, reqErr.Param, tc.wantCode, tc.wantParam)
			}
		})
	}
}

func TestResponsesContinuationValidation(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantCode  string
		wantParam string
	}{
		{
			name:      "previous_response_id and string conversation rejected",
			body:      `{"model":"route","input":"hi","previous_response_id":"resp_1","conversation":"conv_1"}`,
			wantCode:  "invalid_value",
			wantParam: "conversation",
		},
		{
			name:      "previous_response_id and object conversation rejected",
			body:      `{"model":"route","input":"hi","previous_response_id":"resp_1","conversation":{"id":"conv_1"}}`,
			wantCode:  "invalid_value",
			wantParam: "conversation",
		},
		{
			name:      "previous_response_id and conversation rejected with omitted input",
			body:      `{"model":"route","previous_response_id":"resp_1","conversation":"conv_1"}`,
			wantCode:  "invalid_value",
			wantParam: "conversation",
		},
		{
			name:      "empty previous_response_id rejected with input",
			body:      `{"model":"route","input":"hi","previous_response_id":""}`,
			wantCode:  "invalid_value",
			wantParam: "previous_response_id",
		},
		{
			name:      "empty previous_response_id rejected with omitted input",
			body:      `{"model":"route","previous_response_id":""}`,
			wantCode:  "invalid_value",
			wantParam: "previous_response_id",
		},
		{
			name:      "empty previous_response_id rejected with null input",
			body:      `{"model":"route","input":null,"previous_response_id":""}`,
			wantCode:  "invalid_value",
			wantParam: "previous_response_id",
		},
		{
			name:      "non-string previous_response_id rejected",
			body:      `{"model":"route","input":"hi","previous_response_id":123}`,
			wantCode:  "invalid_value",
			wantParam: "previous_response_id",
		},
		{
			name:      "empty conversation string rejected with omitted input",
			body:      `{"model":"route","conversation":""}`,
			wantCode:  "invalid_value",
			wantParam: "conversation",
		},
		{
			name:      "empty conversation object id rejected with omitted input",
			body:      `{"model":"route","conversation":{"id":""}}`,
			wantCode:  "invalid_value",
			wantParam: "conversation",
		},
		{
			name: "previous_response_id with null conversation allowed",
			body: `{"model":"route","input":"hi","previous_response_id":"resp_1","conversation":null}`,
		},
		{
			name: "previous_response_id with null conversation and omitted input allowed",
			body: `{"model":"route","previous_response_id":"resp_1","conversation":null}`,
		},
		{
			name: "null previous_response_id with string conversation allowed",
			body: `{"model":"route","input":"hi","previous_response_id":null,"conversation":"conv_1"}`,
		},
		{
			name: "null previous_response_id with object conversation and null input allowed",
			body: `{"model":"route","input":null,"previous_response_id":null,"conversation":{"id":"conv_1"}}`,
		},
		{
			name: "both null with input allowed",
			body: `{"model":"route","input":"hi","previous_response_id":null,"conversation":null}`,
		},
		{
			name:      "both null with omitted input rejected",
			body:      `{"model":"route","previous_response_id":null,"conversation":null}`,
			wantCode:  "missing_required_parameter",
			wantParam: "input",
		},
		{
			name: "prompt continuation with omitted input allowed",
			body: `{"model":"route","prompt":{"id":"pmpt_1"}}`,
		},
	}

	for _, family := range []wire.Format{wire.Responses, wire.InputTokens} {
		for _, tc := range cases {
			t.Run(string(family)+"/"+tc.name, func(t *testing.T) {
				doc, err := ParseSource([]byte(tc.body))
				if err != nil {
					t.Fatalf("ParseSource: %v", err)
				}
				accepted := sameValidation(t, family, doc)
				_, err = Parse(family, []byte(tc.body))
				if tc.wantCode == "" {
					if err != nil {
						t.Fatalf("expected valid request, got error: %v", err)
					}
					if !accepted {
						t.Fatalf("expected sameValidation to accept request")
					}
					return
				}
				if accepted {
					t.Fatalf("expected sameValidation to reject request")
				}
				var reqErr *wire.RequestError
				if !errors.As(err, &reqErr) {
					t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
				}
				if reqErr.Code != tc.wantCode || reqErr.Param != tc.wantParam {
					t.Fatalf("got code=%q param=%q, want code=%q param=%q", reqErr.Code, reqErr.Param, tc.wantCode, tc.wantParam)
				}
			})
		}
	}

	t.Run("ValidateWithChanges rejects conflicting continuation fields", func(t *testing.T) {
		req, err := Parse(wire.Responses, []byte(`{"model":"route","input":"hi","previous_response_id":"resp_1"}`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		err = ValidateWithChanges(req, map[string]json.RawMessage{"conversation": json.RawMessage(`"conv_1"`)}, nil)
		var reqErr *wire.RequestError
		if !errors.As(err, &reqErr) {
			t.Fatalf("expected *wire.RequestError, got %T (%v)", err, err)
		}
		if reqErr.Code != "invalid_value" || reqErr.Param != "conversation" {
			t.Fatalf("got code=%q param=%q, want code=%q param=%q", reqErr.Code, reqErr.Param, "invalid_value", "conversation")
		}
	})
}
