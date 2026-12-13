package protocols

import (
	"encoding/base64"
	"encoding/json"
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
	return encodeOrderedParts(message, messageIndex, target, false)
}

func encodeOrderedParts(message Message, messageIndex int, target wire.Format, signFirstCall bool) ([]any, error) {
	out := make([]any, 0, len(message.Parts)+len(message.Calls))
	blockCalls := target == wire.Anthropic || target == wire.Gemini || target == wire.Bedrock
	nextCall := 0
	for i := 0; i <= len(message.Parts); i++ {
		for blockCalls && nextCall < len(message.Calls) && message.callOffset(nextCall, len(message.Parts)) == i {
			block, err := encodeCallBlock(message.Calls[nextCall], target, signFirstCall && nextCall == 0)
			if err != nil {
				return nil, err
			}
			out = append(out, block)
			nextCall++
		}
		if i == len(message.Parts) {
			break
		}
		part, err := encodePart(message.Parts[i], message.Role, target, messageIndex, i)
		if err != nil {
			return nil, err
		}
		if part != nil {
			out = append(out, part)
		}
	}
	return out, nil
}

func encodeCallBlock(call wire.ToolCall, target wire.Format, sign bool) (any, error) {
	input := json.RawMessage(call.Arguments)
	if target == wire.Anthropic {
		if !json.Valid(input) {
			return nil, unsupported("tool arguments")
		}
		return anthToolUse{ID: call.ID, Name: call.Name, Input: input, Type: "tool_use"}, nil
	}
	if _, err := object(input); err != nil {
		return nil, unsupported("tool arguments")
	}
	if target == wire.Gemini {
		fn := gemFnCallVal{Args: input, ID: call.ID, Name: call.Name}
		// Required sentinel and placement contract:
		// https://ai.google.dev/gemini-api/docs/thought-signatures?generate-content=true, verified 2026-12-02.
		if sign {
			return gemFnCallPart{FunctionCall: fn, ThoughtSignature: "skip_thought_signature_validator"}, nil
		}
		return gemFnCallPart{FunctionCall: fn}, nil
	}
	if !toolName.MatchString(call.Name) || call.ID == "" {
		return nil, unsupported("tool call")
	}
	return bedrockToolUsePart{ToolUse: bedrockToolUse{Input: input, Name: call.Name, ToolUseID: call.ID}}, nil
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
	case PartAudio, PartVideo:
		return encodeAudioVideoPart(p, role, target)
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
	if p.Detail != "" && p.Detail != "auto" {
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
			return bedrockImgPart{Image: bedrockMedia{Format: strings.TrimPrefix(p.MIME, "image/"), Source: bedrockByteSource{Bytes: p.Data}}}, nil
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
	Format string            `json:"format"`
	Name   string            `json:"name"`
	Source bedrockByteSource `json:"source"`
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
			Document: bedrockDocument{Format: format, Name: name, Source: bedrockByteSource{Bytes: p.Data}},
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

// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_AudioBlock.html (2026-12-02)
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_VideoBlock.html (2026-12-02)
func encodeAudioVideoPart(p Part, role string, target wire.Format) (any, error) {
	switch target {
	case wire.Gemini:
		// https://aistudio.google.com/docs/audio#supported-formats and
		// https://aistudio.google.com/docs/video-understanding#supported-formats (2026-12-02).
		switch p.MIME {
		case "audio/wav", "audio/mp3", "audio/aiff", "audio/aac", "audio/ogg", "audio/flac",
			"audio/mpeg", "audio/m4a", "audio/l16", "audio/opus", "audio/alaw", "audio/mulaw", "audio/webm",
			"video/mp4", "video/mpeg", "video/mov", "video/avi", "video/x-flv", "video/mpg", "video/webm", "video/wmv", "video/3gpp":
			return encodeGeminiMedia(p)
		}
		return nil, p.refusal("Gemini cannot represent format " + p.MIME)
	case wire.Chat:
		if p.Kind != PartAudio {
			break
		}
		if p.URL != "" {
			return nil, p.refusal("Chat requires inline audio bytes")
		}
		format := chatAudioFormat(p.MIME)
		if format == "" {
			return nil, p.refusal("Chat cannot represent format " + p.MIME)
		}
		return struct {
			Type       string         `json:"type"`
			InputAudio chatInputAudio `json:"input_audio"`
		}{"input_audio", chatInputAudio{Data: p.Data, Format: format}}, nil
	case wire.Bedrock:
		if p.Kind == PartAudio && role == "tool" {
			return nil, p.refusal("Bedrock tool results cannot include audio")
		}
		if p.URL != "" {
			return nil, p.refusal("Bedrock requires inline bytes")
		}
		format := bedrockMediaFormat(p.MIME)
		if format == "" {
			return nil, p.refusal("Bedrock cannot represent format " + p.MIME)
		}
		media := bedrockMedia{Format: format, Source: bedrockByteSource{Bytes: p.Data}}
		if p.Kind == PartAudio {
			return struct {
				Audio bedrockMedia `json:"audio"`
			}{media}, nil
		}
		return struct {
			Video bedrockMedia `json:"video"`
		}{media}, nil
	}
	return nil, p.refusal(fmt.Sprintf("%s has no mapping for this part", target))
}

type chatInputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

func chatAudioFormat(mimeType string) string {
	switch mimeType {
	case "audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave":
		return "wav"
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	}
	return ""
}

func bedrockMediaFormat(mimeType string) string {
	switch mimeType {
	case "audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave":
		return "wav"
	case "audio/x-m4a":
		return "m4a"
	case "audio/x-matroska":
		return "mka"
	case "audio/x-flac":
		return "flac"
	case "video/x-matroska":
		return "mkv"
	case "video/quicktime":
		return "mov"
	case "video/x-flv":
		return "flv"
	case "video/x-ms-wmv":
		return "wmv"
	case "video/3gpp":
		return "three_gp"
	case "audio/mp3", "audio/opus", "audio/aac", "audio/flac", "audio/mp4", "audio/ogg", "audio/mkv", "audio/mka", "audio/x-aac", "audio/m4a", "audio/mpeg", "audio/mpga", "audio/pcm", "audio/webm",
		"video/mkv", "video/mov", "video/mp4", "video/webm", "video/flv", "video/mpeg", "video/mpg", "video/wmv":
		_, format, _ := strings.Cut(mimeType, "/")
		return format
	}
	return ""
}
