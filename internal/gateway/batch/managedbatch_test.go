package batch

import (
	"crypto/sha256"
	"encoding/json"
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

func TestTranslateLinesOpenAIBindsModelAndCountsManifest(t *testing.T) {
	t.Parallel()
	input := `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[{"role":"user","content":"hi"}]}}` + "\n" +
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"bye"}]}}` + "\n"

	reader, writer := io.Pipe()
	done := make(chan struct{})
	var manifest Manifest
	var translateErr error
	go func() {
		defer close(done)
		manifest, translateErr = TranslateLines(writer, strings.NewReader(input), testDigest, testTarget(connectors.BatchOpenAI))
	}()
	output, readErr := io.ReadAll(reader)
	<-done
	if readErr != nil {
		t.Fatalf("read translated lines: %v", readErr)
	}
	if translateErr != nil {
		t.Fatalf("TranslateLines failed: %v", translateErr)
	}
	if manifest.LineCount != 2 || manifest.Endpoint != "/v1/chat/completions" || manifest.LineOperation != wire.LineGeneration || manifest.ManifestDigest == "" {
		t.Fatalf("manifest = %+v", manifest)
	}
	if !strings.Contains(string(output), `"model":"gpt-4o"`) || strings.Contains(string(output), `"model":"chat-route"`) {
		t.Fatalf("translated lines did not bind upstream model: %s", output)
	}
}

func TestTranslateLinesRejectsDuplicateIDsMixedEndpointsAndBadModels(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"duplicate custom_id": `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[]}}` + "\n" +
			`{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[]}}` + "\n",
		"mixed endpoints": `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[]}}` + "\n" +
			`{"custom_id":"b","method":"POST","url":"/v1/embeddings","body":{"model":"chat-route","input":"x"}}` + "\n",
		"unsupported model": `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"other-model","messages":[]}}` + "\n",
		"wrong method":      `{"custom_id":"a","method":"GET","url":"/v1/chat/completions","body":{"model":"chat-route","messages":[]}}` + "\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader, writer := io.Pipe()
			done := make(chan struct{})
			var translateErr error
			go func() {
				defer close(done)
				_, translateErr = TranslateLines(writer, strings.NewReader(input), testDigest, testTarget(connectors.BatchOpenAI))
			}()
			_, _ = io.ReadAll(reader)
			<-done
			if translateErr == nil {
				t.Fatalf("TranslateLines accepted invalid input: %s", name)
			}
		})
	}

	t.Run("blank lines extra fields and moderation endpoint accepted", func(t *testing.T) {
		t.Parallel()
		input := strings.Repeat("\n", MaxLines) + `{"custom_id":"m1","method":"POST","url":"/v1/moderations","body":{"model":"chat-route","input":"hi"},"extra":1}` + "\n\n"
		reader, writer := io.Pipe()
		done := make(chan struct{})
		var manifest Manifest
		var translateErr error
		go func() {
			defer close(done)
			manifest, translateErr = TranslateLines(writer, strings.NewReader(input), testDigest, testTarget(connectors.BatchOpenAI))
		}()
		_, _ = io.ReadAll(reader)
		<-done
		if translateErr != nil || manifest.LineCount != 1 || manifest.Endpoint != "/v1/moderations" {
			t.Fatalf("TranslateLines = (%+v, %v), want 1 moderation line", manifest, translateErr)
		}
	})
}

func TestFileMetadataNormalizesTogetherPurposeAndDecodesGeminiEnvelope(t *testing.T) {
	t.Parallel()
	prior := json.RawMessage(`{"upstream_model":"gpt-4o","adapter":"openai"}`)
	togetherResponse := []byte(`{"bytes":1024,"created_at":1700000000,"filename":"input.jsonl","purpose":"batch-input"}`)
	meta, err := FileMetadata(prior, togetherResponse, connectors.BatchTogether, Manifest{Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, "input")
	if err != nil {
		t.Fatalf("FileMetadata Together failed: %v", err)
	}
	var record FileRecord
	if err := json.Unmarshal(meta, &record); err != nil {
		t.Fatal(err)
	}
	if record.ProviderFile.Purpose == nil || *record.ProviderFile.Purpose != "batch" {
		t.Fatalf("Together purpose = %v, want batch", record.ProviderFile.Purpose)
	}

	geminiResponse := []byte(`{"file":{"displayName":"upload.jsonl","name":"files/abc","sizeBytes":"2048","createTime":"2026-01-01T00:00:00Z"}}`)
	geminiMeta, err := FileMetadata(prior, geminiResponse, connectors.BatchGeminiManaged, Manifest{Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, "input")
	if err != nil {
		t.Fatalf("FileMetadata Gemini failed: %v", err)
	}
	var geminiRecord FileRecord
	if err := json.Unmarshal(geminiMeta, &geminiRecord); err != nil {
		t.Fatal(err)
	}
	if geminiRecord.ProviderFile.Bytes == nil || geminiRecord.ProviderFile.Bytes.Int64() == nil || *geminiRecord.ProviderFile.Bytes.Int64() != 2048 {
		t.Fatalf("Gemini bytes = %v", geminiRecord.ProviderFile.Bytes)
	}
	if geminiRecord.ProviderFile.Filename == nil || *geminiRecord.ProviderFile.Filename != "upload.jsonl" {
		t.Fatalf("Gemini filename = %v", geminiRecord.ProviderFile.Filename)
	}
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

func TestGeminiBatchMetadataDecodesStateStatsAndLifecycle(t *testing.T) {
	t.Parallel()
	body := []byte(`{
		"name":"batches/123",
		"state":"BATCH_STATE_SUCCEEDED",
		"metadata":{
			"state":"BATCH_STATE_SUCCEEDED",
			"createTime":"2026-01-01T00:00:00Z",
			"endTime":"2026-01-01T01:00:00Z",
			"batchStats":{"requestCount":"10","successfulRequestCount":"8","failedRequestCount":"2"}
		}
	}`)
	state, err := GeminiBatchMetadata(body, "gemini-2.5-pro", GeminiRecord{})
	if err != nil {
		t.Fatalf("GeminiBatchMetadata failed: %v", err)
	}
	if state.Status != "completed" {
		t.Fatalf("status = %s", state.Status)
	}
	var record GeminiRecord
	if err := json.Unmarshal(state.Metadata, &record); err != nil {
		t.Fatal(err)
	}
	if record.UpstreamModel != "gemini-2.5-pro" || record.RequestCounts == nil || record.RequestCounts.Total == nil || *record.RequestCounts.Total != 10 || *record.RequestCounts.Completed != 8 || *record.RequestCounts.Failed != 2 {
		t.Fatalf("record = %+v", record)
	}
	if record.CreatedAt == nil || record.CompletedAt == nil {
		t.Fatal("timestamps not decoded")
	}

	unknownState := []byte(`{"state":"UNKNOWN_STATE"}`)
	if _, err := GeminiBatchMetadata(unknownState, "gemini-2.5-pro", GeminiRecord{}); err == nil {
		t.Fatal("GeminiBatchMetadata accepted unknown state")
	}
}

func TestTranslateGeminiStreamFiltersRolesAndProjectsLines(t *testing.T) {
	t.Parallel()
	responseLine := `{"key":"req-1","response":{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"one"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}}`
	errorLine := `{"key":"req-2","error":{"code":429,"message":"rate limited"}}`
	input := responseLine + "\n" + errorLine + "\n"

	var output strings.Builder
	if err := TranslateGeminiStream(strings.NewReader(input), &output, "gemini-route", "output"); err != nil {
		t.Fatalf("TranslateGeminiStream output failed: %v", err)
	}
	if !strings.Contains(output.String(), `"custom_id":"req-1"`) || strings.Contains(output.String(), `"custom_id":"req-2"`) {
		t.Fatalf("output role lines = %s", output.String())
	}

	var errorsOut strings.Builder
	if err := TranslateGeminiStream(strings.NewReader(input), &errorsOut, "gemini-route", "error"); err != nil {
		t.Fatalf("TranslateGeminiStream error failed: %v", err)
	}
	if !strings.Contains(errorsOut.String(), `"custom_id":"req-2"`) || !strings.Contains(errorsOut.String(), `"code":"429"`) {
		t.Fatalf("error role lines = %s", errorsOut.String())
	}
}
