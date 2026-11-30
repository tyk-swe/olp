package anthropicstate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/resources"
)

func batchLine(customID, model string) string {
	return `{"custom_id":"` + customID + `","params":{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":10}}`
}

func TestValidateBatchRequestEnforcesEnvelopeIDsModelsAndStreaming(t *testing.T) {
	t.Parallel()
	body := `{"requests":[` + batchLine("a", "claude-route") + `,` + batchLine("b", "claude-route") + `]}`
	bound, fileIDs, customIDs, err := validateBatchRequest([]byte(body), "claude-route", "claude-sonnet-4-6", "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("validateBatchRequest rejected valid batch: %v", err)
	}
	if len(fileIDs) != 0 || len(customIDs) != 2 || customIDs[0] != "a" || customIDs[1] != "b" {
		t.Fatalf("validateBatchRequest = (%v, %v)", fileIDs, customIDs)
	}
	var decoded struct {
		Requests []struct {
			CustomID string `json:"custom_id"`
			Params   struct {
				Model string `json:"model"`
			} `json:"params"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(bound, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Requests) != 2 || decoded.Requests[0].Params.Model != "claude-sonnet-4-6" {
		t.Fatalf("bound batch = %+v", decoded)
	}

	invalidCases := map[string]string{
		"extra top-level field": `{"requests":[` + batchLine("a", "claude-route") + `],"other":1}`,
		"duplicate custom_id":   `{"requests":[` + batchLine("a", "claude-route") + `,` + batchLine("a", "claude-route") + `]}`,
		"invalid custom_id":     `{"requests":[` + batchLine("bad id", "claude-route") + `]}`,
		"stream true":           `{"requests":[{"custom_id":"a","params":{"model":"claude-route","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10}}]}`,
		"mismatched model":      `{"requests":[` + batchLine("a", "other-route") + `]}`,
		"missing params":        `{"requests":[{"custom_id":"a"}]}`,
		"empty requests":        `{"requests":[]}`,
	}
	for name, raw := range invalidCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, _, err := validateBatchRequest([]byte(raw), "claude-route", "claude-sonnet-4-6", "claude-sonnet-4-6"); err == nil {
				t.Fatalf("validateBatchRequest accepted invalid batch: %s", name)
			}
		})
	}
}

func TestFileReferencesRewriteOnlyProtocolOwnedSources(t *testing.T) {
	t.Parallel()
	body := `{
		"system":[{"type":"text","text":"sys"}],
		"messages":[
			{"role":"user","content":[
				{"type":"image","source":{"type":"file","file_id":"file-1"}},
				{"type":"document","source":{"type":"file","file_id":"file-2"}},
				{"type":"tool_result","content":[{"type":"image","source":{"type":"file","file_id":"file-3"}}]},
				{"type":"tool_use","input":{"source":{"type":"file","file_id":"should-not-touch"}}}
			]}
		]
	}`
	refs, err := fileReferences([]byte(body))
	if err != nil {
		t.Fatalf("fileReferences failed: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("fileReferences = %v, want 3 protocol-owned refs", refs)
	}

	replaced, err := replaceFileReferences([]byte(body), map[string]string{
		"file-1": "upstream-1",
		"file-2": "upstream-2",
		"file-3": "upstream-3",
	})
	if err != nil {
		t.Fatalf("replaceFileReferences failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(replaced, &decoded); err != nil {
		t.Fatal(err)
	}
	messages, ok := decoded["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("messages = %T, want non-empty array", decoded["messages"])
	}
	firstMessage, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("first message = %T, want object", messages[0])
	}
	content, ok := firstMessage["content"].([]any)
	if !ok || len(content) < 4 {
		t.Fatalf("content = %T, want at least 4 blocks", firstMessage["content"])
	}
	imageBlock, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("image block = %T, want object", content[0])
	}
	imageSource, ok := imageBlock["source"].(map[string]any)
	if !ok || imageSource["file_id"] != "upstream-1" {
		t.Fatal("image source not rewritten")
	}
	toolBlock, ok := content[3].(map[string]any)
	if !ok {
		t.Fatalf("tool block = %T, want object", content[3])
	}
	toolInput, ok := toolBlock["input"].(map[string]any)
	if !ok {
		t.Fatalf("tool input = %T, want object", toolBlock["input"])
	}
	toolSource, ok := toolInput["source"].(map[string]any)
	if !ok || toolSource["file_id"] != "should-not-touch" {
		t.Fatal("tool input JSON was incorrectly rewritten")
	}

	containerUpload := `{"messages":[{"role":"user","content":[{"type":"container_upload","file_id":"x"}]}]}`
	if _, err := fileReferences([]byte(containerUpload)); err == nil {
		t.Fatal("container_upload file reference accepted")
	}
}

func TestProjectBatchRewritesIdentityAndResultsURL(t *testing.T) {
	t.Parallel()
	upstream := `{"id":"msgbatch_up_1","processing_status":"in_progress","results_url":"https://api.anthropic.com/v1/messages/batches/msgbatch_up_1/results"}`
	view, err := projectBatch([]byte(upstream), "local_batch_1", "https://gateway.example", "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("projectBatch failed: %v", err)
	}
	if view.upstreamID != "msgbatch_up_1" || view.state != "in_progress" {
		t.Fatalf("projectBatch view = %+v", view)
	}
	var projected map[string]any
	if err := json.Unmarshal(view.body, &projected); err != nil {
		t.Fatal(err)
	}
	resultsURL, ok := projected["results_url"].(string)
	if !ok {
		t.Fatalf("results_url = %T, want string", projected["results_url"])
	}
	if projected["id"] != "local_batch_1" || !strings.Contains(resultsURL, "https://gateway.example/anthropic/v1/messages/batches/local_batch_1/results") {
		t.Fatalf("projected batch = %v", projected)
	}
	var metadata map[string]any
	if err := json.Unmarshal(view.metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata["upstream_model"] != "claude-sonnet-4-6" {
		t.Fatalf("metadata upstream_model = %v", metadata["upstream_model"])
	}
}

func TestSameAffinityComparesProviderRevisionTargetSlotAndCredential(t *testing.T) {
	t.Parallel()
	credA := "cred-a"
	credB := "cred-b"
	base := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credA,
	}
	same := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credA,
	}
	if !sameAffinity([]*resources.Resource{base, same}) {
		t.Fatal("sameAffinity rejected identical resources")
	}
	differentCred := &resources.Resource{
		ProviderID: "prov-1", ProviderRevisionID: "rev-1", TargetID: "target-1", SlotID: "slot-1", CredentialID: &credB,
	}
	if sameAffinity([]*resources.Resource{base, differentCred}) {
		t.Fatal("sameAffinity accepted different credentials")
	}
}
