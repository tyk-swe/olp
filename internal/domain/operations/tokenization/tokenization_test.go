package tokenization

import (
	"errors"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func tokenRequest(t *testing.T, dialectID, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity,
		Dialect:   oif.Identity{ID: dialectID, Revision: operations.Revision},
	}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func tokenResult(t *testing.T, dialectID, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	res, err := oif.NewResult(oif.Descriptor{
		Operation: identity,
		Dialect:   oif.Identity{ID: dialectID, Revision: operations.Revision},
	}, doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tokenDialect(t *testing.T, id string) operations.Dialect {
	t.Helper()
	for _, d := range Definitions() {
		if d.Identity.ID == id {
			return d
		}
	}
	t.Fatalf("missing dialect %s", id)
	return operations.Dialect{}
}

func TestTEITokenizeEnforcesBatchScopeTokenIDsAndOffsets(t *testing.T) {
	t.Parallel()
	d := tokenDialect(t, "tei-tokenize")
	batchReq := tokenRequest(t, "tei-tokenize", `{"inputs":["hi","bye"],"add_special_tokens":true,"prompt_name":null}`)
	validRes := tokenResult(t, "tei-tokenize", `[[{"id":1,"text":"<s>","special":true,"start":null,"stop":null},{"id":42,"text":"hi","special":false,"start":0,"stop":2}],[{"id":99,"text":"bye","special":false,"start":0,"stop":3}]]`)
	if _, err := d.Result(batchReq, validRes); err != nil {
		t.Fatalf("tei-tokenize rejected valid batch result: %v", err)
	}

	invalidResults := map[string]string{
		"wrong batch length":        `[[{"id":1,"text":"hi","special":false,"start":0,"stop":2}]]`,
		"32-bit token id overflow":  `[[{"id":18446744073709551615,"text":"hi","special":false,"start":0,"stop":2}],[]]`,
		"stop before start":         `[[{"id":1,"text":"hi","special":false,"start":5,"stop":2}],[]]`,
		"half-null offset pair":     `[[{"id":1,"text":"hi","special":false,"start":0,"stop":null}],[]]`,
		"negative token id":         `[[{"id":-1,"text":"hi","special":false,"start":0,"stop":2}],[]]`,
		"missing special bool flag": `[[{"id":1,"text":"hi","start":0,"stop":2}],[]]`,
	}
	for name, body := range invalidResults {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := d.Result(batchReq, tokenResult(t, "tei-tokenize", body)); err == nil {
				t.Fatalf("tei-tokenize accepted invalid result: %s", name)
			}
		})
	}
}

func assertResourceAffinity(t *testing.T, err error, wantField string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected resource_affinity error at %q, got nil", wantField)
	}
	incompat, ok := errors.AsType[*oif.Incompatibility](err)
	if !ok {
		t.Fatalf("expected *oif.Incompatibility, got %T: %v", err, err)
	}
	if incompat.Code != "resource_affinity" {
		t.Fatalf("expected error code resource_affinity, got %q (%v)", incompat.Code, incompat)
	}
	if incompat.Field != wantField {
		t.Fatalf("expected error field %q, got %q (%v)", wantField, incompat.Field, incompat)
	}
}

func TestOpenAIInputTokensAllowsInlineFileDataAndRejectsFileID(t *testing.T) {
	t.Parallel()
	d := tokenDialect(t, "openai-input-tokens")

	t.Run("accepts inline base64 file_data in message content and collects policy text", func(t *testing.T) {
		t.Parallel()
		req := tokenRequest(t, "openai-input-tokens", `{
			"model": "gpt-5",
			"input": [
				{
					"role": "user",
					"content": [
						{
							"type": "input_file",
							"filename": "report.pdf",
							"file_data": "data:application/pdf;base64,JVBERi0xLjQK"
						}
					]
				}
			]
		}`)
		if _, err := d.Request(req); err != nil {
			t.Fatalf("openai-input-tokens rejected inline file_data: %v", err)
		}
		texts, err := d.InputText(req)
		if err != nil {
			t.Fatalf("openai-input-tokens InputText rejected inline file_data: %v", err)
		}
		if !slices.Contains(texts, operations.Text{Pointer: "/input/0/content/0/file_data", Value: "data:application/pdf;base64,JVBERi0xLjQK"}) {
			t.Fatalf("expected InputText to collect inline file_data, got %v", texts)
		}
		if !slices.Contains(texts, operations.Text{Pointer: "/input/0/content/0/filename", Value: "report.pdf"}) {
			t.Fatalf("expected InputText to collect filename, got %v", texts)
		}
	})

	t.Run("accepts inline base64 file_data with null file_id", func(t *testing.T) {
		t.Parallel()
		req := tokenRequest(t, "openai-input-tokens", `{
			"model": "gpt-5",
			"input": [
				{
					"type": "input_file",
					"file_id": null,
					"file_data": "data:application/pdf;base64,JVBERi0xLjQK"
				}
			]
		}`)
		if _, err := d.Request(req); err != nil {
			t.Fatalf("openai-input-tokens rejected inline file_data with null file_id: %v", err)
		}
	})

	rejectCases := []struct {
		name      string
		body      string
		wantField string
	}{
		{
			name: "input_file with file_id",
			body: `{
				"model": "gpt-5",
				"input": [
					{
						"role": "user",
						"content": [
							{"type": "input_file", "file_id": "file-123"}
						]
					}
				]
			}`,
			wantField: "/input/0/content/0/file_id",
		},
		{
			name: "input_file with both file_data and file_id",
			body: `{
				"model": "gpt-5",
				"input": [
					{
						"role": "user",
						"content": [
							{
								"type": "input_file",
								"file_data": "data:application/pdf;base64,JVBERi0xLjQK",
								"file_id": "file-123"
							}
						]
					}
				]
			}`,
			wantField: "/input/0/content/0/file_id",
		},
		{
			name: "input_image with file_id",
			body: `{
				"model": "gpt-5",
				"input": [
					{
						"role": "user",
						"content": [
							{"type": "input_image", "file_id": "file-img-1"}
						]
					}
				]
			}`,
			wantField: "/input/0/content/0/file_id",
		},
		{
			name:      "item_reference",
			body:      `{"model": "gpt-5", "input": [{"type": "item_reference", "id": "item_123"}]}`,
			wantField: "/input/0",
		},
		{
			name:      "previous_response_id",
			body:      `{"model": "gpt-5", "input": "hello", "previous_response_id": "resp_123"}`,
			wantField: "/previous_response_id",
		},
		{
			name:      "conversation",
			body:      `{"model": "gpt-5", "input": "hello", "conversation": "conv_123"}`,
			wantField: "/conversation",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := tokenRequest(t, "openai-input-tokens", tc.body)
			_, err := d.Request(req)
			assertResourceAffinity(t, err, tc.wantField)
		})
	}
}

func TestGeminiAndAnthropicCountTokensRejectProviderFileReferences(t *testing.T) {
	t.Parallel()

	gemini := tokenDialect(t, "gemini-count-tokens")
	geminiRejectCases := []struct {
		name      string
		body      string
		wantField string
	}{
		{
			name: "contents part with camelCase fileData object",
			body: `{
				"contents": [
					{
						"role": "user",
						"parts": [
							{"fileData": {"mimeType": "application/pdf", "fileUri": "https://generativelanguage.googleapis.com/v1beta/files/abc"}}
						]
					}
				]
			}`,
			wantField: "/contents/0/parts/0/fileData",
		},
		{
			name: "contents part with snake_case file_data object",
			body: `{
				"contents": [
					{
						"role": "user",
						"parts": [
							{"file_data": {"mime_type": "application/pdf", "file_uri": "gs://bucket/report.pdf"}}
						]
					}
				]
			}`,
			wantField: "/contents/0/parts/0/file_data",
		},
		{
			name: "generateContentRequest systemInstruction with fileData",
			body: `{
				"generateContentRequest": {
					"systemInstruction": {
						"parts": [
							{"fileData": {"fileUri": "https://generativelanguage.googleapis.com/v1beta/files/sys"}}
						]
					},
					"contents": [{"role": "user", "parts": [{"text": "hello"}]}]
				}
			}`,
			wantField: "/generateContentRequest/systemInstruction/parts/0/fileData",
		},
		{
			name: "generateContentRequest cachedContent",
			body: `{
				"generateContentRequest": {
					"cachedContent": "cachedContents/123",
					"contents": [{"role": "user", "parts": [{"text": "hello"}]}]
				}
			}`,
			wantField: "/generateContentRequest/cachedContent",
		},
	}

	for _, tc := range geminiRejectCases {
		t.Run("gemini "+tc.name, func(t *testing.T) {
			t.Parallel()
			req := tokenRequest(t, "gemini-count-tokens", tc.body)
			_, err := gemini.Request(req)
			assertResourceAffinity(t, err, tc.wantField)
		})
	}

	anthropic := tokenDialect(t, "anthropic-count-tokens")
	t.Run("anthropic source type file", func(t *testing.T) {
		t.Parallel()
		req := tokenRequest(t, "anthropic-count-tokens", `{
			"model": "claude-sonnet-4-5",
			"messages": [
				{
					"role": "user",
					"content": [
						{"type": "document", "source": {"type": "file", "file_id": "file_123"}}
					]
				}
			]
		}`)
		_, err := anthropic.Request(req)
		assertResourceAffinity(t, err, "/messages/0/content/0/source")
	})
}

func TestAnthropicCountTokensRejectsSystemRoleInMessages(t *testing.T) {
	t.Parallel()
	anthropic := tokenDialect(t, "anthropic-count-tokens")

	t.Run("accepts top-level system with user and assistant string content", func(t *testing.T) {
		t.Parallel()
		req := tokenRequest(t, "anthropic-count-tokens", `{
			"model": "claude-sonnet-4-5",
			"system": "Be concise.",
			"messages": [
				{"role": "user", "content": "hello"},
				{"role": "assistant", "content": "hi"},
				{"role": "user", "content": [{"type": "text", "text": "continue"}]}
			]
		}`)
		if _, err := anthropic.Request(req); err != nil {
			t.Fatalf("anthropic-count-tokens rejected valid request: %v", err)
		}
	})

	t.Run("rejects system role inside messages", func(t *testing.T) {
		t.Parallel()
		req := tokenRequest(t, "anthropic-count-tokens", `{
			"model": "claude-sonnet-4-5",
			"messages": [
				{"role": "system", "content": "Be concise."},
				{"role": "user", "content": "hello"}
			]
		}`)
		_, err := anthropic.Request(req)
		if err == nil {
			t.Fatal("expected anthropic-count-tokens to reject role: system inside messages")
		}
		incompat, ok := errors.AsType[*oif.Incompatibility](err)
		if !ok {
			t.Fatalf("expected *oif.Incompatibility, got %T: %v", err, err)
		}
		if incompat.Code != "unsupported_parameter" || incompat.Field != "messages" {
			t.Fatalf("got code=%q field=%q, want unsupported_parameter on messages (%v)", incompat.Code, incompat.Field, incompat)
		}
	})
}
