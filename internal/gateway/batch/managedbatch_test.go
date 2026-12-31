package batch

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/routing"
)

type batchLine struct {
	CustomID string          `json:"custom_id"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

func testDigest(value string) ([]byte, bool) {
	sum := sha256.Sum256([]byte(value))
	return sum[:], true
}

func testTarget(adapter connectors.BatchAdapter) LineTarget {
	return LineTarget{
		Provider: routing.Provider{
			Identity: config.Identity[string]{
				Kind:            connectors.KindOpenAI,
				ProfileID:       "openai-chat",
				ProfileRevision: connectors.ProfileRevision,
				Endpoint:        "https://api.openai.com/v1",
				AuthMode:        connectors.AuthAPIKey,
			},
		},
		Model:   "gpt-4o",
		Route:   &routing.Route{Slug: "chat-route"},
		Adapter: adapter,
	}
}

// translateLines drives LineTranslator over a whole JSONL stream.
func translateLines(writer *io.PipeWriter, input io.Reader, digest func(string) ([]byte, bool), target LineTarget) (Manifest, error) {
	fail := func(err error) (Manifest, error) {
		_ = writer.CloseWithError(err)
		return Manifest{}, err
	}
	defer func() { _ = writer.Close() }()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), LineLimit+2)
	translator := NewLineTranslator(digest, target)
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		if len(scanner.Bytes()) > LineLimit {
			return fail(BatchLineBoundsError(lineNumber))
		}
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		document, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true, MaxBytes: LineLimit})
		if err != nil || document.Root().Kind() != oif.Object {
			return fail(BatchLineNotObjectError(lineNumber))
		}
		encoded, _, err := translator.TranslateDocument(document, lineNumber)
		if err != nil {
			return fail(err)
		}
		if _, err := writer.Write(append(encoded, '\n')); err != nil {
			return fail(err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fail(BatchLineBoundsError(translator.count + 1))
	}
	manifest, err := translator.Manifest()
	if err != nil {
		return fail(err)
	}
	return manifest, nil
}

func translateBatch(t *testing.T, input string, target LineTarget) (Manifest, []byte, error) {
	t.Helper()
	reader, writer := io.Pipe()
	type result struct {
		output []byte
		err    error
	}
	done := make(chan result)
	go func() {
		output, err := io.ReadAll(reader)
		done <- result{output, err}
	}()
	manifest, err := translateLines(writer, strings.NewReader(input), testDigest, target)
	read := <-done
	if err == nil && read.err != nil {
		t.Fatal(read.err)
	}
	return manifest, read.output, err
}

func FuzzBatchTranslation(f *testing.F) {
	f.Add("雪\"\\", "hello\n世界", byte(0), byte(0), false, false)
	f.Add("a\tb", "x\r\n\"\\", byte(0), byte(1), true, true)
	f.Add("dup", "one", byte(1), byte(1), false, true)
	f.Add("mix", "two", byte(2), byte(0), true, false)

	f.Fuzz(func(t *testing.T, id, text string, mode, size byte, crlf, finalNewline bool) {
		const endpoint = "/v1/chat/completions"
		target := testTarget(connectors.BatchOpenAI)
		prefix := strings.ToValidUTF8(id[:min(len(id), 32)], "\uFFFD")
		message := strings.ToValidUTF8(text[:min(len(text), 256)], "\uFFFD")
		count := 2 + int(size%2)
		customID := func(i int) string { return fmt.Sprintf("%s-%d", prefix, i) }
		content := func(i int) string { return fmt.Sprintf("%d %s", i, message) }
		route := mustJSON(target.Route.Slug)
		chat := func(id string, value string) string {
			body := fmt.Sprintf(`{"model":%s,"messages":[{"role":"user","content":%s}]}`, route, mustJSON(value))
			return string(mustJSON(batchLine{id, "POST", endpoint, json.RawMessage(body)}))
		}
		rows := make([]string, count)
		for i := range count {
			switch {
			case i == count-1 && mode%3 == 1:
				rows[i] = chat(customID(0), content(i))
			case i == count-1 && mode%3 == 2:
				body := fmt.Sprintf(`{"model":%s,"input":%s}`, route, mustJSON(content(i)))
				rows[i] = string(mustJSON(batchLine{customID(i), "POST", "/v1/embeddings", json.RawMessage(body)}))
			default:
				rows[i] = chat(customID(i), content(i))
			}
		}

		newline := "\n"
		if crlf {
			newline = "\r\n"
		}
		padding := " \t" + newline
		input := padding + strings.Join(rows, newline+padding)
		if finalNewline {
			input += newline
		}
		manifest, output, err := translateBatch(t, input, target)
		baseline, _, baseErr := translateBatch(t, strings.Join(rows, "\n"), target)
		if mode%3 != 0 {
			if err == nil || baseErr == nil {
				t.Fatalf("accepted invalid mode %d, padded error %v, baseline error %v", mode%3, err, baseErr)
			}
			return
		}
		if err != nil || baseErr != nil || manifest != baseline || manifest.Endpoint != endpoint || manifest.LineCount != count || manifest.ManifestDigest == "" {
			t.Fatalf("padded (%+v, %v), baseline (%+v, %v)", manifest, err, baseline, baseErr)
		}
		lines := bytes.Split(bytes.TrimSuffix(output, []byte("\n")), []byte("\n"))
		if len(lines) != count {
			t.Fatalf("got %d output lines, want %d", len(lines), count)
		}
		model := target.Provider.Connector().Model(target.Model)
		for i, line := range lines {
			var row struct {
				CustomID string `json:"custom_id"`
				URL      string
				Body     struct {
					Model    string
					Messages []struct{ Content string }
				}
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			if row.CustomID != customID(i) || row.URL != endpoint || row.Body.Model != model || len(row.Body.Messages) != 1 || row.Body.Messages[0].Content != content(i) {
				t.Fatalf("unexpected row %d: %s", i, line)
			}
		}
	})
}

func TestRequestBodyProducesAdapterSpecificPayloads(t *testing.T) {
	t.Parallel()
	source, err := oif.ParseJSON([]byte(`{"metadata":{"owner":"team-a"},"completion_window":"24h"}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Endpoint: "/v1/chat/completions", LineOperation: wire.LineGeneration, LineCount: 2, ManifestDigest: "abc"}

	openAIBody, failure := RequestBody(source, connectors.BatchOpenAI, "/v1/chat/completions", Window{Label: "24h", Length: 24 * time.Hour}, "file-up-1", "gpt-4o", manifest, uuid.New())
	if failure != nil {
		t.Fatalf("RequestBody OpenAI failed: %v", failure)
	}
	var openAI map[string]any
	if err := json.Unmarshal(openAIBody, &openAI); err != nil {
		t.Fatal(err)
	}
	if openAI["endpoint"] != "/v1/chat/completions" || openAI["model"] != "gpt-4o" {
		t.Fatalf("OpenAI request body = %v", openAI)
	}

	togetherBody, failure := RequestBody(source, connectors.BatchTogether, "/v1/chat/completions", Window{Label: "24h", Length: 24 * time.Hour}, "file-up-1", "gpt-4o", manifest, uuid.New())
	if failure != nil {
		t.Fatalf("RequestBody Together failed: %v", failure)
	}
	var together map[string]any
	if err := json.Unmarshal(togetherBody, &together); err != nil {
		t.Fatal(err)
	}
	if together["input_file_id"] != "file-up-1" || together["completion_window"] != "24h" {
		t.Fatalf("Together request body = %v", together)
	}

	geminiBody, failure := RequestBody(source, connectors.BatchGeminiManaged, "/v1/chat/completions", Window{Label: "24h", Length: 24 * time.Hour}, "files/up-1", "gemini-2.5-pro", manifest, uuid.MustParse("11111111-1111-1111-1111-111111111111"))
	if failure != nil {
		t.Fatalf("RequestBody Gemini failed: %v", failure)
	}
	var gemini map[string]any
	if err := json.Unmarshal(geminiBody, &gemini); err != nil {
		t.Fatal(err)
	}
	batch, ok := gemini["batch"].(map[string]any)
	if !ok {
		t.Fatalf("Gemini batch field is %T, want object", gemini["batch"])
	}
	if batch["display_name"] != "olp-11111111111111111111111111111111" {
		t.Fatalf("Gemini display_name = %v", batch["display_name"])
	}
	inputConfig, ok := batch["input_config"].(map[string]any)
	if !ok {
		t.Fatalf("Gemini input_config field is %T, want object", batch["input_config"])
	}
	if inputConfig["file_name"] != "files/up-1" {
		t.Fatalf("Gemini file_name = %v", inputConfig["file_name"])
	}
}

func TestTranslateLinesAdaptersAndModelStripping(t *testing.T) {
	t.Parallel()

	t.Run("openai binds route slug and preserves upstream model", func(t *testing.T) {
		t.Parallel()
		target := testTargetForAdapter(connectors.BatchOpenAI)
		input := strings.Join([]string{
			`{"custom_id":"r1","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[{"role":"user","content":"one"}]}}`,
			`{"custom_id":"r2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"two"}]}}`,
		}, "\n") + "\n"
		manifest, output, err := translateBatch(t, input, target)
		if err != nil {
			t.Fatalf("TranslateLines failed: %v", err)
		}
		if manifest.Adapter != connectors.BatchOpenAI || manifest.Endpoint != "/v1/chat/completions" || manifest.LineCount != 2 || manifest.LineOperation != wire.LineGeneration {
			t.Fatalf("unexpected manifest: %+v", manifest)
		}
		lines := bytes.Split(bytes.TrimSuffix(output, []byte("\n")), []byte("\n"))
		if len(lines) != 2 {
			t.Fatalf("got %d lines, want 2", len(lines))
		}
		for i, line := range lines {
			var row struct {
				CustomID string `json:"custom_id"`
				Body     struct {
					Model string `json:"model"`
				} `json:"body"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			if row.Body.Model != "gpt-4o" {
				t.Fatalf("line %d model = %q, want gpt-4o", i, row.Body.Model)
			}
		}
	})

	t.Run("together translates lines and reuses cached defaults", func(t *testing.T) {
		t.Parallel()
		target := testTargetForAdapter(connectors.BatchTogether)
		target.Provider.OperationDefaults = map[string]connectors.DefaultSet{
			"generation": {
				Dialect: "openai-chat",
				Values:  map[string]json.RawMessage{"max_tokens": json.RawMessage(`128`)},
			},
		}
		input := strings.Join([]string{
			`{"custom_id":"t1","method":"POST","url":"/v1/chat/completions","body":{"model":"together-route","messages":[{"role":"user","content":"first"}]}}`,
			`{"custom_id":"t2","method":"POST","url":"/v1/chat/completions","body":{"model":"meta-llama/Llama-3.3-70B-Instruct-Turbo","messages":[{"role":"user","content":"second"}]}}`,
		}, "\n") + "\n"
		manifest, output, err := translateBatch(t, input, target)
		if err != nil {
			t.Fatalf("TranslateLines failed: %v", err)
		}
		if manifest.Adapter != connectors.BatchTogether || manifest.LineCount != 2 {
			t.Fatalf("unexpected manifest: %+v", manifest)
		}
		lines := bytes.Split(bytes.TrimSuffix(output, []byte("\n")), []byte("\n"))
		for i, line := range lines {
			var row struct {
				CustomID string         `json:"custom_id"`
				Body     map[string]any `json:"body"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			if row.Body["model"] != target.Model {
				t.Fatalf("line %d body.model = %v, want %q", i, row.Body["model"], target.Model)
			}
			if row.Body["max_tokens"] != float64(128) {
				t.Fatalf("line %d body.max_tokens = %v, want 128", i, row.Body["max_tokens"])
			}
		}
	})

	t.Run("mistral strips model from chat and embeddings bodies", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			endpoint string
			body     string
		}{
			{"chat", "/v1/chat/completions", `{"model":"mistral-route","messages":[{"role":"user","content":"hi"}]}`},
			{"embeddings", "/v1/embeddings", `{"model":"mistral-route","input":"hello"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				target := testTargetForAdapter(connectors.BatchMistral)
				input := fmt.Sprintf(`{"custom_id":"m1","method":"POST","url":%q,"body":%s}`+"\n"+
					`{"custom_id":"m2","method":"POST","url":%q,"body":%s}`+"\n", tc.endpoint, tc.body, tc.endpoint, tc.body)
				manifest, output, err := translateBatch(t, input, target)
				if err != nil {
					t.Fatalf("TranslateLines failed: %v", err)
				}
				if manifest.Endpoint != tc.endpoint || manifest.LineCount != 2 {
					t.Fatalf("unexpected manifest: %+v", manifest)
				}
				lines := bytes.Split(bytes.TrimSuffix(output, []byte("\n")), []byte("\n"))
				for i, line := range lines {
					var row struct {
						CustomID string         `json:"custom_id"`
						Body     map[string]any `json:"body"`
					}
					if err := json.Unmarshal(line, &row); err != nil {
						t.Fatal(err)
					}
					if _, hasModel := row.Body["model"]; hasModel {
						t.Fatalf("line %d unexpectedly retained model field: %s", i, line)
					}
				}
			})
		}
	})

	t.Run("gemini managed encodes key and request without model", func(t *testing.T) {
		t.Parallel()
		target := testTargetForAdapter(connectors.BatchGeminiManaged)
		input := strings.Join([]string{
			`{"custom_id":"g1","method":"POST","url":"/v1/chat/completions","body":{"model":"gemini-route","messages":[{"role":"user","content":"hello"}]}}`,
			`{"custom_id":"g2","method":"POST","url":"/v1/chat/completions","body":{"model":"gemini-2.5-pro","messages":[{"role":"user","content":"world"}]}}`,
		}, "\n") + "\n"
		manifest, output, err := translateBatch(t, input, target)
		if err != nil {
			t.Fatalf("TranslateLines failed: %v", err)
		}
		if manifest.Adapter != connectors.BatchGeminiManaged || manifest.LineCount != 2 {
			t.Fatalf("unexpected manifest: %+v", manifest)
		}
		lines := bytes.Split(bytes.TrimSuffix(output, []byte("\n")), []byte("\n"))
		for i, line := range lines {
			var row struct {
				Key     string         `json:"key"`
				Request map[string]any `json:"request"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			wantKey := fmt.Sprintf("g%d", i+1)
			if row.Key != wantKey {
				t.Fatalf("line %d key = %q, want %q", i, row.Key, wantKey)
			}
			if _, hasModel := row.Request["model"]; hasModel {
				t.Fatalf("line %d unexpectedly retained model field: %s", i, line)
			}
			if _, hasContents := row.Request["contents"]; !hasContents {
				t.Fatalf("line %d missing contents in Gemini request: %s", i, line)
			}
		}
	})
}

func TestTranslateLinesValidationErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		adapter connectors.BatchAdapter
		input   string
		wantMsg string
	}{
		{
			name:    "non-object line",
			adapter: connectors.BatchOpenAI,
			input:   `["not","an","object"]` + "\n",
			wantMsg: "Batch file line 1 is not a JSON object.",
		},
		{
			name:    "missing body is unsupported shape",
			adapter: connectors.BatchOpenAI,
			input:   `{"custom_id":"1","method":"POST","url":"/v1/chat/completions"}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported shape.",
		},
		{
			name:    "non-string url is unsupported shape",
			adapter: connectors.BatchOpenAI,
			input:   `{"custom_id":"1","method":"POST","url":123,"body":{"model":"chat-route","messages":[{"role":"user","content":"hi"}]}}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported shape.",
		},
		{
			name:    "missing url is unsupported endpoint",
			adapter: connectors.BatchOpenAI,
			input:   `{"custom_id":"1","method":"POST","body":{"model":"chat-route","messages":[{"role":"user","content":"hi"}]}}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported or mixed endpoint.",
		},
		{
			name:    "null url is unsupported endpoint",
			adapter: connectors.BatchOpenAI,
			input:   `{"custom_id":"1","method":"POST","url":null,"body":{"model":"chat-route","messages":[{"role":"user","content":"hi"}]}}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported or mixed endpoint.",
		},
		{
			name:    "null body is unsupported model",
			adapter: connectors.BatchOpenAI,
			input:   `{"custom_id":"1","method":"POST","url":"/v1/chat/completions","body":null}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported model.",
		},
		{
			name:    "string body is unsupported model",
			adapter: connectors.BatchMistral,
			input:   `{"custom_id":"1","method":"POST","url":"/v1/chat/completions","body":"invalid"}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported model.",
		},
		{
			name:    "array body is unsupported model",
			adapter: connectors.BatchTogether,
			input:   `{"custom_id":"1","method":"POST","url":"/v1/chat/completions","body":[]}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported model.",
		},
		{
			name:    "wrong model is unsupported model",
			adapter: connectors.BatchGeminiManaged,
			input:   `{"custom_id":"1","method":"POST","url":"/v1/chat/completions","body":{"model":"wrong-model","messages":[{"role":"user","content":"hi"}]}}` + "\n",
			wantMsg: "Batch file line 1 has an unsupported model.",
		},
		{
			name:    "mixed endpoints rejected on second line",
			adapter: connectors.BatchMistral,
			input: strings.Join([]string{
				`{"custom_id":"1","method":"POST","url":"/v1/chat/completions","body":{"model":"mistral-route","messages":[{"role":"user","content":"hi"}]}}`,
				`{"custom_id":"2","method":"POST","url":"/v1/embeddings","body":{"model":"mistral-route","input":"hello"}}`,
			}, "\n") + "\n",
			wantMsg: "Batch file line 2 has an unsupported or mixed endpoint.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := testTargetForAdapter(tc.adapter)
			_, _, err := translateBatch(t, tc.input, target)
			if err == nil {
				t.Fatalf("expected error %q, got nil", tc.wantMsg)
			}
			var fe *fault.Error
			if !errors.As(err, &fe) {
				t.Fatalf("expected *fault.Error, got %T: %v", err, err)
			}
			if fe.Message != tc.wantMsg {
				t.Fatalf("error message = %q, want %q", fe.Message, tc.wantMsg)
			}
		})
	}
}

func TestTranslateLinesDuplicateKeys(t *testing.T) {
	t.Parallel()

	for _, adapter := range []connectors.BatchAdapter{
		connectors.BatchOpenAI,
		connectors.BatchTogether,
		connectors.BatchMistral,
		connectors.BatchGeminiManaged,
	} {
		t.Run(string(adapter), func(t *testing.T) {
			t.Parallel()
			target := testTargetForAdapter(adapter)
			input := fmt.Sprintf(
				`{"custom_id":"old","custom_id":"final-id","method":"GET","method":"POST","url":"/v1/invalid","url":"/v1/chat/completions","body":{"model":"wrong"},"body":{"model":"wrong","model":%q,"messages":[{"role":"user","content":"old","content":"kept"}]}}`+"\n",
				target.Route.Slug,
			)
			manifest, output, err := translateBatch(t, input, target)
			if err != nil {
				t.Fatalf("TranslateLines with duplicate keys failed: %v", err)
			}
			if manifest.LineCount != 1 {
				t.Fatalf("LineCount = %d, want 1", manifest.LineCount)
			}
			if !bytes.Contains(output, []byte("final-id")) || !bytes.Contains(output, []byte("kept")) {
				t.Fatalf("translated output did not preserve last-key-wins values: %s", output)
			}
		})
	}
}

func TestGeminiBatchHasFileReference(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"clean contents", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, false},
		{"inline data allowed", `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"eA=="}}]}]}`, false},
		{"fileData fileUri", `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"files/123","mimeType":"image/png"}}]}]}`, true},
		{"snake_case file_data file_uri", `{"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"files/123"}}]}]}`, true},
		{"functionResponse nested fileData", `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fn","parts":[{"fileData":{"fileUri":"files/456"}}]}}]}]}`, true},
		{"systemInstruction fileData", `{"systemInstruction":{"parts":[{"fileData":{"fileUri":"files/789"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"cachedContent", `{"cachedContent":"cachedContents/abc","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"snake_case cached_content", `{"cached_content":"cachedContents/abc","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"null cachedContent", `{"cachedContent":null,"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSONString(tc.raw, oif.Limits{})
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got := GeminiBatchHasFileReference(doc.Root()); got != tc.want {
				t.Errorf("GeminiBatchHasFileReference = %t, want %t", got, tc.want)
			}
		})
	}
}

func testTargetForAdapter(adapter connectors.BatchAdapter) LineTarget {
	switch adapter {
	case connectors.BatchTogether:
		return LineTarget{
			Provider: routing.Provider{
				Identity: config.Identity[string]{
					Kind:            connectors.KindOpenAICompatible,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        "https://api.together.xyz/v1",
					AuthMode:        connectors.AuthAPIKey,
				},
				VendorID: "together",
			},
			Model:   "meta-llama/Llama-3.3-70B-Instruct-Turbo",
			Route:   &routing.Route{Slug: "together-route"},
			Adapter: adapter,
		}
	case connectors.BatchMistral:
		return LineTarget{
			Provider: routing.Provider{
				Identity: config.Identity[string]{
					Kind:            connectors.KindOpenAICompatible,
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        "https://api.mistral.ai/v1",
					AuthMode:        connectors.AuthAPIKey,
				},
				VendorID: "mistral",
			},
			Model:   "mistral-large-latest",
			Route:   &routing.Route{Slug: "mistral-route"},
			Adapter: adapter,
		}
	case connectors.BatchGeminiManaged:
		return LineTarget{
			Provider: routing.Provider{
				Identity: config.Identity[string]{
					Kind:            connectors.KindGemini,
					ProfileID:       "gemini-generation",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        "https://generativelanguage.googleapis.com/v1beta",
					AuthMode:        connectors.AuthAPIKey,
				},
				VendorID: "google",
			},
			Model:   "gemini-2.5-pro",
			Route:   &routing.Route{Slug: "gemini-route"},
			Adapter: adapter,
		}
	default:
		return testTarget(adapter)
	}
}

func BenchmarkTranslateLines(b *testing.B) {
	const lineCount = 10000
	adapters := []struct {
		name    string
		adapter connectors.BatchAdapter
	}{
		{"openai", connectors.BatchOpenAI},
		{"together", connectors.BatchTogether},
		{"mistral", connectors.BatchMistral},
		{"gemini_managed", connectors.BatchGeminiManaged},
	}
	for _, tc := range adapters {
		b.Run(tc.name, func(b *testing.B) {
			target := testTargetForAdapter(tc.adapter)
			var buf strings.Builder
			buf.Grow(lineCount * 260)
			for i := range lineCount {
				fmt.Fprintf(&buf, `{"custom_id":"req-%05d","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[{"role":"system","content":"You are a concise assistant."},{"role":"user","content":"Summarize batch item %05d in one short sentence."}],"temperature":0.2}}`+"\n", i, target.Route.Slug, i)
			}
			payload := buf.String()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				reader, writer := io.Pipe()
				done := make(chan error, 1)
				go func() {
					_, err := io.Copy(io.Discard, reader)
					done <- err
				}()
				if _, err := translateLines(writer, strings.NewReader(payload), testDigest, target); err != nil {
					b.Fatal(err)
				}
				if err := <-done; err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestLineTranslatorTranslateDocument(t *testing.T) {
	t.Parallel()
	parse := func(line string) oif.Document {
		t.Helper()
		doc, err := oif.ParseJSON([]byte(line), oif.Limits{AllowDuplicateKeys: true, MaxBytes: LineLimit})
		if err != nil {
			t.Fatalf("ParseJSON failed: %v", err)
		}
		return doc
	}

	t.Run("openai matching model reports changed=false and alias reports changed=true", func(t *testing.T) {
		t.Parallel()
		target := testTargetForAdapter(connectors.BatchOpenAI)
		tr := NewLineTranslator(testDigest, target)

		sameModel := fmt.Sprintf(`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[{"role":"user","content":"hi"}]}}`, target.Model)
		encoded, changed, err := tr.TranslateDocument(parse(sameModel), 1)
		if err != nil {
			t.Fatalf("TranslateDocument line 1 failed: %v", err)
		}
		if changed {
			t.Fatalf("expected changed=false when body.model already matches upstream model")
		}
		if string(encoded) != sameModel {
			t.Fatalf("encoded = %s, want %s", encoded, sameModel)
		}

		aliasModel := fmt.Sprintf(`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[{"role":"user","content":"hi"}]}}`, target.Route.Slug)
		encoded, changed, err = tr.TranslateDocument(parse(aliasModel), 2)
		if err != nil {
			t.Fatalf("TranslateDocument line 2 failed: %v", err)
		}
		if !changed {
			t.Fatalf("expected changed=true when body.model is rewritten from route slug to upstream model")
		}
		if !strings.Contains(string(encoded), fmt.Sprintf(`"model":%q`, target.Model)) {
			t.Fatalf("expected rewritten model %q in %s", target.Model, encoded)
		}

		manifest, err := tr.Manifest()
		if err != nil {
			t.Fatalf("Manifest failed: %v", err)
		}
		if manifest.LineCount != 2 || manifest.Endpoint != "/v1/chat/completions" || manifest.ManifestDigest == "" {
			t.Fatalf("unexpected manifest: %+v", manifest)
		}
	})

	t.Run("duplicate custom_id and mixed endpoint are rejected", func(t *testing.T) {
		t.Parallel()
		target := testTargetForAdapter(connectors.BatchOpenAI)
		tr := NewLineTranslator(testDigest, target)
		line1 := fmt.Sprintf(`{"custom_id":"dup","method":"POST","url":"/v1/chat/completions","body":{"model":%q,"messages":[{"role":"user","content":"hi"}]}}`, target.Model)
		if _, _, err := tr.TranslateDocument(parse(line1), 1); err != nil {
			t.Fatalf("line 1 failed: %v", err)
		}
		if _, _, err := tr.TranslateDocument(parse(line1), 2); err == nil {
			t.Fatal("expected duplicate custom_id error")
		}
		mixed := fmt.Sprintf(`{"custom_id":"other","method":"POST","url":"/v1/embeddings","body":{"model":%q,"input":"hi"}}`, target.Model)
		if _, _, err := tr.TranslateDocument(parse(mixed), 3); err == nil {
			t.Fatal("expected mixed endpoint error")
		}
	})
}
