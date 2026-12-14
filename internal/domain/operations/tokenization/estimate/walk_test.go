package estimate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func mustWalkRequest(t testing.TB, family wire.Format, body string) *wire.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(body), oif.Limits{MaxBytes: 1 << 20, MaxNodes: 1 << 16, MaxDepth: 32})
	if err != nil {
		t.Fatalf("parse %s: %v", family, err)
	}
	req, err := wire.NewRequest(family, "route", false, doc)
	if err != nil {
		t.Fatalf("new request %s: %v", family, err)
	}
	return req
}

func TestWalkDialectsAndMediaCharges(t *testing.T) {
	t.Parallel()
	o200k := ForModel("gpt-5", nil)
	claude := ForModel("claude-sonnet-4", nil)

	tests := []struct {
		name           string
		family         wire.Format
		body           string
		counter        Counter
		wantMinInput   int64
		wantProvenance Provenance
	}{
		{
			name:           "openai-chat-text-only",
			family:         wire.Chat,
			body:           `{"model":"gpt-5","messages":[{"role":"system","content":"Be concise."},{"role":"user","name":"alice","content":"Hello world"}]}`,
			counter:        o200k,
			wantMinInput:   10,
			wantProvenance: ProvenanceTokenizer,
		},
		{
			name:           "openai-chat-media-and-tools",
			family:         wire.Chat,
			body:           `{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/a.png"}},{"type":"input_audio"},{"type":"text","text":"describe"}]}],"tools":[{"type":"function","function":{"name":"lookup","description":"find item","parameters":{"type":"object"}}}],"response_format":{"type":"json_schema","json_schema":{"schema":{"type":"object"}}}}`,
			counter:        o200k,
			wantMinInput:   ImageTokens + MediaTokens + 1,
			wantProvenance: ProvenanceCalibrated,
		},
		{
			name:           "openai-responses-string-and-instructions",
			family:         wire.Responses,
			body:           `{"model":"gpt-5","instructions":"Reply in JSON.","input":"Explain BPE.","text":{"format":{"type":"json_schema","schema":{"type":"object"}}}}`,
			counter:        o200k,
			wantMinInput:   10,
			wantProvenance: ProvenanceCalibrated,
		},
		{
			name:           "openai-responses-reasoning-and-tool-output",
			family:         wire.Responses,
			body:           `{"model":"gpt-5","input":[{"type":"reasoning","summary":[{"text":"step one"}]},{"type":"function_call","call_id":"c1","arguments":"{\"x\":1}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}`,
			counter:        o200k,
			wantMinInput:   10,
			wantProvenance: ProvenanceCalibrated,
		},
		{
			name:           "openai-embeddings-tokens-and-text",
			family:         wire.Embeddings,
			body:           `{"model":"text-embedding-3-small","input":[[10,20,30],"hello world"]}`,
			counter:        ForModel("text-embedding-3-small", nil),
			wantMinInput:   5,
			wantProvenance: ProvenanceTokenizer,
		},
		{
			name:           "anthropic-thinking-document-and-image",
			family:         wire.Anthropic,
			body:           `{"model":"claude-sonnet-4","system":[{"type":"text","text":"Guide"}],"messages":[{"role":"user","content":[{"type":"thinking","thinking":"plan"},{"type":"redacted_thinking"},{"type":"image","source":{}},{"type":"document","source":{"type":"text","data":"doc text"}},{"type":"document","source":{"type":"base64","data":"AAAA"}}]}],"output_config":{"format":{"schema":{"type":"object"}}}}`,
			counter:        claude,
			wantMinInput:   ImageTokens + MediaTokens + 1,
			wantProvenance: ProvenanceHeuristic,
		},
		{
			name:           "gemini-generate-content-and-count-wrapper",
			family:         wire.GeminiCount,
			body:           `{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"hi"},{"inlineData":{"data":"AAAA"}},{"functionResponse":{"response":{"text":"done"}}}]}],"systemInstruction":{"parts":[{"text":"sys"}]},"generationConfig":{"responseSchema":{"type":"object"}}}}`,
			counter:        ForModel("gemini-2.5-pro", nil),
			wantMinInput:   ImageTokens + 1,
			wantProvenance: ProvenanceHeuristic,
		},
		{
			name:           "bedrock-converse-tools-and-schema",
			family:         wire.Bedrock,
			body:           `{"messages":[{"role":"user","content":[{"text":"summarize"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"search"}}]},"outputConfig":{"textFormat":{"structure":{"jsonSchema":{"schema":"{\"type\":\"object\"}"}}}}}`,
			counter:        o200k,
			wantMinInput:   5,
			wantProvenance: ProvenanceCalibrated,
		},
		{
			name:           "mistral-fim-and-cohere-chat",
			family:         wire.MistralFIM,
			body:           `{"prompt":"func add(a, b int) int {","suffix":"}"}`,
			counter:        ForModel("codestral", nil),
			wantMinInput:   2,
			wantProvenance: ProvenanceHeuristic,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := mustWalkRequest(t, tc.family, tc.body)
			got := Walk(req).Estimate(tc.counter, nil)
			if got.Input < tc.wantMinInput {
				t.Fatalf("Input = %d, want >= %d (%+v)", got.Input, tc.wantMinInput, got)
			}
			if got.Provenance != tc.wantProvenance {
				t.Fatalf("Provenance = %q, want %q", got.Provenance, tc.wantProvenance)
			}
		})
	}
}

func TestWalkCountsNativeMediaByKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family wire.Format
		body   string
	}{
		{wire.Gemini, `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"eA=="}},{"inlineData":{"mimeType":"audio/wav","data":"eA=="}},{"fileData":{"mimeType":"application/pdf","fileUri":"https://example.test/doc.pdf"}}]}]}`},
		{wire.Bedrock, `{"messages":[{"role":"user","content":[{"text":"describe"},{"image":{"format":"png","source":{"bytes":"eA=="}}},{"audio":{"format":"wav","source":{"bytes":"eA=="}}},{"document":{"format":"pdf","name":"sample","source":{"bytes":"eA=="}}}]}]}`},
	} {
		t.Run(string(tc.family), func(t *testing.T) {
			prompt := WalkWithBreakdown(mustWalkRequest(t, tc.family, tc.body))
			got := prompt.Estimate(ForModel("fixture", nil), nil)
			if want := int64(ImageTokens + 2*MediaTokens); got.Breakdown.Media != want || got.Input < want {
				t.Fatalf("media = %d, input = %d, want %d media tokens", got.Breakdown.Media, got.Input, want)
			}
		})
	}
}

func TestWalkCountsNativeToolArgumentsAndResults(t *testing.T) {
	t.Parallel()
	const data = "a tool payload"
	for _, tc := range []struct {
		family wire.Format
		body   string
	}{
		{wire.Anthropic, `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{"query":"a tool payload"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"a tool payload"}]}]}`},
		{wire.Gemini, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"query":"a tool payload"}}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"a tool payload"}}}]}]}`},
		{wire.Bedrock, `{"messages":[{"role":"assistant","content":[{"toolUse":{"toolUseId":"c","name":"f","input":{"query":"a tool payload"}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"c","content":[{"text":"a tool payload"}]}}]}]}`},
		{wire.Bedrock, `{"messages":[{"role":"assistant","content":[{"toolUse":{"toolUseId":"c","name":"f","input":{"query":"a tool payload"}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"c","content":[{"json":{"answer":"a tool payload"}}]}}]}]}`},
	} {
		t.Run(string(tc.family), func(t *testing.T) {
			count := func(body string) int64 {
				prompt := WalkWithBreakdown(mustWalkRequest(t, tc.family, body))
				return prompt.Estimate(ForModel("fixture", nil), nil).Breakdown.ToolCallsResults
			}
			extra := strings.Repeat("more", 20)
			larger := strings.ReplaceAll(tc.body, data, data+extra)
			if delta := count(larger) - count(tc.body); delta != 2*HeuristicTokens(extra) {
				t.Fatalf("lengthening the tool argument and result added %d tokens", delta)
			}
		})
	}
}

func TestWalkCountsTextAcrossOperationFormats(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family wire.Format
		body   string
	}{
		{wire.Moderation, `{"input":["first","second"]}`},
		{wire.Moderation, `{"input":[{"type":"text","text":"first"},{"type":"text","text":"second"}]}`},
		{wire.Rerank, `{"query":"first","documents":["second"]}`},
		{wire.BedrockRerank, `{"queries":[{"textQuery":{"text":"first"}}],"sources":[{"inlineDocumentSource":{"textDocument":{"text":"second"}}}]}`},
		{wire.GeminiEmbeddings, `{"content":{"parts":[{"text":"first"},{"text":"second"}]}}`},
		{wire.GeminiEmbeddingsBatch, `{"requests":[{"content":{"parts":[{"text":"first"}]}},{"content":{"parts":[{"text":"second"}]}}]}`},
		{wire.VertexEmbeddings, `{"instances":[{"content":"first"},{"content":"second"}]}`},
		{wire.BedrockEmbeddings, `{"inputText":"first second"}`},
		{wire.BedrockCount, `{"input":{"converse":{"system":[{"text":"first"}],"messages":[{"role":"user","content":[{"text":"second"}]}]}}}`},
		{wire.Chat, `{"messages":[{"role":"assistant","reasoning_content":"first","content":"second"}]}`},
		{wire.Bedrock, `{"messages":[{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"first","signature":"opaque"}}},{"text":"second"}]}]}`},
	} {
		t.Run(string(tc.family), func(t *testing.T) {
			measure := func(body string) int64 {
				return Walk(mustWalkRequest(t, tc.family, body)).Estimate(ForModel("fixture", nil), nil).Input
			}
			for _, word := range []string{"first", "second"} {
				longer := strings.Replace(tc.body, word, word+strings.Repeat(" more", 20), 1)
				if measure(longer) <= measure(tc.body) {
					t.Errorf("lengthening %q did not increase the input estimate", word)
				}
			}
		})
	}
}

func TestWalkDefaultsAndOutputBounds(t *testing.T) {
	t.Parallel()
	geminiReq := mustWalkRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"temperature":0.2}}`)
	defaults := map[string]json.RawMessage{
		"systemInstruction": json.RawMessage(`{"parts":[{"text":"You are a helpful assistant."}]}`),
		"generationConfig":  json.RawMessage(`{"maxOutputTokens":256,"candidateCount":2,"responseSchema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}`),
	}
	counter := ForModel("gpt-5", nil)
	withoutDefaults := Walk(geminiReq).Estimate(counter, nil)
	withDefaults := Walk(geminiReq).Estimate(counter, defaults)
	if withDefaults.Input <= withoutDefaults.Input {
		t.Fatalf("expected defaults to increase input estimate: with=%d without=%d", withDefaults.Input, withoutDefaults.Input)
	}
	geminiOmitted := mustWalkRequest(t, wire.Gemini, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	fromDefaults := Walk(geminiOmitted).Estimate(counter, defaults)
	if fromDefaults.Output == nil || *fromDefaults.Output != 256 || fromDefaults.Candidates != 2 {
		t.Fatalf("unexpected Gemini output bounds from defaults: output=%v candidates=%d", fromDefaults.Output, fromDefaults.Candidates)
	}
	if withDefaults.Output == nil || *withDefaults.Output != *fromDefaults.Output || withDefaults.Candidates != fromDefaults.Candidates {
		t.Fatalf("setting temperature changed Gemini output bounds: output=%v candidates=%d", withDefaults.Output, withDefaults.Candidates)
	}

	chatReq := mustWalkRequest(t, wire.Chat, `{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128}`)
	out, candidates := OutputBounds(chatReq, map[string]json.RawMessage{
		"max_tokens": json.RawMessage(`512`),
		"n":          json.RawMessage(`3`),
	})
	if out == nil || *out != 128 || candidates != 3 {
		t.Fatalf("chat bounds = (%v, %d), want (128, 3)", out, candidates)
	}

	integralDecimal := mustWalkRequest(t, wire.Chat, `{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"max_tokens":8192.0,"n":2.0}`)
	decOut, decCandidates := OutputBounds(integralDecimal, nil)
	if decOut == nil || *decOut != 8192 || decCandidates != 2 {
		t.Fatalf("integral decimal bounds = (%v, %d), want (8192, 2)", decOut, decCandidates)
	}
}

func TestWalkRetainCapAndFollowSharing(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("token counting text ", 4000)
	body, _ := json.Marshal(map[string]any{
		"model":    "gpt-5",
		"messages": []map[string]string{{"role": "user", "content": large}},
	})
	prompt := Walk(mustWalkRequest(t, wire.Chat, string(body)))
	if prompt.in.kept > retainBytes {
		t.Fatalf("kept %d bytes, exceeds retainBytes %d", prompt.in.kept, retainBytes)
	}
	est := prompt.Estimate(ForModel("gpt-5", nil), nil)
	if est.Provenance != ProvenanceCalibrated {
		t.Fatalf("long prompt provenance = %q, want %q", est.Provenance, ProvenanceCalibrated)
	}

	a := Walk(mustWalkRequest(t, wire.Chat, `{"model":"gpt-5","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`))
	b := Walk(mustWalkRequest(t, wire.Responses, `{"model":"gpt-5","instructions":"sys","input":"hi"}`))
	counts := 0
	a.Observe(func(Family) { counts++ })
	b.Follow(a)
	c := ForModel("gpt-5", nil)
	first := a.Input(c)
	second := b.Input(c)
	if first != second || counts != 1 {
		t.Fatalf("Follow did not reuse tally: first=%+v second=%+v counts=%d", first, second, counts)
	}
}
