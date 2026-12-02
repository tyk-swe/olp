package protocols

import (
	"encoding/base64"
	"fmt"
	"mime"
	"strings"
	"unicode/utf8"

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
		DisplayName string `json:"displayName,omitempty"`
		Data        string `json:"data"`
		MIMEType    string `json:"mimeType"`
	}
	gemInlinePart struct {
		InlineData gemInlineData `json:"inlineData"`
	}
	gemFileData struct {
		DisplayName string `json:"displayName,omitempty"`
		FileURI     string `json:"fileUri"`
		MIMEType    string `json:"mimeType"`
	}
	gemFilePart struct {
		FileData gemFileData `json:"fileData"`
	}
)

func encodeParts(message Message, messageIndex int, target wire.Format) ([]any, error) {
	out := make([]any, 0, len(message.Parts))
	for i, p := range message.Parts {
		part, err := encodePart(p, message.Role, target, messageIndex, i)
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
func encodePart(p Part, role string, target wire.Format, messageIndex, partIndex int) (any, error) {
	if p.Kind != PartText {
		if err := p.validateSource(); err != nil {
			return nil, err
		}
		if role != "user" && !(role == "tool" && (target == wire.Anthropic || target == wire.Responses || target == wire.Bedrock)) {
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
	case PartDocument:
		return encodeDocumentPart(p, target, fmt.Sprintf("document-%d-%d", messageIndex+1, partIndex+1))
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
		return encodeGeminiMedia(p)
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

func encodeGeminiMedia(p Part) (any, error) {
	if p.MIME == "" {
		return nil, p.refusal("Gemini requires a MIME type")
	}
	if p.URL != "" {
		return gemFilePart{FileData: gemFileData{FileURI: p.URL, MIMEType: p.MIME, DisplayName: p.Filename}}, nil
	}
	return gemInlinePart{InlineData: gemInlineData{Data: p.Data, MIMEType: p.MIME, DisplayName: p.Filename}}, nil
}

type openAIFile struct {
	Data     string `json:"file_data,omitempty"`
	URL      string `json:"file_url,omitempty"`
	Filename string `json:"filename,omitempty"`
}

type bedrockDocumentPart struct {
	Document bedrockDocument `json:"document"`
	path     string
}

type bedrockDocument struct {
	Format string           `json:"format"`
	Name   string           `json:"name"`
	Source bedrockImgSource `json:"source"`
}

func encodeDocumentPart(p Part, target wire.Format, name string) (any, error) {
	switch target {
	case wire.Chat, wire.Responses:
		if (target == wire.Chat && p.MIME != "application/pdf") || (target == wire.Responses && !responsesDocumentFormat(p.MIME)) {
			return nil, p.refusal(fmt.Sprintf("%s cannot represent document format %s", target, p.MIME))
		}
		file := openAIFile{URL: p.URL, Filename: p.Filename}
		if p.URL == "" {
			file.Data = p.mediaURL()
			if file.Filename == "" {
				ext := documentExtension(p.MIME)
				if ext == "" {
					return nil, p.refusal("a filename is required for format " + p.MIME)
				}
				file.Filename = name + "." + ext
			}
		}
		if target == wire.Responses {
			return struct {
				Type string `json:"type"`
				openAIFile
			}{"input_file", file}, nil
		}
		if file.URL != "" {
			return nil, p.refusal("Chat requires inline file data")
		}
		return struct {
			Type string     `json:"type"`
			File openAIFile `json:"file"`
		}{"file", file}, nil
	case wire.Anthropic:
		return encodeAnthropicDocument(p)
	case wire.Gemini:
		return encodeGeminiMedia(p)
	case wire.Bedrock:
		if p.URL != "" {
			return nil, p.refusal("Bedrock requires inline document bytes")
		}
		format := bedrockDocumentFormat(p.MIME)
		if format == "" {
			return nil, p.refusal("Bedrock cannot represent format " + p.MIME)
		}
		return bedrockDocumentPart{
			Document: bedrockDocument{Format: format, Name: name, Source: bedrockImgSource{Bytes: p.Data}},
			path:     p.Path,
		}, nil
	}
	return nil, p.refusal("the target cannot represent documents")
}

func encodeAnthropicDocument(p Part) (any, error) {
	var source any
	switch {
	case p.MIME == "application/pdf" && p.URL != "":
		source = anthImgURLSource{Type: "url", URL: p.URL}
	case p.MIME == "application/pdf":
		source = anthImgB64Source{Type: "base64", MediaType: p.MIME, Data: p.Data}
	case p.MIME == "text/plain" && p.URL == "":
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil || !utf8.Valid(data) {
			return nil, p.refusal("the text document requires UTF-8 bytes")
		}
		source = anthImgB64Source{Type: "text", MediaType: p.MIME, Data: string(data)}
	default:
		return nil, p.refusal("Anthropic cannot represent this source for format " + p.MIME)
	}
	return struct {
		Type   string `json:"type"`
		Source any    `json:"source"`
		Title  string `json:"title,omitempty"`
	}{"document", source, p.Filename}, nil
}

func bedrockDocumentFormat(mimeType string) string {
	switch mimeType {
	case "application/pdf":
		return "pdf"
	case "text/csv":
		return "csv"
	case "application/msword":
		return "doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return "docx"
	case "application/vnd.ms-excel":
		return "xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return "xlsx"
	case "text/html":
		return "html"
	case "text/plain":
		return "txt"
	case "text/markdown":
		return "md"
	}
	return ""
}

func documentExtension(mimeType string) string {
	if format := bedrockDocumentFormat(mimeType); format != "" {
		return format
	}
	extensions, _ := mime.ExtensionsByType(mimeType)
	if len(extensions) > 0 {
		return strings.TrimPrefix(extensions[0], ".")
	}
	return ""
}

// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Message.html (2026-12-02)
func validateBedrockDocumentTurn(parts []any) error {
	var document *bedrockDocumentPart
	for _, part := range parts {
		switch v := part.(type) {
		case bedrockTextPart:
			return nil
		case bedrockDocumentPart:
			document = &v
		}
	}
	if document != nil {
		return Part{Kind: PartDocument, Path: document.path}.refusal("Bedrock requires accompanying text in the user message")
	}
	return nil
}
