package protocols

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/capture"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/tests/fixtures"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestRecordedClientRequestsAgainstCompatibleChat(t *testing.T) {
	for _, tc := range []struct {
		file   string
		source wire.Format
		calls  int
		reply  string
	}{
		{"claude-initial", wire.Anthropic, 2, ""},
		{"claude-results", wire.Anthropic, 0, vendor.Answer},
		{"gemini-text", wire.GeminiStream, 0, vendor.Answer},
		{"gemini-initial", wire.GeminiStream, 1, ""},
		{"gemini-result", wire.GeminiStream, 0, vendor.Answer},
	} {
		t.Run(tc.file, func(t *testing.T) {
			body, err := fixtures.Files.ReadFile("clients/" + tc.file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			request, err := Parse(tc.source, body, "compatible-fixture")
			if err != nil {
				t.Fatal(err)
			}
			target, _, err := EncodeTarget(request, wire.Chat, "openai_compatible", "custom-endpoint", vendor.Model, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.file == "claude-results" {
				checkRecordedReadResults(t, body, target)
			}
			if tc.file == "gemini-result" {
				if bytes.Contains(target, []byte("thoughtSignature")) || bytes.Count(target, []byte("call_fixture_read_0")) != 2 || !bytes.Contains(target, []byte("the sample is indigo")) {
					t.Fatalf("Gemini result target did not keep the paired call and result without signature: %s", target)
				}
			}
			call := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(target))
			call.Header.Set("Authorization", "Bearer "+vendor.Secret)
			reply := httptest.NewRecorder()
			vendor.Handler().ServeHTTP(reply, call)
			if reply.Code != 200 {
				t.Fatalf("vendor refused translated request: %s", reply.Body)
			}
			stream := capture.NewStream(wire.Chat, 8192, true, true)
			if err := stream.Push(reply.Body.Bytes()); err != nil {
				t.Fatal(err)
			}
			output, calls, err := stream.Finish()
			if err != nil || output != tc.reply || len(calls) != tc.calls {
				t.Fatalf("reply %q, calls %v, error %v", output, calls, err)
			}
		})
	}
}

func checkRecordedReadResults(t *testing.T, source, target []byte) {
	t.Helper()
	var recorded struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(source, &recorded); err != nil {
		t.Fatal(err)
	}
	var results []struct {
		ID      string `json:"tool_use_id"`
		Content string
	}
	if err := json.Unmarshal(recorded.Messages[len(recorded.Messages)-1].Content, &results); err != nil {
		t.Fatal(err)
	}
	var chat struct {
		Messages []struct {
			Role    string
			ID      string `json:"tool_call_id"`
			Content json.RawMessage
			Calls   []struct{ ID string } `json:"tool_calls"`
		}
	}
	if err := json.Unmarshal(target, &chat); err != nil {
		t.Fatal(err)
	}
	var callIDs []string
	actual := map[string]string{}
	for _, m := range chat.Messages {
		for _, call := range m.Calls {
			callIDs = append(callIDs, call.ID)
		}
		if m.Role == "tool" {
			if _, duplicate := actual[m.ID]; duplicate {
				t.Fatalf("duplicate tool result for %q", m.ID)
			}
			actual[m.ID] = str(m.Content)
		}
	}
	if len(results) != 2 || len(callIDs) != len(results) || len(actual) != len(results) {
		t.Fatalf("recorded %d results, translated calls %v, results %v", len(results), callIDs, actual)
	}
	for _, result := range results {
		if !slices.Contains(callIDs, result.ID) || actual[result.ID] != result.Content {
			t.Errorf("result for %q = %q, want %q linked to a call", result.ID, actual[result.ID], result.Content)
		}
	}
}

func TestToolStrictnessAcrossDialects(t *testing.T) {
	t.Parallel()
	const messages = `"messages":[{"role":"user","content":"hello"}]`
	const chatTool = `{"type":"function","function":{"name":"clock","parameters":{"type":"object"}%s}}`
	for _, tc := range []struct {
		source, target     wire.Format
		fields, tool, path string
	}{
		{wire.Chat, wire.Responses, messages, chatTool, "/tools/0/strict"},
		{wire.Responses, wire.Anthropic, `"input":"hello","max_output_tokens":32`, `{"type":"function","name":"clock","parameters":{"type":"object"}%s}`, "/tools/0/strict"},
		{wire.Anthropic, wire.Chat, messages + `,"max_tokens":32`, `{"type":"custom","name":"clock","input_schema":{"type":"object"}%s}`, "/tools/0/function/strict"},
		{wire.Chat, wire.Bedrock, messages, chatTool, "/toolConfig/tools/0/toolSpec/strict"},
	} {
		for _, strict := range []struct{ field, want string }{
			{`,"strict":true`, "true"}, {`,"strict":false`, "false"}, {},
		} {
			t.Run(string(tc.source)+"-"+string(tc.target)+"/"+strict.want, func(t *testing.T) {
				body := `{"model":"route",` + tc.fields + `,"tools":[` + fmt.Sprintf(tc.tool, strict.field) + `]}`
				request, err := Parse(tc.source, []byte(body), "")
				if err != nil {
					t.Fatal(err)
				}
				target, _, err := EncodeTarget(request, tc.target, tc.target.Surface(), tc.target.Surface(), "served", nil)
				if err != nil {
					t.Fatal(err)
				}
				doc, err := oif.ParseJSON(target, oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				if got, ok := doc.Lookup(tc.path); ok != (strict.want != "") || got.Raw() != strict.want {
					t.Fatalf("want strict %q at %s in %s", strict.want, tc.path, target)
				}
			})
		}
	}
}

func TestResponsesReplyEchoedAsInputTranslates(t *testing.T) {
	translate := func(annotations string) error {
		body := `{"model":"route","input":[{"role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"ok\":true}","parsed":{"ok":true},"logprobs":[],"annotations":` + annotations + `}]},{"type":"function_call","call_id":"call_a","name":"read","arguments":"{}","parsed_arguments":{}},{"type":"function_call_output","call_id":"call_a","output":"ok"},{"role":"user","content":"again"}]}`
		request, err := Parse(wire.Responses, []byte(body), "")
		if err != nil {
			return err
		}
		_, _, err = EncodeTarget(request, wire.Anthropic, "anthropic", "anthropic", "native-model", Object{"max_tokens": json.RawMessage("64")})
		return err
	}
	if err := translate(`[]`); err != nil {
		t.Fatalf("empty annotations: %v", err)
	}
	if err := translate(`[{"type":"url_citation","url":"https://example.com"}]`); err != nil {
		t.Fatalf("citation annotation should drop cleanly: %v", err)
	}
}

func requireMediaRefusal(t *testing.T, err error, path, kind string) {
	t.Helper()
	var refusal *wire.RequestError
	if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != path || !strings.Contains(refusal.Message, kind) {
		t.Fatalf("want refusal for %s at %s, got %#v", kind, path, err)
	}
}

type mediaDialect struct {
	format        wire.Format
	message, path string
}

var translatedMediaDialects = []mediaDialect{
	{wire.Chat, `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},%s]}]}`, "/messages/0/content/1"},
	{wire.Responses, `{"model":"route","max_output_tokens":16,"input":[{"role":"user","content":[{"type":"input_text","text":"describe"},%s]}]}`, "/input/0/content/1"},
	{wire.Anthropic, `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},%s]}]}`, "/messages/0/content/1"},
	{wire.Gemini, `{"generationConfig":{"maxOutputTokens":16},"contents":[{"role":"user","parts":[{"text":"describe"},%s]}]}`, "/contents/0/parts/1"},
	{wire.Bedrock, "", "/messages/0/content/1"},
}

func TestTranslateUserMedia(t *testing.T) {
	const pdfURL = "data:application/pdf;base64,eA=="
	const remote = "https://example.test/attach/report.pdf"
	const fileName = "quarterly report.pdf"
	type mediaCase struct {
		kind, form string
		parts      map[wire.Format]string
	}
	cases := []mediaCase{
		{"text", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"text","text":"content"}`,
			wire.Responses: `{"type":"input_text","text":"content"}`,
			wire.Anthropic: `{"type":"text","text":"content"}`,
			wire.Gemini:    `{"text":"content"}`,
			wire.Bedrock:   `{"text":"content"}`,
		}},
		{"image", "url", map[wire.Format]string{
			wire.Chat:      `{"type":"image_url","image_url":{"url":"https://example.test/pic.png"}}`,
			wire.Responses: `{"type":"input_image","image_url":"https://example.test/pic.png"}`,
			wire.Anthropic: `{"type":"image","source":{"type":"url","url":"https://example.test/pic.png"}}`,
			wire.Gemini:    `{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/pic.png"}}`,
			wire.Bedrock:   "",
		}},
		{"image", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"image_url","image_url":{"url":"data:image/png;base64,eA=="}}`,
			wire.Responses: `{"type":"input_image","image_url":"data:image/png;base64,eA=="}`,
			wire.Anthropic: `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}`,
			wire.Gemini:    `{"inlineData":{"mimeType":"image/png","data":"eA=="}}`,
			wire.Bedrock:   `{"image":{"format":"png","source":{"bytes":"eA=="}}}`,
		}},
		{"document", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"file","file":{"filename":"` + fileName + `","file_data":"` + pdfURL + `"}}`,
			wire.Responses: `{"type":"input_file","filename":"` + fileName + `","file_data":"` + pdfURL + `"}`,
			wire.Anthropic: `{"type":"document","title":"` + fileName + `","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}`,
			wire.Gemini:    `{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}`,
			wire.Bedrock:   `{"document":{"format":"pdf","name":"document-1-2","source":{"bytes":"eA=="}}}`,
		}},
		{"document", "url", map[wire.Format]string{
			wire.Chat:      "",
			wire.Responses: `{"type":"input_file","filename":"` + fileName + `","file_url":"` + remote + `"}`,
			wire.Anthropic: `{"type":"document","title":"` + fileName + `","source":{"type":"url","url":"` + remote + `"}}`,
			wire.Gemini:    `{"fileData":{"mimeType":"application/pdf","fileUri":"` + remote + `"}}`,
			wire.Bedrock:   "",
		}},
		{"audio", "inline", map[wire.Format]string{
			wire.Chat:      `{"type":"input_audio","input_audio":{"format":"wav","data":"eA=="}}`,
			wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"audio/wav","data":"eA=="}}`,
			wire.Bedrock: `{"audio":{"format":"wav","source":{"bytes":"eA=="}}}`,
		}},
		{"audio", "mp3", map[wire.Format]string{
			wire.Chat:      `{"type":"input_audio","input_audio":{"format":"mp3","data":"eA=="}}`,
			wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"audio/mp3","data":"eA=="}}`,
			wire.Bedrock: `{"audio":{"format":"mp3","source":{"bytes":"eA=="}}}`,
		}},
		{"video", "inline", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "",
			wire.Gemini:  `{"inlineData":{"mimeType":"video/mp4","data":"eA=="}}`,
			wire.Bedrock: `{"video":{"format":"mp4","source":{"bytes":"eA=="}}}`,
		}},
		{"audio", "url", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "", wire.Bedrock: "",
			wire.Gemini: `{"fileData":{"mimeType":"audio/wav","fileUri":"https://example.test/sound.wav"}}`,
		}},
		{"video", "url", map[wire.Format]string{
			wire.Chat: "", wire.Responses: "", wire.Anthropic: "", wire.Bedrock: "",
			wire.Gemini: `{"fileData":{"mimeType":"video/mp4","fileUri":"https://example.test/clip.mp4"}}`,
		}},
	}
	geminiSourceDocumentParts := map[string]map[wire.Format]string{
		"inline": {
			wire.Chat:      `{"type":"file","file":{"filename":"document-1-2.pdf","file_data":"` + pdfURL + `"}}`,
			wire.Responses: `{"type":"input_file","filename":"document-1-2.pdf","file_data":"` + pdfURL + `"}`,
			wire.Anthropic: `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}`,
		},
		"url": {
			wire.Responses: `{"type":"input_file","file_url":"` + remote + `"}`,
			wire.Anthropic: `{"type":"document","source":{"type":"url","url":"` + remote + `"}}`,
		},
	}
	for _, modality := range RequestModalities() {
		if !slices.ContainsFunc(cases, func(tc mediaCase) bool { return tc.kind == modality || (tc.kind == "document" && modality == "file") }) {
			t.Fatalf("missing translation expectations for %s", modality)
		}
	}
	for _, row := range cases {
		for _, source := range translatedMediaDialects {
			sourcePart := row.parts[source.format]
			if source.message == "" || sourcePart == "" {
				continue
			}
			for _, target := range translatedMediaDialects {
				if source.format == target.format {
					continue
				}
				t.Run(row.kind+"/"+row.form+"/"+string(source.format)+"_to_"+string(target.format), func(t *testing.T) {
					sourceRequest, err := Parse(source.format, []byte(fmt.Sprintf(source.message, sourcePart)), "route")
					if err != nil {
						t.Fatal(err)
					}
					if row.kind == "document" && row.form == "url" && source.format == wire.Responses {
						_, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, true)
						requireMediaRefusal(t, err, source.path, "MIME")
						return
					}
					if row.kind != "image" && row.form == "url" {
						_, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, false)
						requireMediaRefusal(t, err, source.path, row.kind)
					}
					prepared, _, err := PrepareTarget(sourceRequest, target.format, "", "", "model", nil, row.kind != "image")
					wantPart, mapped := row.parts[target.format]
					if !mapped {
						t.Fatalf("missing expectation for %s", target.format)
					}
					if source.format == wire.Gemini && row.kind == "document" {
						if override, ok := geminiSourceDocumentParts[row.form][target.format]; ok {
							wantPart = override
						}
					}
					if wantPart == "" || (row.kind == "image" && row.form == "url" && target.format == wire.Gemini) {
						requireMediaRefusal(t, err, source.path, row.kind)
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					got, ok := prepared.Document().Lookup(target.path)
					if !ok {
						t.Fatalf("missing part at %s in %s", target.path, prepared.Document().Raw())
					}
					requireMediaPart(t, got.Bytes(), wantPart)
				})
			}
		}
	}
}

func TestGeminiMediaEncodingOmitsDisplayName(t *testing.T) {
	// Gemini Developer API generateContent Blob only defines mimeType/data and
	// FileData only defines mimeType/fileUri (no displayName):
	// https://ai.google.dev/api/generate-content, verified 2027-01-01.
	t.Parallel()
	const pdfURL = "data:application/pdf;base64,eA=="
	const remote = "https://example.test/attach/report.pdf"
	const fileName = "quarterly report.pdf"

	t.Run("omits displayName when translating titled documents to gemini", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			source      wire.Format
			body        string
			allowRemote bool
			want        string
		}{
			{
				name:   "chat inline file",
				source: wire.Chat,
				body:   `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"file","file":{"filename":"` + fileName + `","file_data":"` + pdfURL + `"}}]}]}`,
				want:   `{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}`,
			},
			{
				name:   "responses inline file",
				source: wire.Responses,
				body:   `{"model":"route","max_output_tokens":16,"input":[{"role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_file","filename":"` + fileName + `","file_data":"` + pdfURL + `"}]}]}`,
				want:   `{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}`,
			},
			{
				name:   "anthropic inline document",
				source: wire.Anthropic,
				body:   `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"document","title":"` + fileName + `","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}]}`,
				want:   `{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}`,
			},
			{
				name:        "anthropic url document",
				source:      wire.Anthropic,
				body:        `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"document","title":"` + fileName + `","source":{"type":"url","url":"` + remote + `"}}]}]}`,
				allowRemote: true,
				want:        `{"fileData":{"mimeType":"application/pdf","fileUri":"` + remote + `"}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req, err := Parse(tc.source, []byte(tc.body), "route")
				if err != nil {
					t.Fatal(err)
				}
				prepared, _, err := PrepareTarget(req, wire.Gemini, "", "", "model", nil, tc.allowRemote)
				if err != nil {
					t.Fatal(err)
				}
				got, ok := prepared.Document().Lookup("/contents/0/parts/1")
				if !ok {
					t.Fatalf("missing part in %s", prepared.Document().Raw())
				}
				if bytes.Contains(got.Bytes(), []byte("displayName")) {
					t.Fatalf("gemini media part must not include displayName: %s", got.Raw())
				}
				requireMediaPart(t, got.Bytes(), tc.want)
			})
		}
	})

	t.Run("preserves incoming gemini displayName when translating to other dialects", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			sourcePart  string
			target      wire.Format
			targetPath  string
			allowRemote bool
			want        string
		}{
			{
				name:       "inline to chat",
				sourcePart: `{"inlineData":{"displayName":"` + fileName + `","mimeType":"application/pdf","data":"eA=="}}`,
				target:     wire.Chat,
				targetPath: "/messages/0/content/1",
				want:       `{"type":"file","file":{"filename":"` + fileName + `","file_data":"` + pdfURL + `"}}`,
			},
			{
				name:       "inline to anthropic",
				sourcePart: `{"inlineData":{"displayName":"` + fileName + `","mimeType":"application/pdf","data":"eA=="}}`,
				target:     wire.Anthropic,
				targetPath: "/messages/0/content/1",
				want:       `{"type":"document","title":"` + fileName + `","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}`,
			},
			{
				name:        "fileData to responses",
				sourcePart:  `{"fileData":{"displayName":"` + fileName + `","mimeType":"application/pdf","fileUri":"` + remote + `"}}`,
				target:      wire.Responses,
				targetPath:  "/input/0/content/1",
				allowRemote: true,
				want:        `{"type":"input_file","filename":"` + fileName + `","file_url":"` + remote + `"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := `{"generationConfig":{"maxOutputTokens":16},"contents":[{"role":"user","parts":[{"text":"describe"},` + tc.sourcePart + `]}]}`
				req, err := Parse(wire.Gemini, []byte(body), "route")
				if err != nil {
					t.Fatal(err)
				}
				prepared, _, err := PrepareTarget(req, tc.target, "", "", "model", nil, tc.allowRemote)
				if err != nil {
					t.Fatal(err)
				}
				got, ok := prepared.Document().Lookup(tc.targetPath)
				if !ok {
					t.Fatalf("missing part at %s in %s", tc.targetPath, prepared.Document().Raw())
				}
				requireMediaPart(t, got.Bytes(), tc.want)
			})
		}
	})
}

func TestMediaEncoderAllowlists(t *testing.T) {
	t.Parallel()
	const geminiPath = "/contents/0/parts/1"
	geminiRequest := func(t *testing.T, mimeType string) *wire.Request {
		t.Helper()
		body := fmt.Sprintf(`{"generationConfig":{"maxOutputTokens":16},"contents":[{"role":"user","parts":[{"text":"describe"},{"inlineData":{"mimeType":%q,"data":"eA=="}}]}]}`, mimeType)
		req, err := Parse(wire.Gemini, []byte(body), "route")
		if err != nil {
			t.Fatal(err)
		}
		return req
	}

	t.Run("refuses unsupported formats", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			target wire.Format
			mime   string
			kind   string
		}{
			{"anthropic csv document", wire.Anthropic, "text/csv", "document"},
			{"anthropic html document", wire.Anthropic, "text/html", "document"},
			{"anthropic docx document", wire.Anthropic, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "document"},
			{"anthropic bmp image", wire.Anthropic, "image/bmp", "image"},
			{"anthropic svg image", wire.Anthropic, "image/svg+xml", "image"},
			{"bedrock bmp image", wire.Bedrock, "image/bmp", "image"},
			{"bedrock svg image", wire.Bedrock, "image/svg+xml", "image"},
			{"bedrock json document", wire.Bedrock, "application/json", "document"},
			{"bedrock xml document", wire.Bedrock, "application/xml", "document"},
			{"bedrock rtf document", wire.Bedrock, "application/rtf", "document"},
			{"chat ogg audio", wire.Chat, "audio/ogg", "audio"},
			{"chat flac audio", wire.Chat, "audio/flac", "audio"},
			{"bedrock aiff audio", wire.Bedrock, "audio/aiff", "audio"},
			{"bedrock avi video", wire.Bedrock, "video/x-msvideo", "video"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := geminiRequest(t, tc.mime)
				_, _, err := PrepareTarget(req, tc.target, "", "", "model", nil, false)
				requireMediaRefusal(t, err, geminiPath, tc.kind)
			})
		}
	})

	t.Run("accepts documented anthropic document and image formats", func(t *testing.T) {
		for _, tc := range []struct {
			mime, want string
		}{
			{"application/pdf", `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}`},
			{"text/plain", `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"x"}}`},
			{"image/jpeg", `{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"eA=="}}`},
			{"image/png", `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}`},
			{"image/gif", `{"type":"image","source":{"type":"base64","media_type":"image/gif","data":"eA=="}}`},
			{"image/webp", `{"type":"image","source":{"type":"base64","media_type":"image/webp","data":"eA=="}}`},
		} {
			t.Run(tc.mime, func(t *testing.T) {
				req := geminiRequest(t, tc.mime)
				prepared, _, err := PrepareTarget(req, wire.Anthropic, "", "", "model", nil, false)
				if err != nil {
					t.Fatalf("unexpected refusal for %s: %v", tc.mime, err)
				}
				got, ok := prepared.Document().Lookup("/messages/0/content/1")
				if !ok {
					t.Fatalf("missing part in %s", prepared.Document().Raw())
				}
				requireMediaPart(t, got.Bytes(), tc.want)
			})
		}
	})

	t.Run("refuses empty MIME and preserves remote URLs for anthropic", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			part Part
		}{
			{"empty image mime", Part{Kind: PartImage, Data: "eA==", Path: "/messages/0/content/1"}},
			{"empty document mime", Part{Kind: PartDocument, Data: "eA==", Path: "/messages/0/content/1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var err error
				if tc.part.Kind == PartImage {
					_, err = encodeImagePart(tc.part, wire.Anthropic)
				} else {
					_, err = encodeAnthropicDocument(tc.part)
				}
				requireMediaRefusal(t, err, tc.part.Path, string(tc.part.Kind))
			})
		}

		for _, tc := range []struct {
			name string
			part Part
			want string
		}{
			{
				"remote image url",
				Part{Kind: PartImage, URL: "https://example.test/pic.bmp", Path: "/messages/0/content/1"},
				`{"type":"image","source":{"type":"url","url":"https://example.test/pic.bmp"}}`,
			},
			{
				"remote document url",
				Part{Kind: PartDocument, URL: "https://example.test/report.pdf", MIME: "application/pdf", Filename: "report.pdf", Path: "/messages/0/content/1"},
				`{"type":"document","title":"report.pdf","source":{"type":"url","url":"https://example.test/report.pdf"}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				encoded, err := encodePart(tc.part, "user", wire.Anthropic, 0, 1)
				if err != nil {
					t.Fatalf("unexpected refusal for %s: %v", tc.name, err)
				}
				raw, err := json.Marshal(encoded)
				if err != nil {
					t.Fatal(err)
				}
				requireMediaPart(t, raw, tc.want)
			})
		}
	})

	t.Run("accepts documented bedrock image formats", func(t *testing.T) {
		for _, tc := range []struct {
			mime, format string
		}{
			{"image/png", "png"},
			{"image/jpeg", "jpeg"},
			{"image/gif", "gif"},
			{"image/webp", "webp"},
			{"image/jpg", "jpeg"},
			{"IMAGE/JPG", "jpeg"},
			{"image/jpeg; charset=binary", "jpeg"},
		} {
			t.Run(tc.mime, func(t *testing.T) {
				req := geminiRequest(t, tc.mime)
				prepared, _, err := PrepareTarget(req, wire.Bedrock, "", "", "model", nil, false)
				if err != nil {
					t.Fatalf("unexpected refusal for %s: %v", tc.mime, err)
				}
				got, ok := prepared.Document().Lookup("/messages/0/content/1")
				if !ok {
					t.Fatalf("missing part in %s", prepared.Document().Raw())
				}
				want := fmt.Sprintf(`{"image":{"format":%q,"source":{"bytes":"eA=="}}}`, tc.format)
				requireMediaPart(t, got.Bytes(), want)
			})
		}
	})

	t.Run("refuses empty MIME for bedrock image", func(t *testing.T) {
		part := Part{Kind: PartImage, Data: "eA==", Path: "/messages/0/content/1"}
		_, err := encodeImagePart(part, wire.Bedrock)
		requireMediaRefusal(t, err, part.Path, string(part.Kind))
		if !strings.Contains(err.Error(), "Bedrock requires a supported MIME type") {
			t.Fatalf("unexpected refusal message: %v", err)
		}
	})

	t.Run("accepts documented bedrock audio and video formats", func(t *testing.T) {
		for _, tc := range []struct {
			mime, block, format string
		}{
			{"audio/mpeg", "audio", "mpeg"},
			{"audio/mp3", "audio", "mp3"},
			{"audio/mp4", "audio", "mp4"},
			{"audio/aac", "audio", "aac"},
			{"audio/ogg", "audio", "ogg"},
			{"audio/opus", "audio", "opus"},
			{"audio/webm", "audio", "webm"},
			{"audio/flac", "audio", "flac"},
			{"video/mp4", "video", "mp4"},
			{"video/mpeg", "video", "mpeg"},
			{"video/webm", "video", "webm"},
		} {
			t.Run(tc.mime, func(t *testing.T) {
				req := geminiRequest(t, tc.mime)
				prepared, _, err := PrepareTarget(req, wire.Bedrock, "", "", "model", nil, false)
				if err != nil {
					t.Fatalf("unexpected refusal for %s: %v", tc.mime, err)
				}
				got, ok := prepared.Document().Lookup("/messages/0/content/1")
				if !ok {
					t.Fatalf("missing part in %s", prepared.Document().Raw())
				}
				want := fmt.Sprintf(`{%q:{"format":%q,"source":{"bytes":"eA=="}}}`, tc.block, tc.format)
				requireMediaPart(t, got.Bytes(), want)
			})
		}
	})

	t.Run("rejects audio and video kind mismatch", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			part Part
		}{
			{"audio part with video mime", Part{Kind: PartAudio, MIME: "video/mp4", Data: "eA==", Path: "/messages/0/content/1"}},
			{"video part with audio mime", Part{Kind: PartVideo, MIME: "audio/mp3", Data: "eA==", Path: "/messages/0/content/1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := encodePart(tc.part, "user", wire.Bedrock, 0, 1)
				requireMediaRefusal(t, err, tc.part.Path, string(tc.part.Kind))
			})
		}
	})
}

func requireMediaPart(t *testing.T, part []byte, want string) {
	t.Helper()
	var gotPart, wantPart any
	if err := json.Unmarshal(part, &gotPart); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &wantPart); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotPart, wantPart) {
		t.Fatalf("translated part %s, want %s", part, want)
	}
}

func TestTranslatedDocumentEstimateSkipsBase64(t *testing.T) {
	estimatePDF := func(bytes string) int64 {
		t.Helper()
		request, err := Parse(wire.Gemini, []byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"application/pdf","data":"`+bytes+`"}}]}]}`), "route")
		if err != nil {
			t.Fatal(err)
		}
		encoded, family, err := EncodeTarget(request, wire.Chat, "openai", "openai", "model", nil)
		if err != nil {
			t.Fatal(err)
		}
		target, err := Parse(family, encoded, "")
		if err != nil {
			t.Fatal(err)
		}
		return estimate.Walk(target).Input(estimate.ForModel("model", nil)).Tokens
	}
	if small, large := estimatePDF("eA=="), estimatePDF(strings.Repeat("eHl6", 65536)); small != large {
		t.Fatalf("changing document byte length changed estimated tokens from %d to %d", small, large)
	}
}

func TestTranslatedToolResultKeepsMedia(t *testing.T) {
	const failedSnapshot = `{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"snapshot","is_error":true,"content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}]}]}]}`
	for _, tc := range []struct {
		name             string
		source, target   wire.Format
		body, path, want string
	}{
		{"image to responses", wire.Anthropic, wire.Responses,
			`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"snapshot","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"eA=="}}]}]}]}`,
			"/input/0", `{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}`},
		{"failed image to bedrock", wire.Anthropic, wire.Bedrock, failedSnapshot,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"snapshot","status":"error","content":[{"image":{"format":"png","source":{"bytes":"eA=="}}}]}}`},
		{"failed image to responses", wire.Anthropic, wire.Responses, failedSnapshot,
			"/input/0", `{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}`},
		{"document to responses", wire.Anthropic, wire.Responses,
			`{"model":"route","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"scan","content":[{"type":"text","text":"found"},{"type":"document","title":"sample.pdf","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}]}]}`,
			"/input/0", `{"type":"function_call_output","call_id":"scan","output":[{"type":"input_text","text":"found"},{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}`},
		{"text document to anthropic", wire.Responses, wire.Anthropic,
			`{"model":"route","max_output_tokens":16,"input":[{"type":"function_call_output","call_id":"read","output":[{"type":"input_file","filename":"note.txt","file_data":"data:text/plain;base64,YQpi4pyT"}]}]}`,
			"/messages/0/content/0", `{"type":"tool_result","tool_use_id":"read","content":[{"type":"document","title":"note.txt","source":{"type":"text","media_type":"text/plain","data":"a\nb✓"}}]}`},
		{"document to anthropic", wire.Responses, wire.Anthropic,
			`{"model":"route","max_output_tokens":16,"input":[{"type":"function_call_output","call_id":"scan","output":[{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"type":"tool_result","tool_use_id":"scan","content":[{"type":"document","title":"sample.pdf","source":{"type":"base64","media_type":"application/pdf","data":"eA=="}}]}`},
		{"document to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"scan","output":[{"type":"input_file","filename":"sample.pdf","file_data":"data:application/pdf;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"scan","content":[{"document":{"format":"pdf","name":"document-1-1","source":{"bytes":"eA=="}}}]}}`},
		{"video to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"camera","output":[{"type":"input_file","file_data":"data:video/mp4;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"camera","content":[{"video":{"format":"mp4","source":{"bytes":"eA=="}}}]}}`},
		{"image to bedrock", wire.Responses, wire.Bedrock,
			`{"model":"route","input":[{"type":"function_call_output","call_id":"snapshot","output":[{"type":"input_image","image_url":"data:image/png;base64,eA=="}]}]}`,
			"/messages/0/content/0", `{"toolResult":{"toolUseId":"snapshot","content":[{"image":{"format":"png","source":{"bytes":"eA=="}}}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := Parse(tc.source, []byte(tc.body), "route")
			if err != nil {
				t.Fatal(err)
			}
			out, _, err := PrepareTarget(request, tc.target, "", "", "model", nil, false)
			if err != nil {
				t.Fatal(err)
			}
			part, ok := out.Document().Lookup(tc.path)
			if !ok {
				t.Fatalf("missing tool result in %s", out.Document().Raw())
			}
			requireMediaPart(t, part.Bytes(), tc.want)
		})
	}
}

func TestGeminiTranslatedToolStepSignatures(t *testing.T) {
	// The validator bypass sentinel and its placement are defined by
	// https://ai.google.dev/gemini-api/docs/thought-signatures?generate-content=true,
	// verified 2026-12-02.
	const sentinel = "skip_thought_signature_validator"
	type call struct {
		Args json.RawMessage `json:"args"`
		ID   string          `json:"id"`
		Name string          `json:"name"`
	}
	type response struct {
		ID       string            `json:"id"`
		Name     string            `json:"name"`
		Response map[string]string `json:"response"`
	}
	type part struct {
		FunctionCall     *call     `json:"functionCall"`
		FunctionResponse *response `json:"functionResponse"`
		Text             string    `json:"text"`
		ThoughtSignature string    `json:"thoughtSignature"`
	}
	type content struct {
		Parts []part `json:"parts"`
		Role  string `json:"role"`
	}
	decode := func(t *testing.T, encoded []byte) []content {
		t.Helper()
		var target struct {
			Contents []content `json:"contents"`
		}
		if err := json.Unmarshal(encoded, &target); err != nil {
			t.Fatal(err)
		}
		return target.Contents
	}

	t.Run("chat history marks only the first call of each current-turn model step", func(t *testing.T) {
		body := []byte(`{"model":"route","messages":[` +
			`{"role":"user","content":"before"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call-old","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"old\"}"}}]},` +
			`{"role":"tool","tool_call_id":"call-old","content":"old result"},` +
			`{"role":"user","content":"now"},` +
			`{"role":"assistant","content":"checking","tool_calls":[{"id":"call-one","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"one\"}"}},{"id":"call-two","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"two\"}"}}]},` +
			`{"role":"tool","tool_call_id":"call-one","content":"one result"},` +
			`{"role":"tool","tool_call_id":"call-two","content":"two result"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call-next","type":"function","function":{"name":"finish","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"call-next","content":"next result"}` +
			`]}`)
		request, err := Parse(wire.Chat, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 8 {
			t.Fatalf("contents length = %d in %s", len(contents), encoded)
		}
		if contents[1].Role != "model" || len(contents[1].Parts) != 1 || contents[1].Parts[0].ThoughtSignature != "" {
			t.Fatalf("previous-turn call changed signature placement %s", encoded)
		}
		step := contents[4]
		if step.Role != "model" || len(step.Parts) != 3 || step.Parts[0].Text != "checking" || step.Parts[0].ThoughtSignature != "" {
			t.Fatalf("text part changed %s", encoded)
		}
		first, sibling := step.Parts[1], step.Parts[2]
		if first.FunctionCall == nil || first.FunctionCall.ID != "call-one" || first.FunctionCall.Name != "lookup" || string(first.FunctionCall.Args) != `{"q":"one"}` || first.ThoughtSignature != sentinel {
			t.Fatalf("first current-step call does not carry exactly one sentinel %s", encoded)
		}
		if sibling.FunctionCall == nil || sibling.FunctionCall.ID != "call-two" || sibling.ThoughtSignature != "" {
			t.Fatalf("parallel sibling changed %s", encoded)
		}
		results := contents[5]
		if results.Role != "user" || len(results.Parts) != 2 || results.Parts[0].FunctionResponse == nil || results.Parts[1].FunctionResponse == nil || results.Parts[0].FunctionResponse.ID != "call-one" || results.Parts[1].FunctionResponse.ID != "call-two" || results.Parts[0].ThoughtSignature != "" || results.Parts[1].ThoughtSignature != "" {
			t.Fatalf("parallel results were not grouped without signatures %s", encoded)
		}
		next := contents[6]
		if next.Role != "model" || len(next.Parts) != 1 || next.Parts[0].FunctionCall == nil || next.Parts[0].FunctionCall.ID != "call-next" || next.Parts[0].ThoughtSignature != sentinel {
			t.Fatalf("next model step first call lacks sentinel %s", encoded)
		}
		if contents[7].Role != "user" || len(contents[7].Parts) != 1 || contents[7].Parts[0].FunctionResponse == nil || contents[7].Parts[0].FunctionResponse.ID != "call-next" || contents[7].Parts[0].ThoughtSignature != "" {
			t.Fatalf("final result changed %s", encoded)
		}
	})

	t.Run("responses consecutive calls replay as one marked gemini model step", func(t *testing.T) {
		body := []byte(`{"model":"route","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"now"}]},` +
			`{"type":"function_call","call_id":"call-one","name":"lookup","arguments":"{\"q\":\"one\"}"},` +
			`{"type":"function_call","call_id":"call-two","name":"lookup","arguments":"{\"q\":\"two\"}"},` +
			`{"type":"function_call_output","call_id":"call-one","output":"one result"},` +
			`{"type":"function_call_output","call_id":"call-two","output":"two result"}` +
			`]}`)
		request, err := Parse(wire.Responses, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 3 || contents[1].Role != "model" || len(contents[1].Parts) != 2 {
			t.Fatalf("consecutive responses calls did not form one model step %s", encoded)
		}
		if contents[1].Parts[0].FunctionCall == nil || contents[1].Parts[0].FunctionCall.ID != "call-one" || contents[1].Parts[0].ThoughtSignature != sentinel || contents[1].Parts[1].FunctionCall == nil || contents[1].Parts[1].FunctionCall.ID != "call-two" || contents[1].Parts[1].ThoughtSignature != "" {
			t.Fatalf("responses model step signature placement changed %s", encoded)
		}
		if contents[2].Role != "user" || len(contents[2].Parts) != 2 || contents[2].Parts[0].FunctionResponse == nil || contents[2].Parts[1].FunctionResponse == nil || contents[2].Parts[0].FunctionResponse.ID != "call-one" || contents[2].Parts[1].FunctionResponse.ID != "call-two" {
			t.Fatalf("responses results were not grouped in one user step %s", encoded)
		}
	})

	t.Run("anthropic history keeps text between signed and unsigned calls", func(t *testing.T) {
		body := []byte(`{"model":"route","max_tokens":12,"messages":[` +
			`{"role":"user","content":"check"},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"call-one","name":"lookup","input":{"q":"one"}},{"type":"text","text":"between"},{"type":"tool_use","id":"call-two","name":"finish","input":{}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-one","content":"one result"},{"type":"tool_result","tool_use_id":"call-two","content":"two result"}]}` +
			`]}`)
		request, err := Parse(wire.Anthropic, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		contents := decode(t, encoded)
		if len(contents) != 3 {
			t.Fatalf("contents length = %d in %s", len(contents), encoded)
		}
		step := contents[1]
		if step.Role != "model" || len(step.Parts) != 3 {
			t.Fatalf("model step shape changed %s", encoded)
		}
		first, middle, second := step.Parts[0], step.Parts[1], step.Parts[2]
		if first.FunctionCall == nil || first.FunctionCall.ID != "call-one" || first.FunctionCall.Name != "lookup" || string(first.FunctionCall.Args) != `{"q":"one"}` || first.ThoughtSignature != sentinel || first.Text != "" || first.FunctionResponse != nil {
			t.Fatalf("first call is not exactly the signed first part %s", encoded)
		}
		if middle.FunctionCall != nil || middle.FunctionResponse != nil || middle.Text != "between" || middle.ThoughtSignature != "" {
			t.Fatalf("text between calls changed order or gained a signature %s", encoded)
		}
		if second.FunctionCall == nil || second.FunctionCall.ID != "call-two" || second.FunctionCall.Name != "finish" || string(second.FunctionCall.Args) != `{}` || second.ThoughtSignature != "" || second.Text != "" || second.FunctionResponse != nil {
			t.Fatalf("second call is not exactly the unsigned third part %s", encoded)
		}
		results := contents[2]
		if results.Role != "user" || len(results.Parts) != 2 || results.Parts[0].FunctionResponse == nil || results.Parts[1].FunctionResponse == nil || results.Parts[0].FunctionResponse.ID != "call-one" || results.Parts[1].FunctionResponse.ID != "call-two" {
			t.Fatalf("matching results were not grouped in order %s", encoded)
		}
	})

	t.Run("native provider signatures pass through unchanged", func(t *testing.T) {
		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"now"}]},{"role":"model","parts":[{"functionCall":{"args":{"q":"one"},"id":"call-one","name":"lookup"},"thoughtSignature":"encrypted-provider-signature"},{"functionCall":{"args":{},"id":"call-two","name":"lookup"}}]},{"role":"user","parts":[{"functionResponse":{"id":"call-one","name":"lookup","response":{"output":"one result"}}},{"functionResponse":{"id":"call-two","name":"lookup","response":{"output":"two result"}}}]}]}`)
		request, err := Parse(wire.Gemini, body, "route")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(request, wire.Gemini, "gemini", "gemini", "native-model", nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != string(body) {
			t.Fatalf("native Gemini request changed\n got %s\nwant %s", encoded, body)
		}
	})
}

func TestTranslatedToolHistoryKeepsBlockOrder(t *testing.T) {
	t.Parallel()
	r, err := Parse(wire.Anthropic, []byte(`{"model":"route","max_tokens":12,"messages":[{"role":"user","content":"check"},{"role":"assistant","content":[{"type":"text","text":"before"},{"type":"tool_use","id":"a","name":"read","input":{}},{"type":"text","text":"after"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target wire.Format
		kind   string
		paths  []string
	}{
		{wire.Gemini, "gemini", []string{"/contents/1/parts/0/text", "/contents/1/parts/1/functionCall/name", "/contents/1/parts/2/text"}},
		{wire.Bedrock, "bedrock", []string{"/messages/1/content/0/text", "/messages/1/content/1/toolUse/name", "/messages/1/content/2/text"}},
		{wire.Responses, "openai", []string{"/input/1/content/0/text", "/input/2/name", "/input/3/content/0/text"}},
	} {
		body, _, err := EncodeTarget(r, tc.target, tc.kind, tc.kind, "served", nil)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"before", "read", "after"} {
			value, _ := doc.Lookup(tc.paths[i])
			if wire.StringValue(value) != want {
				t.Errorf("%s reordered transcript: %s", tc.target, body)
				break
			}
		}
	}
}

func TestResponsesInputEncodingPreservesAssistantTextBeforeToolCalls(t *testing.T) {
	t.Parallel()

	type inputItem struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		CallID  string `json:"call_id"`
		Name    string `json:"name"`
		Output  string `json:"output"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	decodeInput := func(t *testing.T, body []byte) []inputItem {
		t.Helper()
		var payload struct {
			Input []inputItem `json:"input"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("unmarshal responses payload: %v\n%s", err, body)
		}
		return payload.Input
	}

	t.Run("chat assistant text precedes multiple tool calls and outputs", func(t *testing.T) {
		t.Parallel()
		r, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[`+
			`{"role":"user","content":"check both"},`+
			`{"role":"assistant","content":"checking","tool_calls":[`+
			`{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a\"}"}},`+
			`{"id":"call_2","type":"function","function":{"name":"stat","arguments":"{\"path\":\"b\"}"}}`+
			`]},`+
			`{"role":"tool","tool_call_id":"call_1","content":"alpha"},`+
			`{"role":"tool","tool_call_id":"call_2","content":"beta"}`+
			`]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := EncodeTarget(r, wire.Responses, "openai", "openai", "served", nil)
		if err != nil {
			t.Fatal(err)
		}
		items := decodeInput(t, body)
		if len(items) != 6 {
			t.Fatalf("got %d input items, want 6: %s", len(items), body)
		}
		if items[0].Role != "user" || len(items[0].Content) != 1 || items[0].Content[0].Text != "check both" {
			t.Fatalf("unexpected item[0]: %+v", items[0])
		}
		if items[1].Role != "assistant" || len(items[1].Content) != 1 || items[1].Content[0].Text != "checking" {
			t.Fatalf("expected assistant text before tool calls, got item[1]: %+v\nfull: %s", items[1], body)
		}
		if items[2].Type != "function_call" || items[2].CallID != "call_1" || items[2].Name != "read" {
			t.Fatalf("unexpected item[2]: %+v", items[2])
		}
		if items[3].Type != "function_call" || items[3].CallID != "call_2" || items[3].Name != "stat" {
			t.Fatalf("unexpected item[3]: %+v", items[3])
		}
		if items[4].Type != "function_call_output" || items[4].CallID != "call_1" || items[4].Output != "alpha" {
			t.Fatalf("unexpected item[4]: %+v", items[4])
		}
		if items[5].Type != "function_call_output" || items[5].CallID != "call_2" || items[5].Output != "beta" {
			t.Fatalf("unexpected item[5]: %+v", items[5])
		}
	})

	t.Run("chat tool-call-only assistant turn omits empty message", func(t *testing.T) {
		t.Parallel()
		r, err := Parse(wire.Chat, []byte(`{"model":"route","messages":[`+
			`{"role":"user","content":"run"},`+
			`{"role":"assistant","content":null,"tool_calls":[`+
			`{"id":"call_1","type":"function","function":{"name":"read","arguments":"{}"}},`+
			`{"id":"call_2","type":"function","function":{"name":"stat","arguments":"{}"}}`+
			`]},`+
			`{"role":"tool","tool_call_id":"call_1","content":"ok1"},`+
			`{"role":"tool","tool_call_id":"call_2","content":"ok2"}`+
			`]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		body, _, err := EncodeTarget(r, wire.Responses, "openai", "openai", "served", nil)
		if err != nil {
			t.Fatal(err)
		}
		items := decodeInput(t, body)
		if len(items) != 5 {
			t.Fatalf("got %d input items, want 5: %s", len(items), body)
		}
		if items[0].Role != "user" {
			t.Fatalf("unexpected item[0]: %+v", items[0])
		}
		if items[1].Type != "function_call" || items[1].CallID != "call_1" {
			t.Fatalf("unexpected item[1]: %+v", items[1])
		}
		if items[2].Type != "function_call" || items[2].CallID != "call_2" {
			t.Fatalf("unexpected item[2]: %+v", items[2])
		}
		if items[3].Type != "function_call_output" || items[3].CallID != "call_1" {
			t.Fatalf("unexpected item[3]: %+v", items[3])
		}
		if items[4].Type != "function_call_output" || items[4].CallID != "call_2" {
			t.Fatalf("unexpected item[4]: %+v", items[4])
		}
	})

	t.Run("responses round-trip preserves text before multiple tool calls", func(t *testing.T) {
		t.Parallel()
		fields, err := object(json.RawMessage(`{"model":"route","input":[` +
			`{"role":"user","content":[{"type":"input_text","text":"check"}]},` +
			`{"role":"assistant","content":[{"type":"output_text","text":"checking"}]},` +
			`{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"},` +
			`{"type":"function_call","call_id":"call_2","name":"stat","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"call_1","output":"ok1"},` +
			`{"type":"function_call_output","call_id":"call_2","output":"ok2"}` +
			`]}`))
		if err != nil {
			t.Fatal(err)
		}
		gen, err := decodeGeneration(wire.Responses, fields)
		if err != nil {
			t.Fatal(err)
		}
		encodedFields, err := encodeOpenAIResponses(gen, "served", false)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(encodedFields)
		if err != nil {
			t.Fatal(err)
		}
		items := decodeInput(t, body)
		if len(items) != 6 {
			t.Fatalf("got %d input items, want 6: %s", len(items), body)
		}
		if items[1].Role != "assistant" || len(items[1].Content) != 1 || items[1].Content[0].Text != "checking" {
			t.Fatalf("expected assistant text before tool calls, got item[1]: %+v", items[1])
		}
		if items[2].Type != "function_call" || items[2].CallID != "call_1" || items[3].Type != "function_call" || items[3].CallID != "call_2" {
			t.Fatalf("unexpected function_call items: %+v, %+v", items[2], items[3])
		}
		if items[4].Type != "function_call_output" || items[4].CallID != "call_1" || items[5].Type != "function_call_output" || items[5].CallID != "call_2" {
			t.Fatalf("unexpected function_call_output items: %+v, %+v", items[4], items[5])
		}
	})

	t.Run("responses round-trip tool-call-only turn with multiple calls", func(t *testing.T) {
		t.Parallel()
		fields, err := object(json.RawMessage(`{"model":"route","input":[` +
			`{"role":"user","content":[{"type":"input_text","text":"run"}]},` +
			`{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"},` +
			`{"type":"function_call","call_id":"call_2","name":"stat","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"call_1","output":"ok1"},` +
			`{"type":"function_call_output","call_id":"call_2","output":"ok2"}` +
			`]}`))
		if err != nil {
			t.Fatal(err)
		}
		gen, err := decodeGeneration(wire.Responses, fields)
		if err != nil {
			t.Fatal(err)
		}
		encodedFields, err := encodeOpenAIResponses(gen, "served", false)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(encodedFields)
		if err != nil {
			t.Fatal(err)
		}
		items := decodeInput(t, body)
		if len(items) != 5 {
			t.Fatalf("got %d input items, want 5: %s", len(items), body)
		}
		if items[1].Type != "function_call" || items[1].CallID != "call_1" || items[2].Type != "function_call" || items[2].CallID != "call_2" {
			t.Fatalf("unexpected function_call items: %+v, %+v", items[1], items[2])
		}
	})

	t.Run("fallback offset places calls after text when callOffsets is empty", func(t *testing.T) {
		t.Parallel()
		input, err := encodeResponsesInput([]Message{
			{
				Role:  "assistant",
				Parts: []Part{{Kind: PartText, Text: "before"}},
				Calls: []wire.ToolCall{
					{ID: "call_1", Name: "read", Arguments: "{}"},
					{ID: "call_2", Name: "stat", Arguments: "{}"},
				},
			},
			{
				Role: "assistant",
				Calls: []wire.ToolCall{
					{ID: "call_3", Name: "write", Arguments: "{}"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(input) != 4 {
			t.Fatalf("got %d items, want 4: %#v", len(input), input)
		}
		msg, ok := input[0].(oaiRespMsg)
		if !ok || msg.Role != "assistant" || len(msg.Content) != 1 {
			t.Fatalf("expected assistant message first, got %#v", input[0])
		}
		for i, wantID := range []string{"call_1", "call_2", "call_3"} {
			call, ok := input[i+1].(oaiRespFnCall)
			if !ok || call.CallID != wantID {
				t.Fatalf("item[%d] = %#v, want function_call %s", i+1, input[i+1], wantID)
			}
		}
	})
}

func TestAnthropicToolChoiceEncoding(t *testing.T) {
	t.Parallel()
	const toolDef = `{"type":"function","function":{"name":"clock","parameters":{"type":"object"}}}`
	buildBody := func(withTools bool, extra string) []byte {
		var b strings.Builder
		b.WriteString(`{"model":"route","messages":[{"role":"user","content":"hello"}]`)
		if withTools {
			b.WriteString(`,"tools":[`)
			b.WriteString(toolDef)
			b.WriteString(`]`)
		}
		if extra != "" {
			b.WriteString(`,`)
			b.WriteString(extra)
		}
		b.WriteString(`}`)
		return []byte(b.String())
	}

	for _, tc := range []struct {
		name      string
		withTools bool
		extra     string
		want      string // empty means tool_choice must be absent
		wantParam string // non-empty expects unsupported_parameter error for this param
	}{
		// With tools: tool_choice "none" omits disable_parallel_tool_use while still validating parallel_tool_calls.
		{
			name:      "none with parallel_tool_calls false omits disable_parallel_tool_use",
			withTools: true,
			extra:     `"tool_choice":"none","parallel_tool_calls":false`,
			want:      `{"type":"none"}`,
		},
		{
			name:      "none with parallel_tool_calls true omits disable_parallel_tool_use",
			withTools: true,
			extra:     `"tool_choice":"none","parallel_tool_calls":true`,
			want:      `{"type":"none"}`,
		},
		{
			name:      "none with non-boolean parallel_tool_calls is rejected",
			withTools: true,
			extra:     `"tool_choice":"none","parallel_tool_calls":"no"`,
			wantParam: "parallel_tool_calls",
		},
		// With tools: valid auto, required, named function, and synthesized auto combinations.
		{
			name:      "auto with parallel_tool_calls false",
			withTools: true,
			extra:     `"tool_choice":"auto","parallel_tool_calls":false`,
			want:      `{"type":"auto","disable_parallel_tool_use":true}`,
		},
		{
			name:      "auto with parallel_tool_calls true",
			withTools: true,
			extra:     `"tool_choice":"auto","parallel_tool_calls":true`,
			want:      `{"type":"auto","disable_parallel_tool_use":false}`,
		},
		{
			name:      "required with parallel_tool_calls false",
			withTools: true,
			extra:     `"tool_choice":"required","parallel_tool_calls":false`,
			want:      `{"type":"any","disable_parallel_tool_use":true}`,
		},
		{
			name:      "required with parallel_tool_calls true",
			withTools: true,
			extra:     `"tool_choice":"required","parallel_tool_calls":true`,
			want:      `{"type":"any","disable_parallel_tool_use":false}`,
		},
		{
			name:      "named function with parallel_tool_calls false",
			withTools: true,
			extra:     `"tool_choice":{"type":"function","function":{"name":"clock"}},"parallel_tool_calls":false`,
			want:      `{"type":"tool","name":"clock","disable_parallel_tool_use":true}`,
		},
		{
			name:      "named function with parallel_tool_calls true",
			withTools: true,
			extra:     `"tool_choice":{"type":"function","function":{"name":"clock"}},"parallel_tool_calls":true`,
			want:      `{"type":"tool","name":"clock","disable_parallel_tool_use":false}`,
		},
		{
			name:      "undeclared named function is rejected",
			withTools: true,
			extra:     `"tool_choice":{"type":"function","function":{"name":"weather"}}`,
			wantParam: "unknown named tool",
		},
		{
			name:      "omitted tool_choice with parallel_tool_calls false synthesizes auto",
			withTools: true,
			extra:     `"parallel_tool_calls":false`,
			want:      `{"type":"auto","disable_parallel_tool_use":true}`,
		},
		{
			name:      "omitted tool_choice with parallel_tool_calls true synthesizes auto",
			withTools: true,
			extra:     `"parallel_tool_calls":true`,
			want:      `{"type":"auto","disable_parallel_tool_use":false}`,
		},
		// Without tools: never emit tool_choice, validate parallel_tool_calls, and reject incompatible tool_choice.
		{
			name:      "no tools with parallel_tool_calls false omits tool_choice",
			withTools: false,
			extra:     `"parallel_tool_calls":false`,
		},
		{
			name:      "no tools with parallel_tool_calls true omits tool_choice",
			withTools: false,
			extra:     `"parallel_tool_calls":true`,
		},
		{
			name:      "no tools with tool_choice auto omits tool_choice",
			withTools: false,
			extra:     `"tool_choice":"auto"`,
		},
		{
			name:      "no tools with tool_choice none and parallel_tool_calls false omits tool_choice",
			withTools: false,
			extra:     `"tool_choice":"none","parallel_tool_calls":false`,
		},
		{
			name:      "no tools with non-boolean parallel_tool_calls is rejected",
			withTools: false,
			extra:     `"parallel_tool_calls":"no"`,
			wantParam: "parallel_tool_calls",
		},
		{
			name:      "no tools with tool_choice required is rejected",
			withTools: false,
			extra:     `"tool_choice":"required"`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools with named function tool_choice is rejected",
			withTools: false,
			extra:     `"tool_choice":{"type":"function","function":{"name":"clock"}}`,
			wantParam: "tool choice without tools",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := Parse(wire.Chat, buildBody(tc.withTools, tc.extra), "")
			if err != nil {
				t.Fatal(err)
			}
			encoded, _, err := EncodeTarget(req, wire.Anthropic, "anthropic", "anthropic", "served", nil)
			if tc.wantParam != "" {
				var refusal *wire.RequestError
				if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.wantParam {
					t.Fatalf("want unsupported_parameter for %q, got %#v", tc.wantParam, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			doc, err := oif.ParseJSON(encoded, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			got, ok := doc.Lookup("/tool_choice")
			if tc.want == "" {
				if ok {
					t.Fatalf("expected tool_choice to be omitted, got %s in %s", got.Raw(), encoded)
				}
				return
			}
			if !ok {
				t.Fatalf("expected tool_choice %s, got absent in %s", tc.want, encoded)
			}
			requireMediaPart(t, got.Bytes(), tc.want)
		})
	}

	// Direct encoder validation for malformed and invalid tool_choice values.
	for _, tc := range []struct {
		name      string
		withTools bool
		choice    string
		wantParam string
	}{
		{
			name:      "with tools wrong type is rejected",
			withTools: true,
			choice:    `{"type":"tool","function":{"name":"clock"}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools missing type is rejected",
			withTools: true,
			choice:    `{"function":{"name":"clock"}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools missing function object is rejected",
			withTools: true,
			choice:    `{"type":"function"}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools empty function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":""}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools non-string function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":123}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools undeclared function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":"other"}}`,
			wantParam: "unknown named tool",
		},
		{
			name:      "with tools number tool_choice is rejected",
			withTools: true,
			choice:    `42`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools array tool_choice is rejected",
			withTools: true,
			choice:    `["clock"]`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools unknown string tool_choice is rejected",
			withTools: true,
			choice:    `"bogus"`,
			wantParam: "tool_choice",
		},
		{
			name:      "no tools number tool_choice is rejected",
			withTools: false,
			choice:    `42`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools array tool_choice is rejected",
			withTools: false,
			choice:    `["clock"]`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools unknown string tool_choice is rejected",
			withTools: false,
			choice:    `"bogus"`,
			wantParam: "tool choice without tools",
		},
	} {
		for _, count := range []bool{false, true} {
			name := tc.name
			if count {
				name += " on count"
			}
			t.Run(name, func(t *testing.T) {
				gen := &Generation{
					Messages:   []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hello"}}}},
					Parameters: Object{"tool_choice": json.RawMessage(tc.choice)},
				}
				if tc.withTools {
					gen.Tools = []Tool{{Name: "clock"}}
				}
				_, err := encodeAnthropicGeneration(gen, "served", count)
				var refusal *wire.RequestError
				if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.wantParam {
					t.Fatalf("want unsupported_parameter for %q, got %#v", tc.wantParam, err)
				}
			})
		}
	}

	// Anthropic decoder validation for named tool_choice entries.
	for _, tc := range []struct {
		name      string
		choice    string
		want      string
		wantParam string
	}{
		{
			name:   "decode valid named tool choice",
			choice: `{"type":"tool","name":"clock"}`,
			want:   `{"type":"function","function":{"name":"clock"}}`,
		},
		{
			name:      "decode rejects missing tool name",
			choice:    `{"type":"tool"}`,
			wantParam: "/tool_choice/name",
		},
		{
			name:      "decode rejects empty tool name",
			choice:    `{"type":"tool","name":""}`,
			wantParam: "/tool_choice/name",
		},
		{
			name:      "decode rejects null tool name",
			choice:    `{"type":"tool","name":null}`,
			wantParam: "/tool_choice/name",
		},
		{
			name:      "decode rejects non-string tool name",
			choice:    `{"type":"tool","name":123}`,
			wantParam: "/tool_choice/name",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"route","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"clock","input_schema":{"type":"object"}}],"tool_choice":` + tc.choice + `}`
			fields, err := object(json.RawMessage(body))
			if err != nil {
				t.Fatal(err)
			}
			gen, err := decodeGeneration(wire.Anthropic, fields)
			if tc.wantParam != "" {
				var refusal *wire.RequestError
				if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.wantParam {
					t.Fatalf("want unsupported_parameter for %q, got %#v", tc.wantParam, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			requireMediaPart(t, gen.Parameters["tool_choice"], tc.want)
		})
	}
}

func TestGeminiToolChoiceEncoding(t *testing.T) {
	t.Parallel()
	const toolDef = `{"type":"function","function":{"name":"clock","parameters":{"type":"object"}}}`
	buildBody := func(target wire.Format, withTools bool, extra string) (wire.Format, []byte) {
		var b strings.Builder
		source := wire.Chat
		if target == wire.GeminiCount {
			source = wire.InputTokens
			b.WriteString(`{"model":"route","input":"hello"`)
		} else {
			b.WriteString(`{"model":"route","messages":[{"role":"user","content":"hello"}]`)
		}
		if withTools {
			b.WriteString(`,"tools":[`)
			b.WriteString(toolDef)
			b.WriteString(`]`)
		}
		if extra != "" {
			b.WriteString(`,`)
			b.WriteString(extra)
		}
		b.WriteString(`}`)
		return source, []byte(b.String())
	}

	for _, tc := range []struct {
		name      string
		target    wire.Format
		withTools bool
		extra     string
		want      string // empty means toolConfig must be absent
		wantParam string // non-empty expects unsupported_parameter error for this param
	}{
		// With tools: valid auto, none, required, and declared named function choices.
		{
			name:      "auto with tools",
			target:    wire.Gemini,
			withTools: true,
			extra:     `"tool_choice":"auto"`,
			want:      `{"functionCallingConfig":{"mode":"AUTO"}}`,
		},
		{
			name:      "none with tools",
			target:    wire.Gemini,
			withTools: true,
			extra:     `"tool_choice":"none"`,
			want:      `{"functionCallingConfig":{"mode":"NONE"}}`,
		},
		{
			name:      "required with tools",
			target:    wire.Gemini,
			withTools: true,
			extra:     `"tool_choice":"required"`,
			want:      `{"functionCallingConfig":{"mode":"ANY"}}`,
		},
		{
			name:      "declared named function with tools",
			target:    wire.Gemini,
			withTools: true,
			extra:     `"tool_choice":{"type":"function","function":{"name":"clock"}}`,
			want:      `{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["clock"]}}`,
		},
		{
			name:      "undeclared named function with tools is rejected",
			target:    wire.Gemini,
			withTools: true,
			extra:     `"tool_choice":{"type":"function","function":{"name":"weather"}}`,
			wantParam: "unknown named tool",
		},
		// Without tools: omit toolConfig for absent, auto, and none; reject required and named choices.
		{
			name:      "no tools with absent tool_choice omits toolConfig",
			target:    wire.Gemini,
			withTools: false,
		},
		{
			name:      "no tools with tool_choice auto omits toolConfig",
			target:    wire.Gemini,
			withTools: false,
			extra:     `"tool_choice":"auto"`,
		},
		{
			name:      "no tools with tool_choice none omits toolConfig",
			target:    wire.Gemini,
			withTools: false,
			extra:     `"tool_choice":"none"`,
		},
		{
			name:      "no tools with tool_choice auto omits toolConfig on count",
			target:    wire.GeminiCount,
			withTools: false,
			extra:     `"tool_choice":"auto"`,
		},
		{
			name:      "no tools with tool_choice none omits toolConfig on count",
			target:    wire.GeminiCount,
			withTools: false,
			extra:     `"tool_choice":"none"`,
		},
		{
			name:      "no tools with tool_choice required is rejected",
			target:    wire.Gemini,
			withTools: false,
			extra:     `"tool_choice":"required"`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools with named function tool_choice is rejected",
			target:    wire.Gemini,
			withTools: false,
			extra:     `"tool_choice":{"type":"function","function":{"name":"clock"}}`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools with tool_choice required is rejected on count",
			target:    wire.GeminiCount,
			withTools: false,
			extra:     `"tool_choice":"required"`,
			wantParam: "tool choice without tools",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, body := buildBody(tc.target, tc.withTools, tc.extra)
			req, err := Parse(source, body, "")
			if err != nil {
				t.Fatal(err)
			}
			encoded, _, err := EncodeTarget(req, tc.target, "gemini", "gemini", "served", nil)
			if tc.wantParam != "" {
				var refusal *wire.RequestError
				if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.wantParam {
					t.Fatalf("want unsupported_parameter for %q, got %#v", tc.wantParam, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			doc, err := oif.ParseJSON(encoded, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			path := "/toolConfig"
			if tc.target == wire.GeminiCount {
				path = "/generateContentRequest/toolConfig"
			}
			got, ok := doc.Lookup(path)
			if tc.want == "" {
				if ok {
					t.Fatalf("expected %s to be omitted, got %s in %s", path, got.Raw(), encoded)
				}
				return
			}
			if !ok {
				t.Fatalf("expected %s %s, got absent in %s", path, tc.want, encoded)
			}
			requireMediaPart(t, got.Bytes(), tc.want)
		})
	}

	// Direct encoder validation for malformed and invalid tool_choice values.
	for _, tc := range []struct {
		name      string
		withTools bool
		choice    string
		wantParam string
	}{
		{
			name:      "with tools wrong type is rejected",
			withTools: true,
			choice:    `{"type":"tool","function":{"name":"clock"}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools missing type is rejected",
			withTools: true,
			choice:    `{"function":{"name":"clock"}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools missing function object is rejected",
			withTools: true,
			choice:    `{"type":"function"}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools empty function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":""}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools non-string function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":123}}`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools undeclared function name is rejected",
			withTools: true,
			choice:    `{"type":"function","function":{"name":"other"}}`,
			wantParam: "unknown named tool",
		},
		{
			name:      "with tools number tool_choice is rejected",
			withTools: true,
			choice:    `42`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools array tool_choice is rejected",
			withTools: true,
			choice:    `["clock"]`,
			wantParam: "tool_choice",
		},
		{
			name:      "with tools unknown string tool_choice is rejected",
			withTools: true,
			choice:    `"bogus"`,
			wantParam: "tool_choice",
		},
		{
			name:      "no tools number tool_choice is rejected",
			withTools: false,
			choice:    `42`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools array tool_choice is rejected",
			withTools: false,
			choice:    `["clock"]`,
			wantParam: "tool choice without tools",
		},
		{
			name:      "no tools unknown string tool_choice is rejected",
			withTools: false,
			choice:    `"bogus"`,
			wantParam: "tool choice without tools",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gen := &Generation{
				Messages:   []Message{{Role: "user", Parts: []Part{{Kind: PartText, Text: "hello"}}}},
				Parameters: Object{"tool_choice": json.RawMessage(tc.choice)},
			}
			if tc.withTools {
				gen.Tools = []Tool{{Name: "clock"}}
			}
			_, err := encodeGeminiGeneration(gen, "gemini-2.5-pro", false, 0)
			var refusal *wire.RequestError
			if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != tc.wantParam {
				t.Fatalf("want unsupported_parameter for %q, got %#v", tc.wantParam, err)
			}
		})
	}
}

func TestAnthropicToolUseInputMustBeObject(t *testing.T) {
	t.Parallel()

	t.Run("decode rejects missing null and non-object input", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			block   string
			wantArg string
		}{
			{
				name:  "missing input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup"}`,
			},
			{
				name:  "null input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup","input":null}`,
			},
			{
				name:  "array input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup","input":[1,2]}`,
			},
			{
				name:  "string input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup","input":"hello"}`,
			},
			{
				name:  "number input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup","input":42}`,
			},
			{
				name:  "boolean input",
				block: `{"type":"tool_use","id":"toolu_1","name":"lookup","input":true}`,
			},
			{
				name:    "empty object input",
				block:   `{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}`,
				wantArg: `{}`,
			},
			{
				name:    "populated object input",
				block:   `{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"city":"Paris"}}`,
				wantArg: `{"city":"Paris"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body := `{"model":"route","max_tokens":32,"messages":[` +
					`{"role":"user","content":"weather"},` +
					`{"role":"assistant","content":[` + tc.block + `]}` +
					`]}`
				fields, err := object(json.RawMessage(body))
				if err != nil {
					t.Fatal(err)
				}
				gen, err := decodeGeneration(wire.Anthropic, fields)
				if tc.wantArg == "" {
					var refusal *wire.RequestError
					if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != "/messages/1/content/0/input" {
						t.Fatalf("want request error at /messages/1/content/0/input, got %#v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(gen.Messages) != 2 || len(gen.Messages[1].Calls) != 1 || gen.Messages[1].Calls[0].Arguments != tc.wantArg {
					t.Fatalf("got calls %+v, want arguments %q", gen.Messages[1].Calls, tc.wantArg)
				}
			})
		}
	})

	t.Run("cross-provider encode to anthropic enforces object arguments", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			arguments string
			wantInput string
		}{
			{
				name:      "empty arguments normalize to empty object",
				arguments: "",
				wantInput: `{}`,
			},
			{
				name:      "whitespace arguments normalize to empty object",
				arguments: "   ",
				wantInput: `{}`,
			},
			{
				name:      "valid object arguments",
				arguments: `{"city":"Paris"}`,
				wantInput: `{"city":"Paris"}`,
			},
			{
				name:      "null arguments rejected",
				arguments: `null`,
			},
			{
				name:      "array arguments rejected",
				arguments: `[1,2]`,
			},
			{
				name:      "string arguments rejected",
				arguments: `"hello"`,
			},
			{
				name:      "number arguments rejected",
				arguments: `42`,
			},
			{
				name:      "boolean arguments rejected",
				arguments: `true`,
			},
			{
				name:      "invalid json arguments rejected",
				arguments: `{bad`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				encodedArgs, err := json.Marshal(tc.arguments)
				if err != nil {
					t.Fatal(err)
				}
				body := `{"model":"route","messages":[` +
					`{"role":"user","content":"weather"},` +
					`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":` + string(encodedArgs) + `}}]},` +
					`{"role":"tool","tool_call_id":"call_1","content":"sunny"}` +
					`]}`
				req, err := Parse(wire.Chat, []byte(body), "")
				if err != nil {
					t.Fatal(err)
				}
				encoded, _, err := EncodeTarget(req, wire.Anthropic, "anthropic", "anthropic", "served", nil)
				if tc.wantInput == "" {
					var refusal *wire.RequestError
					if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != "tool arguments" {
						t.Fatalf("want unsupported_parameter for tool arguments, got %#v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				doc, err := oif.ParseJSON(encoded, oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				got, ok := doc.Lookup("/messages/1/content/0/input")
				if !ok {
					t.Fatalf("missing tool_use input in %s", encoded)
				}
				requireMediaPart(t, got.Bytes(), tc.wantInput)
			})
		}
	})
}

func TestGeminiPromptFeedbackBlockReason(t *testing.T) {
	t.Parallel()

	const (
		benignSafetyRatings = `{"promptFeedback":{"safetyRatings":[{"category":"HARM_CATEGORY_DANGEROUS_CONTENT","probability":"NEGLIGIBLE"}]}}`
		unspecifiedBlock    = `{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}`
		emptyBlock          = `{"promptFeedback":{"blockReason":""}}`
		nullFeedback        = `{"promptFeedback":null}`
		nonObjectFeedback   = `{"promptFeedback":[]}`
		nonStringReason     = `{"promptFeedback":{"blockReason":123}}`
		safetyBlock         = `{"promptFeedback":{"blockReason":"SAFETY"}}`
	)

	t.Run("streaming benign promptFeedback preserves earlier finish reason", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			candidate  string
			trailing   string
			wantFinish string
		}{
			{
				name:       "stop followed by safetyRatings only",
				candidate:  `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}]}`,
				trailing:   benignSafetyRatings,
				wantFinish: "stop",
			},
			{
				name:       "tool_calls followed by safetyRatings only",
				candidate:  `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"city":"Oslo"}}}]},"finishReason":"STOP"}]}`,
				trailing:   benignSafetyRatings,
				wantFinish: "tool_calls",
			},
			{
				name:       "stop followed by BLOCK_REASON_UNSPECIFIED",
				candidate:  `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}]}`,
				trailing:   unspecifiedBlock,
				wantFinish: "stop",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				stream := "data: " + tc.candidate + "\n\ndata: " + tc.trailing + "\n\n"
				comp, err := streamGeminiEvents(strings.NewReader(stream), 8192, "route", func([]byte) error { return nil }, nil, nil, 1)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if comp.FinishReason != tc.wantFinish {
					t.Fatalf("FinishReason = %q, want %q", comp.FinishReason, tc.wantFinish)
				}
			})
		}
	})

	t.Run("streaming benign promptFeedback does not bypass expectedCandidates check", func(t *testing.T) {
		t.Parallel()
		stream := `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}]}` + "\n\n" +
			"data: " + benignSafetyRatings + "\n\n"
		_, err := streamGeminiEvents(strings.NewReader(stream), 8192, "route", func([]byte) error { return nil }, nil, nil, 2)
		var protoErr *wire.ProtocolError
		if !errors.As(err, &protoErr) || protoErr.Detail != "stream ended before all requested candidates" {
			t.Fatalf("want stream ended before all requested candidates, got %#v", err)
		}
	})

	t.Run("streaming only benign promptFeedback fails with empty Gemini stream", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			chunk string
		}{
			{"safetyRatings only", benignSafetyRatings},
			{"BLOCK_REASON_UNSPECIFIED", unspecifiedBlock},
			{"empty blockReason", emptyBlock},
			{"null promptFeedback", nullFeedback},
			{"non-object promptFeedback", nonObjectFeedback},
			{"non-string blockReason", nonStringReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				stream := "data: " + tc.chunk + "\n\n"
				_, err := streamGeminiEvents(strings.NewReader(stream), 8192, "route", func([]byte) error { return nil }, nil, nil, 1)
				var protoErr *wire.ProtocolError
				if !errors.As(err, &protoErr) || protoErr.Detail != "empty Gemini stream" {
					t.Fatalf("want empty Gemini stream, got %#v", err)
				}
			})
		}
	})

	t.Run("streaming explicit SAFETY block returns content_filter and bypasses expectedCandidates", func(t *testing.T) {
		t.Parallel()
		stream := "data: " + safetyBlock + "\n\n"
		comp, err := streamGeminiEvents(strings.NewReader(stream), 8192, "route", func([]byte) error { return nil }, nil, nil, 2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if comp.FinishReason != "content_filter" {
			t.Fatalf("FinishReason = %q, want content_filter", comp.FinishReason)
		}
	})

	t.Run("unary non-partial rejects benign candidate-less promptFeedback", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
		}{
			{"safetyRatings only", benignSafetyRatings},
			{"BLOCK_REASON_UNSPECIFIED", unspecifiedBlock},
			{"empty blockReason", emptyBlock},
			{"null promptFeedback", nullFeedback},
			{"non-object promptFeedback", nonObjectFeedback},
			{"non-string blockReason", nonStringReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc, err := oif.ParseJSON([]byte(tc.body), oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				_, err = decodeGeminiDoc(doc, "route", wire.Gemini, false)
				var protoErr *wire.ProtocolError
				if !errors.As(err, &protoErr) || protoErr.Detail != "generation has no candidates" {
					t.Fatalf("want generation has no candidates, got %#v", err)
				}
			})
		}
	})

	t.Run("unary partial leaves FinishReason empty for benign candidate-less promptFeedback", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
		}{
			{"safetyRatings only", benignSafetyRatings},
			{"BLOCK_REASON_UNSPECIFIED", unspecifiedBlock},
			{"empty blockReason", emptyBlock},
			{"null promptFeedback", nullFeedback},
			{"non-object promptFeedback", nonObjectFeedback},
			{"non-string blockReason", nonStringReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc, err := oif.ParseJSON([]byte(tc.body), oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				comp, err := decodeGeminiDoc(doc, "route", wire.Gemini, true)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if comp.FinishReason != "" {
					t.Fatalf("FinishReason = %q, want empty", comp.FinishReason)
				}
			})
		}
	})

	t.Run("unary explicit SAFETY block returns content_filter", func(t *testing.T) {
		t.Parallel()
		for _, partial := range []bool{false, true} {
			doc, err := oif.ParseJSON([]byte(safetyBlock), oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			comp, err := decodeGeminiDoc(doc, "route", wire.Gemini, partial)
			if err != nil {
				t.Fatalf("partial=%v unexpected error: %v", partial, err)
			}
			if comp.FinishReason != "content_filter" {
				t.Fatalf("partial=%v FinishReason = %q, want content_filter", partial, comp.FinishReason)
			}
		}
	})
}

func TestAnthropicMessageNormalization(t *testing.T) {
	t.Parallel()

	assertUnsupportedParam := func(t *testing.T, err error, wantParam string) {
		t.Helper()
		var refusal *wire.RequestError
		if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != wantParam {
			t.Fatalf("want unsupported_parameter for %q, got %#v", wantParam, err)
		}
	}

	t.Run("merges consecutive user and assistant turns", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages: []Message{
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "first"}}},
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "second"}}},
				{Role: "assistant", Parts: []Part{{Kind: PartText, Text: "thinking"}}},
				{Role: "assistant", Calls: []wire.ToolCall{{ID: "call_1", Name: "lookup", Arguments: `{"q":"x"}`}}},
			},
		}
		for _, count := range []bool{false, true} {
			encoded, err := encodeAnthropicGeneration(gen, "served", count)
			if err != nil {
				t.Fatalf("count=%v unexpected error: %v", count, err)
			}
			requireMediaPart(t, encoded["messages"], `[
				{"role":"user","content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]},
				{"role":"assistant","content":[{"type":"text","text":"thinking"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"q":"x"}}]}
			]`)
		}
	})

	t.Run("merges system-separated tool turns and hoists system text", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages: []Message{
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "run"}}},
				{Role: "assistant", Calls: []wire.ToolCall{
					{ID: "call_1", Name: "read", Arguments: `{}`},
					{ID: "call_2", Name: "stat", Arguments: `{}`},
				}},
				{Role: "tool", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: "alpha"}}},
				{Role: "system", Parts: []Part{{Kind: PartText, Text: "stay concise"}}},
				{Role: "tool", ToolID: "call_2", Parts: []Part{{Kind: PartText, Text: "beta"}}},
				{Role: "developer", Parts: []Part{{Kind: PartText, Text: "use json"}}},
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "summarize"}}},
			},
		}
		encoded, err := encodeAnthropicGeneration(gen, "served", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		requireMediaPart(t, encoded["system"], `[
			{"type":"text","text":"stay concise"},
			{"type":"text","text":"use json"}
		]`)
		requireMediaPart(t, encoded["messages"], `[
			{"role":"user","content":[{"type":"text","text":"run"}]},
			{"role":"assistant","content":[
				{"type":"tool_use","id":"call_1","name":"read","input":{}},
				{"type":"tool_use","id":"call_2","name":"stat","input":{}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"alpha"}]},
				{"type":"tool_result","tool_use_id":"call_2","content":[{"type":"text","text":"beta"}]},
				{"type":"text","text":"summarize"}
			]}
		]`)
	})

	t.Run("drops empty text turns and merges newly adjacent same-role turns", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages: []Message{
				{Role: "user", Parts: []Part{{Kind: PartText, Text: ""}}},
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "first"}}},
				{Role: "assistant", Parts: []Part{{Kind: PartText, Text: ""}}},
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "second"}}},
				{Role: "assistant", Parts: []Part{{Kind: PartText, Text: "reply"}}},
				{Role: "user", Parts: []Part{{Kind: PartText, Text: ""}}},
				{Role: "assistant", Parts: []Part{{Kind: PartText, Text: "more"}}},
			},
		}
		encoded, err := encodeAnthropicGeneration(gen, "served", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		requireMediaPart(t, encoded["messages"], `[
			{"role":"user","content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]},
			{"role":"assistant","content":[{"type":"text","text":"reply"},{"type":"text","text":"more"}]}
		]`)
	})

	t.Run("preserves empty tool results", func(t *testing.T) {
		t.Parallel()
		gen := &Generation{
			Messages: []Message{
				{Role: "user", Parts: []Part{{Kind: PartText, Text: "run"}}},
				{Role: "assistant", Calls: []wire.ToolCall{{ID: "call_1", Name: "noop", Arguments: `{}`}}},
				{Role: "tool", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: ""}}},
				{Role: "tool", ToolID: "call_2", ToolError: true},
			},
		}
		encoded, err := encodeAnthropicGeneration(gen, "served", false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		requireMediaPart(t, encoded["messages"], `[
			{"role":"user","content":[{"type":"text","text":"run"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"noop","input":{}}]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"call_1"},
				{"type":"tool_result","tool_use_id":"call_2","is_error":true}
			]}
		]`)
	})

	t.Run("cross-protocol chat translation merges consecutive turns and drops empty turns", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"model":"route","messages":[` +
			`{"role":"user","content":"one"},` +
			`{"role":"assistant","content":""},` +
			`{"role":"user","content":"two"},` +
			`{"role":"assistant","content":"part a"},` +
			`{"role":"system","content":"be brief"},` +
			`{"role":"assistant","content":"part b"}` +
			`]}`)
		req, err := Parse(wire.Chat, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(req, wire.Anthropic, "anthropic", "anthropic", "served", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		doc, err := oif.ParseJSON(encoded, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		msgs, ok := doc.Lookup("/messages")
		if !ok {
			t.Fatalf("missing /messages in %s", encoded)
		}
		requireMediaPart(t, msgs.Bytes(), `[
			{"role":"user","content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]},
			{"role":"assistant","content":[{"type":"text","text":"part a"},{"type":"text","text":"part b"}]}
		]`)
		sys, ok := doc.Lookup("/system")
		if !ok {
			t.Fatalf("missing /system in %s", encoded)
		}
		requireMediaPart(t, sys.Bytes(), `[{"type":"text","text":"be brief"}]`)
	})

	t.Run("rejects invalid roles and tool metadata", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			messages  []Message
			wantParam string
		}{
			{
				name:      "user message with tool ID",
				messages:  []Message{{Role: "user", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
				wantParam: "tool result ID on non-tool message",
			},
			{
				name:      "assistant message with tool ID",
				messages:  []Message{{Role: "assistant", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: "hi"}}}},
				wantParam: "tool result ID on non-tool message",
			},
			{
				name:      "system message with tool ID",
				messages:  []Message{{Role: "system", ToolID: "call_1", Parts: []Part{{Kind: PartText, Text: "sys"}}}},
				wantParam: "tool result ID on non-tool message",
			},
			{
				name: "system message with tool calls",
				messages: []Message{{
					Role:  "system",
					Parts: []Part{{Kind: PartText, Text: "sys"}},
					Calls: []wire.ToolCall{{ID: "call_1", Name: "lookup", Arguments: `{}`}},
				}},
				wantParam: "system tool metadata",
			},
			{
				name: "developer message with tool calls",
				messages: []Message{{
					Role:  "developer",
					Parts: []Part{{Kind: PartText, Text: "dev"}},
					Calls: []wire.ToolCall{{ID: "call_1", Name: "lookup", Arguments: `{}`}},
				}},
				wantParam: "system tool metadata",
			},
			{
				name:      "tool message without tool ID",
				messages:  []Message{{Role: "tool", Parts: []Part{{Kind: PartText, Text: "res"}}}},
				wantParam: "tool result",
			},
			{
				name: "tool message with calls",
				messages: []Message{{
					Role:   "tool",
					ToolID: "call_1",
					Calls:  []wire.ToolCall{{ID: "call_2", Name: "lookup", Arguments: `{}`}},
				}},
				wantParam: "tool result",
			},
			{
				name:      "unknown message role",
				messages:  []Message{{Role: "function", Parts: []Part{{Kind: PartText, Text: "legacy"}}}},
				wantParam: "message role",
			},
			{
				name:      "empty message role",
				messages:  []Message{{Role: "", Parts: []Part{{Kind: PartText, Text: "missing"}}}},
				wantParam: "message role",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, count := range []bool{false, true} {
					_, err := encodeAnthropicGeneration(&Generation{Messages: tc.messages}, "served", count)
					assertUnsupportedParam(t, err, tc.wantParam)
				}
				for _, op := range []string{"generation", "token_count"} {
					_, err := encodeBedrock(&Generation{Messages: tc.messages}, "served", op)
					assertUnsupportedParam(t, err, tc.wantParam)
				}
			})
		}
	})
}

func TestGeminiEmptyPartsAndContentValidation(t *testing.T) {
	t.Parallel()

	requireRequestErrorParam := func(t *testing.T, err error, wantParam string) {
		t.Helper()
		var reqErr *wire.RequestError
		if !errors.As(err, &reqErr) || reqErr.Param != wantParam {
			t.Fatalf("want RequestError for param %q, got %#v", wantParam, err)
		}
	}

	t.Run("mixed empty-text turns drop empty turns on Gemini translation", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"model":"route","messages":[` +
			`{"role":"system","content":"be concise"},` +
			`{"role":"user","content":"one"},` +
			`{"role":"assistant","content":""},` +
			`{"role":"user","content":[{"type":"text","text":""}]},` +
			`{"role":"user","content":"two"}` +
			`]}`)
		req, err := Parse(wire.Chat, body, "")
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := EncodeTarget(req, wire.Gemini, "gemini", "gemini", "gemini-2.5-pro", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		doc, err := oif.ParseJSON(encoded, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		contents, ok := doc.Lookup("/contents")
		if !ok {
			t.Fatalf("missing /contents in %s", encoded)
		}
		requireMediaPart(t, contents.Bytes(), `[
			{"role":"user","parts":[{"text":"one"}]},
			{"role":"user","parts":[{"text":"two"}]}
		]`)
		sys, ok := doc.Lookup("/systemInstruction/parts")
		if !ok {
			t.Fatalf("missing /systemInstruction/parts in %s", encoded)
		}
		requireMediaPart(t, sys.Bytes(), `[{"text":"be concise"}]`)
	})

	t.Run("system-only prompts are rejected for Gemini and GeminiCount", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			source wire.Format
			target wire.Format
			body   string
		}{
			{
				name:   "chat to gemini",
				source: wire.Chat,
				target: wire.Gemini,
				body:   `{"model":"route","messages":[{"role":"system","content":"be concise"}]}`,
			},
			{
				name:   "responses to gemini",
				source: wire.Responses,
				target: wire.Gemini,
				body:   `{"model":"route","input":[{"role":"system","content":"be concise"}]}`,
			},
			{
				name:   "input_tokens to gemini_count",
				source: wire.InputTokens,
				target: wire.GeminiCount,
				body:   `{"model":"route","input":[{"role":"system","content":"be concise"}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req, err := Parse(tc.source, []byte(tc.body), "")
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = EncodeTarget(req, tc.target, "gemini", "gemini", "gemini-2.5-pro", nil)
				requireRequestErrorParam(t, err, "contents")
			})
		}
	})

	t.Run("all-empty-text messages are rejected for Gemini and GeminiCount", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			source wire.Format
			target wire.Format
			body   string
		}{
			{
				name:   "chat to gemini",
				source: wire.Chat,
				target: wire.Gemini,
				body:   `{"model":"route","messages":[{"role":"user","content":""},{"role":"assistant","content":""}]}`,
			},
			{
				name:   "input_tokens to gemini_count",
				source: wire.InputTokens,
				target: wire.GeminiCount,
				body:   `{"model":"route","input":[{"role":"user","content":""}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req, err := Parse(tc.source, []byte(tc.body), "")
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = EncodeTarget(req, tc.target, "gemini", "gemini", "gemini-2.5-pro", nil)
				requireRequestErrorParam(t, err, "contents")
			})
		}
	})

	t.Run("validateProfile checks Gemini, GeminiStream, and wrapped GeminiCount contents and parts", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			family    wire.Format
			fields    Object
			wantParam string
		}{
			{
				name:      "gemini empty contents",
				family:    wire.Gemini,
				fields:    Object{"contents": json.RawMessage(`[]`)},
				wantParam: "contents",
			},
			{
				name:      "gemini stream empty parts",
				family:    wire.GeminiStream,
				fields:    Object{"contents": json.RawMessage(`[{"role":"user","parts":[]}]`)},
				wantParam: "contents.parts",
			},
			{
				name:      "gemini count wrapped empty contents",
				family:    wire.GeminiCount,
				fields:    Object{"generateContentRequest": json.RawMessage(`{"model":"models/gemini-2.5-pro","contents":[]}`)},
				wantParam: "contents",
			},
			{
				name:      "gemini count wrapped empty parts",
				family:    wire.GeminiCount,
				fields:    Object{"generateContentRequest": json.RawMessage(`{"model":"models/gemini-2.5-pro","contents":[{"role":"user","parts":[]}]}`)},
				wantParam: "contents.parts",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := validateProfile("gemini", tc.family, tc.fields)
				requireRequestErrorParam(t, err, tc.wantParam)
			})
		}
	})

	t.Run("WorkflowDefinitions still serializes Gemini tool declarations with no messages", func(t *testing.T) {
		t.Parallel()
		rawTools, err := WorkflowDefinitions(wire.Gemini, []Tool{{
			Name:        "lookup",
			Description: "Look up a city",
			Schema:      json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		requireMediaPart(t, rawTools, `[{"functionDeclarations":[{"name":"lookup","description":"Look up a city","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}]`)
	})
}

func TestAnthropicTemperatureBoundsOnTranslation(t *testing.T) {
	t.Parallel()
	sources := []struct {
		name   string
		family wire.Format
		body   func(temp string) string
		model  string
	}{
		{
			name:   "openai chat",
			family: wire.Chat,
			body: func(temp string) string {
				return fmt.Sprintf(`{"model":"route","max_tokens":32,"temperature":%s,"messages":[{"role":"user","content":"hi"}]}`, temp)
			},
		},
		{
			name:   "openai responses",
			family: wire.Responses,
			body: func(temp string) string {
				return fmt.Sprintf(`{"model":"route","max_output_tokens":32,"temperature":%s,"input":"hi"}`, temp)
			},
		},
		{
			name:   "gemini",
			family: wire.Gemini,
			model:  "route",
			body: func(temp string) string {
				return fmt.Sprintf(`{"generationConfig":{"maxOutputTokens":32,"temperature":%s},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, temp)
			},
		},
	}

	for _, src := range sources {
		for _, tc := range []struct {
			temp    string
			wantErr bool
		}{
			{temp: "0", wantErr: false},
			{temp: "0.0", wantErr: false},
			{temp: "0.5", wantErr: false},
			{temp: "1", wantErr: false},
			{temp: "1.0", wantErr: false},
			{temp: "-0.1", wantErr: true},
			{temp: "1.1", wantErr: true},
			{temp: "2.0", wantErr: true},
		} {
			if src.family == wire.Gemini && tc.temp == "-0.1" {
				// Gemini ingress rejects negative temperature before translation.
				continue
			}
			t.Run(src.name+"/temperature="+tc.temp, func(t *testing.T) {
				t.Parallel()
				req, err := Parse(src.family, []byte(src.body(tc.temp)), src.model)
				if err != nil {
					t.Fatalf("Parse failed: %v", err)
				}
				target, _, err := EncodeTarget(req, wire.Anthropic, "anthropic", "anthropic", "claude-sonnet-4-5", nil)
				if tc.wantErr {
					var refusal *wire.RequestError
					if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != "temperature" {
						t.Fatalf("want unsupported_parameter for temperature, got %#v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected EncodeTarget error: %v", err)
				}
				doc, err := oif.ParseJSON(target, oif.Limits{})
				if err != nil {
					t.Fatalf("oif.ParseJSON failed: %v", err)
				}
				got, ok := doc.Lookup("/temperature")
				if !ok || got.Raw() != tc.temp {
					t.Fatalf("want temperature %s in %s, got %q (ok=%v)", tc.temp, target, got.Raw(), ok)
				}
			})
		}
	}

	t.Run("encodeAnthropicGeneration trims whitespace and rejects non-numeric temperature", func(t *testing.T) {
		t.Parallel()
		baseMsg := []Message{{Role: "user", Parts: []Part{{Kind: "text", Text: "hi"}}}}

		encoded, err := encodeAnthropicGeneration(&Generation{
			Messages:   baseMsg,
			Parameters: Object{"temperature": json.RawMessage("  1.0 \n")},
		}, "claude-sonnet-4-5", false)
		if err != nil {
			t.Fatalf("unexpected error for whitespace-padded temperature: %v", err)
		}
		if got := strings.TrimSpace(string(encoded["temperature"])); got != "1.0" {
			t.Fatalf("want temperature 1.0, got %q", got)
		}

		for _, rawTemp := range []string{`"0.5"`, `NaN`, `-0.01`, `1.01`} {
			_, err := encodeAnthropicGeneration(&Generation{
				Messages:   baseMsg,
				Parameters: Object{"temperature": json.RawMessage(rawTemp)},
			}, "claude-sonnet-4-5", false)
			var refusal *wire.RequestError
			if !errors.As(err, &refusal) || refusal.Code != "unsupported_parameter" || refusal.Param != "temperature" {
				t.Fatalf("rawTemp=%s: want unsupported_parameter for temperature, got %#v", rawTemp, err)
			}
		}

		// Token counting skips anthropicParams and does not send temperature.
		countEncoded, err := encodeAnthropicGeneration(&Generation{
			Messages:   baseMsg,
			Parameters: Object{"temperature": json.RawMessage("2.0")},
		}, "claude-sonnet-4-5", true)
		if err != nil {
			t.Fatalf("unexpected error for count=true: %v", err)
		}
		if _, exists := countEncoded["temperature"]; exists {
			t.Fatalf("count=true should not include temperature: %v", countEncoded)
		}
	})
}
