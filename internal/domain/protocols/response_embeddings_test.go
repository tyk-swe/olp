package protocols

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestFloatVectorValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  string
		want []float64
	}{
		{"single", `[0.5]`, []float64{0.5}},
		{"mixed", `[0.5,-0.25,1e-5,0,1]`, []float64{0.5, -0.25, 1e-5, 0, 1}},
		{"whitespace", `[ 1.25 , -2.5 ]`, []float64{1.25, -2.5}},
	} {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := floatVector(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("floatVector(%s) error = %v", tc.raw, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len = %d, want %d", len(got), len(tc.want))
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("got[%d] = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty_raw", ``},
		{"top_null", `null`},
		{"empty_array", `[]`},
		{"only_null", `[null]`},
		{"trailing_null", `[0.5, null]`},
		{"leading_null", `[null, 0.5]`},
		{"middle_null", `[0.5,null,0.25]`},
		{"string_element", `[0.5, "0.25"]`},
		{"only_string", `["0.5"]`},
		{"bool_true", `[0.5, true]`},
		{"bool_false", `[false]`},
		{"object_element", `[{}]`},
		{"nested_array", `[[]]`},
		{"object_root", `{}`},
		{"number_root", `123`},
		{"string_root", `"abc"`},
		{"float64_overflow", `[1e999]`},
	} {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			_, err := floatVector(json.RawMessage(tc.raw))
			var pe *wire.ProtocolError
			if !errors.As(err, &pe) || pe.Detail != "invalid embedding vector" {
				t.Fatalf("floatVector(%s) err = %v, want ProtocolError(%q)", tc.raw, err, "invalid embedding vector")
			}
		})
	}
}

func TestEmbeddingsBase64AndFloatEncoding(t *testing.T) {
	t.Parallel()

	float32Base64 := func(vals ...float32) string {
		buf := make([]byte, 4*len(vals))
		for i, v := range vals {
			binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
		}
		return base64.StdEncoding.EncodeToString(buf)
	}

	t.Run("nativeEmbeddingsCompletion float and base64", func(t *testing.T) {
		usage := &wire.Usage{InputTokens: 4, TotalTokens: 4}
		cFloat, err := nativeEmbeddingsCompletion([][]float64{{0.5, -0.25}}, "route", "float", usage, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantFloat := `{"data":[{"embedding":[0.5,-0.25],"index":0,"object":"embedding"}],"model":"route","object":"list","usage":{"prompt_tokens":4,"total_tokens":4}}`
		if string(cFloat.Body) != wantFloat {
			t.Fatalf("got %s, want %s", cFloat.Body, wantFloat)
		}

		cB64, err := nativeEmbeddingsCompletion([][]float64{{0.5, -0.25}}, "route", "base64", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantB64 := fmt.Sprintf(`{"data":[{"embedding":%q,"index":0,"object":"embedding"}],"model":"route","object":"list"}`, float32Base64(0.5, -0.25))
		if string(cB64.Body) != wantB64 {
			t.Fatalf("got %s, want %s", cB64.Body, wantB64)
		}
	})

	t.Run("nativeEmbeddingsCompletion validation errors", func(t *testing.T) {
		req := parseEmbeddings(t, `{"model":"route","input":"a","dimensions":2}`)
		for _, tc := range []struct {
			name     string
			vectors  [][]float64
			encoding string
			req      *wire.Request
			detail   string
		}{
			{"empty vector", [][]float64{{}}, "float", nil, "invalid embedding vector"},
			{"dim mismatch", [][]float64{{0.5}}, "float", req, "embedding dimensions do not match request"},
			{"nan", [][]float64{{math.NaN()}}, "float", nil, "non-finite embedding"},
			{"inf", [][]float64{{math.Inf(1)}}, "float", nil, "non-finite embedding"},
			{"float32 overflow", [][]float64{{1e300}}, "base64", nil, "embedding exceeds float32 range"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := nativeEmbeddingsCompletion(tc.vectors, "route", tc.encoding, nil, tc.req)
				var pe *wire.ProtocolError
				if !errors.As(err, &pe) || pe.Detail != tc.detail {
					t.Fatalf("err = %v, want ProtocolError(%q)", err, tc.detail)
				}
			})
		}
	})

	t.Run("same-protocol decodeEmbeddings preserves raw floats and transcodes base64", func(t *testing.T) {
		// Trailing zero in raw float array (0.50) proves validated raw JSON is preserved without re-marshaling.
		rawFloatBody := []byte(`{"object":"list","model":"up","data":[{"object":"embedding","index":0,"embedding":[0.50,-0.25]}]}`)
		for _, enc := range []string{"", "float"} {
			c, err := decodeEmbeddings(rawFloatBody, "route", enc, nil)
			if err != nil {
				t.Fatalf("encoding=%q: %v", enc, err)
			}
			if !bytes.Contains(c.Body, []byte(`[0.50,-0.25]`)) {
				t.Fatalf("encoding=%q did not preserve raw float array: %s", enc, c.Body)
			}
		}

		// Float -> base64 transcoding.
		cToB64, err := decodeEmbeddings(rawFloatBody, "route", "base64", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantEncoded := float32Base64(0.5, -0.25)
		if !bytes.Contains(cToB64.Body, []byte(wantEncoded)) {
			t.Fatalf("expected base64 %q in %s", wantEncoded, cToB64.Body)
		}

		// Base64 -> float transcoding.
		rawB64Body := []byte(fmt.Sprintf(`{"object":"list","model":"up","data":[{"object":"embedding","index":0,"embedding":%q}]}`, wantEncoded))
		cToFloat, err := decodeEmbeddings(rawB64Body, "route", "float", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(cToFloat.Body, []byte(`[0.5,-0.25]`)) {
			t.Fatalf("expected decoded float array in %s", cToFloat.Body)
		}

		// Base64 -> base64 preserves base64 string.
		cKeepB64, err := decodeEmbeddings(rawB64Body, "route", "base64", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(cKeepB64.Body, []byte(wantEncoded)) {
			t.Fatalf("expected preserved base64 %q in %s", wantEncoded, cKeepB64.Body)
		}
	})

	t.Run("same-protocol decodeEmbeddings validation errors", func(t *testing.T) {
		req := parseEmbeddings(t, `{"model":"route","input":["a","b"],"dimensions":2}`)
		nanB64 := float32Base64(float32(math.NaN()), 0.5)
		for _, tc := range []struct {
			name     string
			body     string
			encoding string
			req      *wire.Request
			detail   string
		}{
			{"null element", `{"data":[{"index":0,"embedding":[0.5,null]}]}`, "float", nil, "invalid embedding vector"},
			{"duplicate index", `{"data":[{"index":0,"embedding":[0.5,0.25]},{"index":0,"embedding":[0.5,0.25]}]}`, "float", req, "invalid embedding index"},
			{"out of range index", `{"data":[{"index":0,"embedding":[0.5,0.25]},{"index":2,"embedding":[0.5,0.25]}]}`, "float", req, "invalid embedding index"},
			{"dim mismatch", `{"data":[{"index":0,"embedding":[0.5]},{"index":1,"embedding":[0.5,0.25]}]}`, "float", req, "embedding dimensions do not match request"},
			{"float32 overflow", `{"data":[{"index":0,"embedding":[1e300]}]}`, "base64", nil, "embedding exceeds float32 range"},
			{"invalid base64", `{"data":[{"index":0,"embedding":"not!valid!base64"}]}`, "float", nil, "invalid base64 embedding"},
			{"non-finite base64", fmt.Sprintf(`{"data":[{"index":0,"embedding":%q}]}`, nanB64), "float", nil, "non-finite embedding"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := decodeEmbeddings([]byte(tc.body), "route", tc.encoding, tc.req)
				var pe *wire.ProtocolError
				if !errors.As(err, &pe) || pe.Detail != tc.detail {
					t.Fatalf("err = %v, want ProtocolError(%q)", err, tc.detail)
				}
			})
		}
	})
}

func TestProjectDecodedParityAndReuse(t *testing.T) {
	t.Parallel()

	assertParityAndReuse := func(t *testing.T, codec ResponseCodec, body []byte) {
		t.Helper()
		native, err := codec.Native(body)
		if err != nil {
			t.Fatalf("Native failed: %v", err)
		}
		want, err := codec.Project(body)
		if err != nil {
			t.Fatalf("Project failed: %v", err)
		}
		got, err := codec.ProjectDecoded(body, native)
		if err != nil {
			t.Fatalf("ProjectDecoded failed: %v", err)
		}
		if !bytes.Equal(got.Body, want.Body) {
			t.Fatalf("ProjectDecoded body mismatch:\ngot:  %s\nwant: %s", got.Body, want.Body)
		}
		if got.FinishReason != want.FinishReason {
			t.Fatalf("FinishReason = %q, want %q", got.FinishReason, want.FinishReason)
		}
		if got.Document.Valid() {
			t.Fatalf("expected cross-family ProjectDecoded to clear carried oif.Document")
		}

		// Verify carried oif.Document on native is cleared on cross-family return.
		nativeWithDoc := *native
		nativeWithDoc.Document = native.Native.Source()
		cleared, err := codec.ProjectDecoded(body, &nativeWithDoc)
		if err != nil {
			t.Fatalf("ProjectDecoded(with doc) failed: %v", err)
		}
		if cleared.Document.Valid() {
			t.Fatalf("expected ProjectDecoded to clear carried oif.Document on cross-family return")
		}

		// Regression check: ProjectDecoded must reuse native without re-parsing invalid raw bytes.
		fromInvalidRaw, err := codec.ProjectDecoded([]byte(`{"corrupted": not valid json`), native)
		if err != nil {
			t.Fatalf("ProjectDecoded re-parsed raw body instead of reusing native: %v", err)
		}
		if !bytes.Equal(fromInvalidRaw.Body, want.Body) {
			t.Fatalf("ProjectDecoded(invalid raw) body mismatch:\ngot:  %s\nwant: %s", fromInvalidRaw.Body, want.Body)
		}
	}

	t.Run("cross-protocol embeddings", func(t *testing.T) {
		cases := []struct {
			name         string
			nativeFormat wire.Format
			items        int
			body         string
		}{
			{"GeminiEmbeddings", wire.GeminiEmbeddings, 1, `{"embedding":{"values":[0.5,-0.25]},"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`},
			{"GeminiEmbeddingsBatch", wire.GeminiEmbeddings, 2, `{"embeddings":[{"values":[0.5,-0.25]},{"values":[0.125,1]}],"usageMetadata":{"promptTokenCount":6,"totalTokenCount":6}}`},
			{"VertexEmbeddings", wire.VertexEmbeddings, 2, `{"predictions":[{"embeddings":{"values":[0.5,-0.25],"statistics":{"token_count":3}}},{"embeddings":{"values":[0.125,1],"statistics":{"token_count":4}}}]}`},
			{"BedrockEmbeddings", wire.BedrockEmbeddings, 1, `{"embedding":[0.5,-0.25],"inputTextTokenCount":5}`},
		}
		for _, tc := range cases {
			for _, enc := range []string{"", "float", "base64"} {
				t.Run(tc.name+"/enc="+enc, func(t *testing.T) {
					codec := makeEmbeddingsCodec(t, tc.nativeFormat, tc.items, enc)
					assertParityAndReuse(t, codec, []byte(tc.body))
				})
			}
		}
	})

	t.Run("cross-protocol rerank", func(t *testing.T) {
		for _, returnDocs := range []bool{false, true} {
			t.Run(fmt.Sprintf("BedrockRerank/return_documents=%t", returnDocs), func(t *testing.T) {
				reqBody := fmt.Sprintf(`{"model":"team-rerank","query":"q","documents":["doc zero","doc one"],"top_n":2,"return_documents":%t}`, returnDocs)
				caller, err := Parse(wire.Rerank, []byte(reqBody), "team-rerank")
				if err != nil {
					t.Fatal(err)
				}
				prepared, family, err := PrepareTarget(caller, wire.BedrockRerank, "openai_compatible", "bedrock", "arn:aws:bedrock:us-east-1::foundation-model/cohere.rerank-v3-5:0", nil, false)
				if err != nil {
					t.Fatal(err)
				}
				nativeReq, err := wire.NewRequest(family, "team-rerank", false, prepared.Document())
				if err != nil {
					t.Fatal(err)
				}
				codec := PrepareResponse(nativeReq, caller, "team-rerank", "")
				body := []byte(`{"results":[{"index":1,"relevanceScore":0.9},{"index":0,"relevanceScore":0.2}]}`)
				assertParityAndReuse(t, codec, body)
			})
		}
	})

	t.Run("cross-protocol token_count", func(t *testing.T) {
		countFormats := []struct {
			format wire.Format
			req    string
			resp   string
		}{
			{wire.InputTokens, `{"model":"team-route","input":"hello"}`, `{"object":"response.input_tokens","input_tokens":42}`},
			{wire.AnthropicCount, `{"model":"team-route","messages":[{"role":"user","content":"hello"}]}`, `{"input_tokens":42}`},
			{wire.GeminiCount, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`, `{"totalTokens":42}`},
			{wire.BedrockCount, `{"input":{"converse":{"messages":[{"role":"user","content":[{"text":"hello"}]}]}}}`, `{"inputTokens":42}`},
		}
		parseCountReq := func(t *testing.T, f wire.Format, rawReq string) *wire.Request {
			t.Helper()
			doc, err := oif.ParseJSON([]byte(rawReq), oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			req, err := wire.NewRequest(f, "team-route", false, doc)
			if err != nil {
				t.Fatal(err)
			}
			return req
		}
		for _, src := range countFormats {
			for _, dst := range countFormats {
				if src.format == dst.format {
					continue
				}
				t.Run(string(src.format)+"_to_"+string(dst.format), func(t *testing.T) {
					nativeReq := parseCountReq(t, src.format, src.req)
					callerReq := parseCountReq(t, dst.format, dst.req)
					codec := PrepareResponse(nativeReq, callerReq, "team-route", "")
					assertParityAndReuse(t, codec, []byte(src.resp))
				})
			}
		}
	})
}

func buildFloatArrayJSON(dims int) string {
	var sb strings.Builder
	sb.Grow(dims * 10)
	sb.WriteByte('[')
	for i := range dims {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, "%.6f", math.Sin(float64(i+1))*0.5)
	}
	sb.WriteByte(']')
	return sb.String()
}

func buildOpenAIEmbeddingsBody(items, dims int) []byte {
	vec := buildFloatArrayJSON(dims)
	var sb strings.Builder
	sb.Grow(items*(len(vec)+48) + 128)
	sb.WriteString(`{"object":"list","model":"upstream-embed","data":[`)
	for i := range items {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"object":"embedding","index":%d,"embedding":%s}`, i, vec)
	}
	fmt.Fprintf(&sb, `],"usage":{"prompt_tokens":%d,"total_tokens":%d}}`, items*8, items*8)
	return []byte(sb.String())
}

func buildGeminiBatchEmbeddingsBody(items, dims int) []byte {
	vec := buildFloatArrayJSON(dims)
	var sb strings.Builder
	sb.Grow(items*(len(vec)+16) + 96)
	sb.WriteString(`{"embeddings":[`)
	for i := range items {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"values":%s}`, vec)
	}
	fmt.Fprintf(&sb, `],"usageMetadata":{"promptTokenCount":%d,"totalTokenCount":%d}}`, items*8, items*8)
	return []byte(sb.String())
}

func buildVertexEmbeddingsBody(items, dims int) []byte {
	vec := buildFloatArrayJSON(dims)
	var sb strings.Builder
	sb.Grow(items*(len(vec)+64) + 64)
	sb.WriteString(`{"predictions":[`)
	for i := range items {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"embeddings":{"values":%s,"statistics":{"token_count":8}}}`, vec)
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

func makeEmbeddingsCodec(tb testing.TB, nativeFormat wire.Format, items int, encoding string) ResponseCodec {
	tb.Helper()
	inputs := make([]string, items)
	for i := range inputs {
		inputs[i] = fmt.Sprintf("item-%d", i)
	}
	reqMap := map[string]any{
		"model": "team-embed",
		"input": inputs,
	}
	if encoding != "" {
		reqMap["encoding_format"] = encoding
	}
	reqBytes, err := json.Marshal(reqMap)
	if err != nil {
		tb.Fatal(err)
	}
	caller, err := Parse(wire.Embeddings, reqBytes, "team-embed")
	if err != nil {
		tb.Fatal(err)
	}
	if nativeFormat == wire.Embeddings {
		return PrepareResponse(caller, caller, "team-embed", encoding)
	}
	encoded, actualFormat, err := EncodeTarget(caller, nativeFormat, "", "", "upstream-embed", nil)
	if err != nil {
		tb.Fatal(err)
	}
	doc, err := oif.ParseJSON(encoded, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		tb.Fatal(err)
	}
	nativeReq, err := wire.NewRequest(actualFormat, "team-embed", false, doc)
	if err != nil {
		tb.Fatal(err)
	}
	return PrepareResponse(nativeReq, caller, "team-embed", encoding)
}

func BenchmarkFloatVector(b *testing.B) {
	for _, dims := range []int{1536, 3072} {
		rawVec := json.RawMessage(buildFloatArrayJSON(dims))
		b.Run(fmt.Sprintf("dims=%d", dims), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				vals, err := floatVector(rawVec)
				if err != nil || len(vals) != dims {
					b.Fatalf("floatVector failed: len=%d err=%v", len(vals), err)
				}
			}
		})
	}
}

func BenchmarkEmbeddingsPipeline(b *testing.B) {
	cases := []struct {
		name         string
		nativeFormat wire.Format
		items, dims  int
		encoding     string
		body         func(items, dims int) []byte
	}{
		{"SameProtocol_OpenAI_Float_100x1536", wire.Embeddings, 100, 1536, "float", buildOpenAIEmbeddingsBody},
		{"SameProtocol_OpenAI_Float_250x3072", wire.Embeddings, 250, 3072, "float", buildOpenAIEmbeddingsBody},
		{"CrossProtocol_GeminiBatch_100x1536", wire.GeminiEmbeddings, 100, 1536, "float", buildGeminiBatchEmbeddingsBody},
		{"CrossProtocol_Vertex_100x1536", wire.VertexEmbeddings, 100, 1536, "float", buildVertexEmbeddingsBody},
		{"CrossProtocol_Vertex_250x3072", wire.VertexEmbeddings, 250, 3072, "float", buildVertexEmbeddingsBody},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			codec := makeEmbeddingsCodec(b, tc.nativeFormat, tc.items, tc.encoding)
			body := tc.body(tc.items, tc.dims)
			b.ReportAllocs()
			for b.Loop() {
				native, err := codec.Native(body)
				if err != nil {
					b.Fatal(err)
				}
				projected, err := codec.ProjectDecoded(body, native)
				if err != nil || len(projected.Body) == 0 {
					b.Fatalf("ProjectDecoded failed: len=%d err=%v", len(projected.Body), err)
				}
			}
		})
	}
}
