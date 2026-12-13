package media

import (
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

var geminiMediaCodec = codec{imageGeneration: encodeGeminiImage, speech: encodeGeminiSpeech, transcription: encodeGeminiTranscription}

const geminiTranscriptPrompt = "Generate a transcript of the speech in this audio. Answer with the transcript only."

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiRequestPart struct {
	Text       string            `json:"text,omitempty"`
	InlineData *geminiInlineData `json:"inlineData,omitempty"`
}

type geminiRequestContent struct {
	Role  string              `json:"role"`
	Parts []geminiRequestPart `json:"parts"`
}

type geminiImageConfig struct {
	AspectRatio string `json:"aspectRatio"`
}

type geminiPrebuiltVoiceConfig struct {
	VoiceName string `json:"voiceName"`
}

type geminiVoiceConfig struct {
	PrebuiltVoiceConfig geminiPrebuiltVoiceConfig `json:"prebuiltVoiceConfig"`
}

type geminiSpeechConfig struct {
	VoiceConfig geminiVoiceConfig `json:"voiceConfig"`
}

type geminiGenerationConfig struct {
	ResponseModalities []string            `json:"responseModalities,omitempty"`
	ImageConfig        *geminiImageConfig  `json:"imageConfig,omitempty"`
	SpeechConfig       *geminiSpeechConfig `json:"speechConfig,omitempty"`
	Temperature        *float64            `json:"temperature,omitempty"`
}

type geminiGenerateRequest struct {
	Contents         []geminiRequestContent `json:"contents"`
	GenerationConfig geminiGenerationConfig `json:"generationConfig"`
}

type geminiResponsePart struct {
	Text       *string           `json:"text"`
	Thought    bool              `json:"thought"`
	InlineData *geminiInlineData `json:"inlineData"`
}

type geminiResponseContent struct {
	Parts []geminiResponsePart `json:"parts"`
}

type geminiCandidate struct {
	FinishReason string                `json:"finishReason"`
	Content      geminiResponseContent `json:"content"`
}

type geminiPromptFeedback struct {
	BlockReason string `json:"blockReason"`
}

type geminiResult struct {
	Candidates     []geminiCandidate     `json:"candidates"`
	PromptFeedback *geminiPromptFeedback `json:"promptFeedback"`
	Usage          json.RawMessage       `json:"usageMetadata"`
}

func generateContent(model string) string {
	return "models/" + url.PathEscape(model) + ":generateContent"
}

func encodeGeminiImage(r *Request, p ImageGeneration, _ connectors.Config, model string) (*UpstreamCall, *Error) {
	if strings.HasPrefix(model, "imagen-") {
		return encodeVertexImage(r, p, model)
	}
	if failure := generationView(r, p).refuse("Gemini", "b64_json"); failure != nil {
		return nil, failure
	}
	if imageCount(p.Count) != 1 {
		return nil, invalidMedia("Gemini image models generate one image per request.")
	}
	ratio, failure := imageAspectRatio(p.Size, "Gemini")
	if failure != nil {
		return nil, failure
	}
	var imageConfig *geminiImageConfig
	if ratio != "" {
		imageConfig = &geminiImageConfig{AspectRatio: ratio}
	}
	body, err := json.Marshal(geminiGenerateRequest{
		Contents: []geminiRequestContent{{Role: "user", Parts: []geminiRequestPart{{Text: p.Prompt}}}},
		GenerationConfig: geminiGenerationConfig{
			ResponseModalities: []string{"IMAGE"},
			ImageConfig:        imageConfig,
		},
	})
	if err != nil {
		return nil, invalidMedia("The image request could not be encoded.")
	}
	return &UpstreamCall{Method: http.MethodPost, Endpoint: Path{Path: generateContent(model)}, Body: JSONBody(body),
		Response: ImageReply{Decode: decodeGeminiImage}, Ambiguous: true}, nil
}

func readGemini(body []byte) (*geminiResult, *ImageUsage, *Error) {
	var result geminiResult
	if json.Unmarshal(body, &result) != nil {
		return nil, nil, ProtocolError("The provider result is not valid JSON.")
	}
	if result.PromptFeedback != nil && result.PromptFeedback.BlockReason != "" {
		return nil, nil, Fail(http.StatusBadRequest, "content_filter", "The provider's content filter refused the request.")
	}
	if len(result.Candidates) == 0 {
		return nil, nil, ProtocolError("The provider result has no candidate.")
	}
	switch reason := result.Candidates[0].FinishReason; {
	case reason == "SAFETY" || strings.HasPrefix(reason, "IMAGE_") || reason == "PROHIBITED_CONTENT" || reason == "BLOCKLIST" || reason == "RECITATION":
		return nil, nil, Fail(http.StatusBadRequest, "content_filter", "The provider's content filter withheld the result.")
	}
	usage, err := protocols.GeminiUsage(result.Usage)
	if err != nil {
		return &result, nil, nil
	}
	return &result, geminiTokens(usage), nil
}

func geminiTokens(usage *wire.Usage) *ImageUsage {
	if usage == nil {
		return nil
	}
	return &ImageUsage{
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
		CachedInputTokens: usage.CachedInputTokens, ReasoningTokens: usage.ReasoningTokens,
		AudioInputTokens: usage.AudioInputTokens, AudioOutputTokens: usage.AudioOutputTokens,
		CachedAudioInputTokens: usage.CachedAudioInputTokens, CachedImageInputTokens: usage.CachedImageInputTokens,
		ImageInputTokens: usage.ImageInputTokens, ImageOutputTokens: usage.ImageOutputTokens,
	}
}

func decodeGeminiImage(body []byte, stage StageImage) (*ImageResult, *Error) {
	result, tokens, failure := readGemini(body)
	if failure != nil {
		return nil, failure
	}
	for _, part := range result.Candidates[0].Content.Parts {
		if part.InlineData == nil || !strings.HasPrefix(part.InlineData.MimeType, "image/") || part.Thought {
			continue
		}
		staged, failure := stage(part.InlineData.Data, 0)
		if failure != nil {
			return nil, failure
		}
		handle := staged.Handle
		return &ImageResult{CreatedAt: nowUnix(), Images: []ImageArtifact{{Handle: &handle}}, Usage: tokens}, nil
	}
	return nil, Fail(http.StatusBadRequest, "no_image", "The model answered without an image.")
}

func encodeGeminiSpeech(r *Request, p Speech, _ connectors.Config, model string) (*UpstreamCall, *Error) {
	if failure := refuseSpeechControls(r, p, "Gemini"); failure != nil {
		return nil, failure
	}
	format := ptr.Or(p.Format, "wav")
	if format != "wav" && format != "pcm" {
		return nil, invalidMedia("Gemini speech is served as wav or pcm.")
	}
	if p.Voice == "" {
		return nil, invalidMedia("Gemini speech names one of its prebuilt voices, such as Kore.")
	}
	body, err := json.Marshal(geminiGenerateRequest{
		Contents: []geminiRequestContent{{Role: "user", Parts: []geminiRequestPart{{Text: p.Input}}}},
		GenerationConfig: geminiGenerationConfig{
			ResponseModalities: []string{"AUDIO"},
			SpeechConfig: &geminiSpeechConfig{
				VoiceConfig: geminiVoiceConfig{
					PrebuiltVoiceConfig: geminiPrebuiltVoiceConfig{VoiceName: p.Voice},
				},
			},
		},
	})
	if err != nil {
		return nil, invalidMedia("The speech request could not be encoded.")
	}
	return &UpstreamCall{Method: http.MethodPost, Endpoint: Path{Path: generateContent(model)}, Body: JSONBody(body), Ambiguous: true,
		Response: InlineAudioReply{Decode: func(body []byte) (*AudioResult, *Error) { return decodeGeminiSpeech(body, format) }}}, nil
}

func decodeGeminiSpeech(body []byte, format string) (*AudioResult, *Error) {
	result, tokens, failure := readGemini(body)
	if failure != nil {
		return nil, failure
	}
	for _, part := range result.Candidates[0].Content.Parts {
		if part.InlineData == nil || !strings.HasPrefix(strings.ToLower(part.InlineData.MimeType), "audio/") {
			continue
		}
		return decodeGeminiAudioPart(part.InlineData, format, tokens)
	}
	return nil, ProtocolError("The model answered without audio.")
}

func decodeGeminiAudioPart(inline *geminiInlineData, format string, usage *ImageUsage) (*AudioResult, *Error) {
	audio, err := base64.StdEncoding.DecodeString(inline.Data)
	if err != nil {
		return nil, ProtocolError("The provider audio is not valid base64.")
	}
	mediaType, params, err := mime.ParseMediaType(inline.MimeType)
	if err != nil {
		return nil, ProtocolError("The provider audio names an invalid type.")
	}
	wav := mediaType == "audio/wav" || mediaType == "audio/x-wav"
	switch {
	case wav && format == "pcm":
		if len(audio) < 44 || string(audio[:4]) != "RIFF" {
			return nil, ProtocolError("The provider WAV audio is malformed.")
		}
		audio = audio[44:]
	case !wav && format == "wav":
		rate, err := strconv.ParseInt(params["rate"], 10, 32)
		if !strings.EqualFold(mediaType, "audio/l16") || err != nil || rate < 8000 {
			return nil, ProtocolError("The provider audio is not 16-bit PCM of a known rate.")
		}
		audio = wavFromPCM(audio, uint32(rate))
	case !wav && !strings.EqualFold(mediaType, "audio/l16"):
		return nil, ProtocolError("The provider audio is neither WAV nor PCM.")
	}
	contentType := "audio/wav"
	if format == "pcm" {
		contentType = "audio/pcm"
	}
	return &AudioResult{Audio: audio, ContentType: contentType, Tokens: usage}, nil
}

func encodeGeminiTranscription(_ *Request, p Transcription, _ connectors.Config, model string) (*UpstreamCall, *Error) {
	format := ptr.Or(p.Format, "json")
	switch {
	case format != "json" && format != "text":
		return nil, invalidMedia("Gemini transcripts are served as json or text.")
	case p.Stream:
		return nil, invalidMedia("Gemini transcription does not support streaming.")
	}
	mimeType, ok := audioContentType(p.File)
	if !ok {
		return nil, invalidMedia("Gemini transcription needs an audio file.")
	}
	file := p.File
	file.ContentType = mimeType
	return &UpstreamCall{
		Method:    http.MethodPost,
		Endpoint:  Path{Path: generateContent(model)},
		Body:      geminiTranscriptionBody(file, p.Temperature),
		Response:  TranscriptReply{Format: format, Decode: decodeGeminiTranscription},
		Ambiguous: true,
	}, nil
}

func audioContentType(file staging.Part) (string, bool) {
	mediaType := strings.ToLower(strings.TrimSpace(file.ContentType))
	if semi := strings.IndexByte(mediaType, ';'); semi >= 0 {
		mediaType = strings.TrimSpace(mediaType[:semi])
	}
	if strings.HasPrefix(mediaType, "audio/") {
		return mediaType, true
	}
	if mediaType != "" && mediaType != "application/octet-stream" {
		return "", false
	}
	if ext := filepath.Ext(file.Filename); ext != "" {
		if detected, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil && strings.HasPrefix(strings.ToLower(detected), "audio/") {
			return strings.ToLower(detected), true
		}
	}
	return "audio/mpeg", true
}

func geminiTranscriptionBody(file staging.Part, temperature *float64) InlineBody {
	return func(read func(staging.Part) ([]byte, *Error)) ([]byte, *Error) {
		audio, failure := read(file)
		if failure != nil {
			return nil, failure
		}
		body, err := json.Marshal(geminiGenerateRequest{
			Contents: []geminiRequestContent{{
				Role: "user",
				Parts: []geminiRequestPart{
					{InlineData: &geminiInlineData{MimeType: file.ContentType, Data: base64.StdEncoding.EncodeToString(audio)}},
					{Text: geminiTranscriptPrompt},
				},
			}},
			GenerationConfig: geminiGenerationConfig{Temperature: temperature},
		})
		if err != nil {
			return nil, invalidMedia("The transcription request could not be encoded.")
		}
		return body, nil
	}
}

func decodeGeminiTranscription(body []byte) (*TranscriptionResult, *Error) {
	result, tokens, failure := readGemini(body)
	if failure != nil {
		return nil, failure
	}
	var text strings.Builder
	for _, part := range result.Candidates[0].Content.Parts {
		if part.Text != nil && !part.Thought {
			text.WriteString(*part.Text)
		}
	}
	return &TranscriptionResult{Text: strings.TrimSpace(text.String()), Tokens: tokens}, nil
}
