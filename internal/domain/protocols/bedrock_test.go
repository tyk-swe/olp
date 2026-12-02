package protocols

import (
	"bytes"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"testing"
)

func TestBedrockImageFormatsAndRefusals(t *testing.T) {
	for _, format := range []string{"png", "jpeg", "gif", "webp"} {
		t.Run(format, func(t *testing.T) {
			part := Part{Kind: PartImage, MIME: "image/" + format, Data: "aW1hZ2U="}
			body, err := encodeBedrock(&Generation{Messages: []Message{{Role: "user", Parts: []Part{part}}}}, "model", "generation")
			if err != nil || !bytes.Contains(raw(body), []byte(fmt.Sprintf(`"format":%q`, format))) {
				t.Fatalf("image format lost: %s %v", raw(body), err)
			}
		})
	}
	for _, tc := range []struct {
		name, role, mime, url, data, detail string
	}{
		{"remote URL", "user", "image/png", "https://example.com/image.png", "", ""},
		{"image detail", "user", "image/png", "", "aW1hZ2U=", "high"},
		{"unsupported MIME", "user", "image/svg+xml", "", "aW1hZ2U=", ""},
		{"invalid base64", "user", "image/png", "", "invalid!", ""},
		{"system image", "system", "image/png", "", "aW1hZ2U=", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := Message{Role: tc.role, Parts: []Part{{Kind: PartText, Text: "result"}, {Kind: PartImage, MIME: tc.mime, URL: tc.url, Data: tc.data, Detail: tc.detail}}}
			for _, operation := range []string{"generation", "token_count"} {
				if _, err := encodeBedrock(&Generation{Messages: []Message{message}}, "model", operation); err == nil {
					t.Errorf("%s accepted unsupported %s", operation, tc.name)
				}
			}
		})
	}
}

func TestBedrockDocumentRequiresTextInTheSameTurn(t *testing.T) {
	request, err := Parse(wire.Gemini, []byte(`{"contents":[{"role":"user","parts":[{"text":"describe"}]},{"role":"model","parts":[{"text":"send it"}]},{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"eA=="}}]}]}`), "route")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = EncodeTarget(request, wire.Bedrock, "", "", "model", nil)
	requireMediaRefusal(t, err, "/contents/2/parts/0", "document")
}
