package codewire_test

import (
	"bytes"
	"testing"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func TestRewriteRequestResponseAndEventModels(t *testing.T) {
	reqBody := []byte(`{"model":"team-alias","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	rewritten, err := codewire.RewriteRequestModel(reqBody, "team-alias", "gpt-5.4")
	if err != nil || !bytes.Contains(rewritten, []byte(`"model":"gpt-5.4"`)) {
		t.Fatalf("RewriteRequestModel = %s, %v", rewritten, err)
	}
	unchanged, err := codewire.RewriteRequestModel(reqBody, "other-model", "gpt-5.4")
	if err != nil || !bytes.Equal(unchanged, reqBody) {
		t.Fatalf("non-matching RewriteRequestModel = %s, %v", unchanged, err)
	}

	respBody := []byte(`{"id":"1","model":"gpt-5.4"}`)
	restored, err := codewire.RewriteResponseModel(respBody, "gpt-5.4", "team-alias")
	if err != nil || !bytes.Contains(restored, []byte(`"model":"team-alias"`)) {
		t.Fatalf("RewriteResponseModel = %s, %v", restored, err)
	}

	msgEvent := []byte(`{"type":"message_start","message":{"id":"m1","model":"claude-sonnet-4-6"}}`)
	gotMsg, err := codewire.RewriteEventModel(msgEvent, codemode.ProtocolMessages, "claude-sonnet-4-6", "team-alias")
	if err != nil || !bytes.Contains(gotMsg, []byte(`"model":"team-alias"`)) {
		t.Fatalf("RewriteEventModel(messages) = %s, %v", gotMsg, err)
	}

	respEvent := []byte(`{"type":"response.created","response":{"id":"r1","model":"gpt-5.4"}}`)
	gotResp, err := codewire.RewriteEventModel(respEvent, codemode.ProtocolResponses, "gpt-5.4", "team-alias")
	if err != nil || !bytes.Contains(gotResp, []byte(`"model":"team-alias"`)) {
		t.Fatalf("RewriteEventModel(responses) = %s, %v", gotResp, err)
	}

	chatRaw := []byte("data: {\"id\":\"c1\",\"model\":\"glm-5.4\"}\n\n")
	decoder := sse.NewRawDecoder(bytes.NewReader(chatRaw), 1024)
	frame, err := decoder.Next()
	if err != nil {
		t.Fatalf("RawDecoder.Next = %v", err)
	}
	gotFrame, err := codewire.RewriteEventFrame(frame, codemode.ProtocolChat, "glm-5.4", "team-alias")
	if err != nil || !bytes.Contains(gotFrame, []byte(`"model":"team-alias"`)) {
		t.Fatalf("RewriteEventFrame(chat) = %s, %v", gotFrame, err)
	}
}
