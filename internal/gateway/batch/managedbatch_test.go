package batch

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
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
	"github.com/tyk-swe/olp/internal/routing"
)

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
	manifest, err := TranslateLines(writer, strings.NewReader(input), testDigest, target)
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
