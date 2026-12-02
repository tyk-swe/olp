package protocols

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type (
	anthTextPart struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	anthImgURLSource struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	anthImgB64Source struct {
		Data      string `json:"data"`
		MediaType string `json:"media_type"`
		Type      string `json:"type"`
	}
	anthImgPart struct {
		Source any    `json:"source"`
		Type   string `json:"type"`
	}
	gemTextPart struct {
		Text string `json:"text"`
	}
	gemInlineData struct {
		Data     string `json:"data"`
		MIMEType string `json:"mimeType"`
	}
	gemInlinePart struct {
		InlineData gemInlineData `json:"inlineData"`
	}
	gemFileData struct {
		FileURI  string `json:"fileUri"`
		MIMEType string `json:"mimeType"`
	}
	gemFilePart struct {
		FileData gemFileData `json:"fileData"`
	}
)

func encodeParts(message Message, target wire.Format) ([]any, error) {
	out := make([]any, 0, len(message.Parts))
	for _, p := range message.Parts {
		part, err := encodePart(p, message.Role, target)
		if err != nil {
			return nil, err
		}
		if part != nil {
			out = append(out, part)
		}
	}
	return out, nil
}

func (p Part) refusal(reason string) error {
	return requestError(p.Path, fmt.Sprintf("Cannot translate %s input at %s: %s", p.Kind, p.Path, reason))
}

// Target part shapes and permitted roles, checked 2026-12-02:
// https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create
// https://developers.openai.com/api/reference/resources/responses/methods/create
// https://platform.claude.com/docs/en/api/messages/create
// https://aistudio.google.com/api-reference/generate-content
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ContentBlock.html
func encodePart(p Part, role string, target wire.Format) (any, error) {
	if p.Kind != PartText {
		if err := p.validateSource(); err != nil {
			return nil, err
		}
		if role != "user" && !(role == "tool" && target == wire.Anthropic) {
			return nil, p.refusal(fmt.Sprintf("%s cannot carry this part in a %s message", target, role))
		}
	}
	switch p.Kind {
	case PartText:
		switch target {
		case wire.Chat:
			return oaiChatTextPart{Text: p.Text, Type: "text"}, nil
		case wire.Responses:
			textType := "input_text"
			if role == "assistant" {
				textType = "output_text"
			}
			return oaiRespTextPart{Text: p.Text, Type: textType}, nil
		}
		if p.Text == "" {
			return nil, nil
		}
		switch target {
		case wire.Anthropic:
			return anthTextPart{Text: p.Text, Type: "text"}, nil
		case wire.Gemini:
			return gemTextPart{Text: p.Text}, nil
		case wire.Bedrock:
			return bedrockTextPart{Text: p.Text}, nil
		}
	case PartImage:
		return encodeImagePart(p, target)
	}
	return nil, p.refusal(fmt.Sprintf("%s has no mapping for this part", target))
}

func (p Part) mediaURL() string {
	if p.URL != "" {
		return p.URL
	}
	return "data:" + p.MIME + ";base64," + p.Data
}

func encodeImagePart(p Part, target wire.Format) (any, error) {
	switch target {
	case wire.Chat:
		return oaiChatImgPart{ImageURL: oaiChatImgURL{Detail: p.Detail, URL: p.mediaURL()}, Type: "image_url"}, nil
	case wire.Responses:
		return oaiRespImgPart{Detail: p.Detail, ImageURL: p.mediaURL(), Type: "input_image"}, nil
	}
	if p.Detail != "" {
		return nil, p.refusal("the target cannot represent image detail")
	}
	switch target {
	case wire.Anthropic:
		if p.URL != "" {
			return anthImgPart{Source: anthImgURLSource{Type: "url", URL: p.URL}, Type: "image"}, nil
		}
		switch p.MIME {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			return anthImgPart{Source: anthImgB64Source{Data: p.Data, MediaType: p.MIME, Type: "base64"}, Type: "image"}, nil
		}
	case wire.Gemini:
		if p.MIME == "" {
			return nil, p.refusal("Gemini requires a MIME type")
		}
		if p.URL != "" {
			return gemFilePart{FileData: gemFileData{FileURI: p.URL, MIMEType: p.MIME}}, nil
		}
		return gemInlinePart{InlineData: gemInlineData{Data: p.Data, MIMEType: p.MIME}}, nil
	case wire.Bedrock:
		if p.URL != "" {
			return nil, p.refusal("Bedrock requires inline image bytes")
		}
		switch p.MIME {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			if _, err := base64.StdEncoding.DecodeString(p.Data); err != nil {
				return nil, p.refusal("invalid base64 image data")
			}
			return bedrockImgPart{Image: bedrockImg{Format: strings.TrimPrefix(p.MIME, "image/"), Source: bedrockImgSource{Bytes: p.Data}}}, nil
		}
	}
	return nil, p.refusal(fmt.Sprintf("%s cannot represent format %s", target, p.MIME))
}
