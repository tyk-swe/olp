package protocols

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
)

func parseEmbeddings(t *testing.T, body string) *wire.Request {
	t.Helper()
	r, err := Parse(wire.Embeddings, []byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestVoyageEmbeddingTextInputValidation(t *testing.T) {
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{`"text"`, true},
		{`""`, true},
		{`["first","second"]`, true},
		{`null`, false},
		{`[]`, false},
		{`[null]`, false},
		{`["first",null]`, false},
	} {
		rawErr := validateProfile("voyage", wire.Embeddings, Object{"input": json.RawMessage(tc.input)})
		if (rawErr == nil) != tc.valid {
			t.Fatalf("input %s: raw error %v, valid %t", tc.input, rawErr, tc.valid)
		}
	}
	for _, input := range []string{`"text"`, `["first","second"]`} {
		request := parseEmbeddings(t, `{"model":"route","input":`+input+`}`)
		defaults := Object{"dimensions": json.RawMessage("256")}
		if _, _, err := Encode(request, "openai_compatible", "voyage", "upstream-model", defaults); err != nil {
			t.Fatalf("valid text input %s rejected: %v", input, err)
		}
	}
}

func parseRerank(t *testing.T, body string) *wire.Request {
	t.Helper()
	r, err := openai.Parse(wire.Rerank, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRerankDecodeRejects(t *testing.T) {
	if _, err := Parse(wire.Rerank, []byte(`{"model":"route","query":"q","documents":["a",null]}`), "route"); err == nil {
		t.Fatal("accepted a null document as an empty string")
	}
	r := parseRerank(t, `{"model":"route","query":"q","documents":["a","b"],"return_documents":true}`)
	for _, body := range []string{
		`{"results":[{"index":0,"relevance_score":0.5},{"index":0,"relevance_score":0.6}]}`,
		`{"results":[{"index":2,"relevance_score":0.5}]}`,
		`{"results":[{"index":-1,"relevance_score":0.5}]}`,
		`{"results":[]}`,
		`{"usage":{"total_tokens":-1},"data":[{"index":0,"relevance_score":0.5}]}`,
		`not json`,
	} {
		if _, err := DecodeRequest(wire.Rerank, wire.Rerank, []byte(body), "route", "", r); err == nil {
			t.Fatalf("invalid rerank response accepted: %s", body)
		}
	}
	for _, body := range []string{
		`{"results":[{"index":0,"relevance_score":1.5}]}`,
		`{"results":[{"index":0,"relevance_score":-0.1}]}`,
	} {
		if _, err := DecodeRequest(wire.Rerank, wire.Rerank, []byte(body), "route", "", r); err != nil {
			t.Fatalf("raw logit rerank score rejected: %s (%v)", body, err)
		}
	}
}

func TestRerankHonorsDispatchedResultLimit(t *testing.T) {
	t.Parallel()
	caller := parseRerank(t, `{"model":"route","query":"q","documents":["a","b"],"top_n":1}`)
	for _, tc := range []struct {
		family       wire.Format
		vendor, body string
	}{
		{wire.Rerank, "cohere", `{"results":[{"index":1,"relevance_score":1},{"index":0,"relevance_score":0}]}`},
		{wire.Rerank, "voyage", `{"data":[{"index":1,"relevance_score":1},{"index":0,"relevance_score":0}]}`},
		{wire.BedrockRerank, "bedrock", `{"results":[{"index":1,"relevanceScore":1},{"index":0,"relevanceScore":0}]}`},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			prepared, family, err := PrepareTarget(caller, tc.family, "openai_compatible", tc.vendor, "upstream", nil, false)
			if err != nil {
				t.Fatal(err)
			}
			native, err := wire.NewRequest(family, "route", false, prepared.Document())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := PrepareResponse(native, caller, "route", "").Project([]byte(tc.body)); err == nil {
				t.Fatalf("accepted two results for %s", prepared.Document().Raw())
			}
		})
	}
}

func TestPreparedRerankInheritsReturnDocuments(t *testing.T) {
	t.Parallel()
	caller := parseRerank(t, `{"model":"route","query":"q","documents":["first",{"text":"second"}],"top_n":1}`)
	dispatched, err := caller.WithField("return_documents", raw(true))
	if err != nil {
		t.Fatal(err)
	}
	codec := PrepareResponse(dispatched, caller, "route", "")
	projected, err := codec.Project([]byte(`{"results":[{"index":1,"relevance_score":0.5}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if diff := sameJSON(t, projected.Body, `{"object":"list","model":"route","results":[{"index":1,"relevance_score":0.5,"document":"second"}]}`); diff != "" {
		t.Fatal(diff)
	}
}

func TestEmbeddingAndRerankUsageAccounting(t *testing.T) {
	t.Parallel()
	embeddings := parseEmbeddings(t, `{"model":"route","input":["a","b"]}`)
	single := parseEmbeddings(t, `{"model":"route","input":"a"}`)
	rerank := parseRerank(t, `{"model":"route","query":"q","documents":["a","b"]}`)
	const openaiData = `{"object":"list","model":"m","data":[{"object":"embedding","index":0,"embedding":[0.5]},{"object":"embedding","index":1,"embedding":[0.25]}]`
	const results = `{"results":[{"index":0,"relevance_score":0.5}]`
	for _, tc := range []struct {
		name       string
		wire       wire.Format
		target     wire.Format
		request    *wire.Request
		body, want string
	}{
		{"OpenAI prompt tokens", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `,"usage":{"prompt_tokens":4,"total_tokens":4}}`, `{"input_tokens":4,"output_tokens":0,"total_tokens":4}`},
		{"OpenAI reported total", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `,"usage":{"prompt_tokens":4,"total_tokens":6}}`, `{"input_tokens":4,"output_tokens":0,"total_tokens":6}`},
		{"OpenAI total below prompt", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `,"usage":{"prompt_tokens":4,"total_tokens":3}}`, ""},
		{"OpenAI total only", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `,"usage":{"total_tokens":6}}`, `{"input_tokens":6,"output_tokens":0,"total_tokens":6}`},
		{"OpenAI usage absent", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `}`, `null`},
		{"OpenAI usage without counts", wire.Embeddings, wire.Embeddings, embeddings, openaiData + `,"usage":{}}`, ""},
		{"Vertex predictions are summed", wire.VertexEmbeddings, wire.Embeddings, embeddings, `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":3}}},{"embeddings":{"values":[0.25],"statistics":{"token_count":4}}}]}`, `{"input_tokens":7,"output_tokens":0,"total_tokens":7}`},
		// token_count covers one prediction's input,
		// https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/models/text-embeddings-api, accessed 2026-11-28.
		{"Vertex partial counts are unobserved", wire.VertexEmbeddings, wire.Embeddings, embeddings, `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":3}}},{"embeddings":{"values":[0.25]}}]}`, `null`},
		{"Vertex negative count", wire.VertexEmbeddings, wire.Embeddings, embeddings, `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":-1}}},{"embeddings":{"values":[0.25],"statistics":{"token_count":4}}}]}`, ""},
		{"Vertex count overflow", wire.VertexEmbeddings, wire.Embeddings, embeddings, `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":9223372036854775807}}},{"embeddings":{"values":[0.25],"statistics":{"token_count":1}}}]}`, ""},
		{"Bedrock Titan", wire.BedrockEmbeddings, wire.Embeddings, single, `{"embedding":[0.5],"inputTextTokenCount":5}`, `{"input_tokens":5,"output_tokens":0,"total_tokens":5}`},
		{"Bedrock Titan without count", wire.BedrockEmbeddings, wire.Embeddings, single, `{"embedding":[0.5]}`, ""},
		{"rerank tokens", wire.Rerank, wire.Rerank, rerank, results + `,"usage":{"total_tokens":42}}`, `{"input_tokens":42,"output_tokens":0,"total_tokens":42}`},
		{"rerank search units", wire.Rerank, wire.Rerank, rerank, results + `,"meta":{"billed_units":{"search_units":2}}}`, `{"input_tokens":0,"output_tokens":0,"total_tokens":0,"media_units":"2"}`},
		{"rerank negative search units", wire.Rerank, wire.Rerank, rerank, results + `,"meta":{"billed_units":{"search_units":-2}}}`, ""},
		{"rerank usage without total", wire.Rerank, wire.Rerank, rerank, results + `,"usage":{}}`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := DecodeRequest(tc.wire, tc.target, []byte(tc.body), "route", "", tc.request)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted %s", tc.body)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertUsageJSON(t, c.Usage, tc.want)
		})
	}
}
