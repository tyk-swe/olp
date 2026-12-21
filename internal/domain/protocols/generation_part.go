package protocols

import (
	"encoding/base64"
	"mime"
	"net/url"
	"strings"
)

type PartKind string

const (
	PartText     PartKind = "text"
	PartImage    PartKind = "image"
	PartAudio    PartKind = "audio"
	PartDocument PartKind = "document"
	PartVideo    PartKind = "video"
)

type Part struct {
	Kind                                          PartKind
	Text, Data, URL, MIME, Detail, Filename, Path string
	providerFile                                  bool
}

func (p Part) validateSource() error {
	if p.providerFile {
		return p.refusal("a provider-held file reference cannot cross providers")
	}
	if p.URL != "" {
		u, err := url.Parse(p.URL)
		if err != nil {
			return p.refusal("invalid source URL")
		}
		if u.Scheme == "data" {
			return p.refusal("the URL source must name a remote file")
		}
		if u.Scheme == "gs" || u.Scheme == "s3" || strings.HasPrefix(p.URL, "files/") ||
			(strings.EqualFold(u.Hostname(), "generativelanguage.googleapis.com") && strings.Contains(u.Path, "/files/")) {
			return p.refusal("a provider-held file reference cannot cross providers")
		}
	}
	if p.Kind == PartDocument && p.MIME == "" {
		return p.refusal("a document source requires a MIME type")
	}
	if p.Kind == "" {
		return requestError(p.Path, "The media at "+p.Path+" requires a MIME type")
	}
	if (p.URL == "") == (p.Data == "") {
		return p.refusal("exactly one source is required")
	}
	if (p.Data != "" || p.MIME != "") && (mediaSubtype(p.MIME) == "" || mimePartKind(p.MIME) != p.Kind) {
		return p.refusal("incompatible MIME type " + p.MIME)
	}
	return nil
}

func mimePartKind(mimeType string) PartKind {
	switch major, _, _ := strings.Cut(strings.ToLower(mimeType), "/"); major {
	case "":
		return ""
	case "image":
		return PartImage
	case "audio":
		return PartAudio
	case "video":
		return PartVideo
	default:
		return PartDocument
	}
}

func decodePartReader(r *reader, family string) (Part, error) {
	if family == "anthropic" {
		r.take("cache_control")
	}
	if family == "gemini" {
		return decodeGeminiMedia(r)
	}
	kind := str(r.take("type"))
	if family == "chat" && kind == "input_audio" {
		audio, err := read(r.take("input_audio"), r.path+"/input_audio", r.c)
		if err != nil {
			return Part{}, err
		}
		defer audio.finish()
		part := Part{Kind: PartAudio, Path: r.path, Data: str(audio.take("data"))}
		part.MIME = "audio/" + str(audio.take("format"))
		return part, nil
	}
	if family == "chat" && kind == "file" {
		file, err := read(r.take("file"), r.path+"/file", r.c)
		if err != nil {
			return Part{}, err
		}
		defer file.finish()
		return decodeOpenAIFile(file, r.path, false), nil
	}
	if family == "responses" && kind == "input_file" {
		return decodeOpenAIFile(r, r.path, true), nil
	}
	return decodeTypedPart(r, kind, family)
}

func decodeTypedPart(r *reader, kind, family string) (Part, error) {
	switch kind {
	case "text", "input_text", "output_text":
		if family == "responses" && kind == "output_text" {
			r.take("parsed")
			r.take("annotations")
			r.take("logprobs")
		}
		return Part{Kind: PartText, Path: r.path, Text: str(r.take("text"))}, nil
	case "image_url":
		source, err := read(r.take("image_url"), r.path+"/image_url", r.c)
		if err != nil {
			return Part{}, err
		}
		defer source.finish()
		return decodeImageURL(str(source.take("url")), str(source.take("detail")), r.path)
	case "input_image":
		if present(r.take("file_id")) {
			r.take("detail")
			return Part{Kind: PartImage, Path: r.path, providerFile: true}, nil
		}
		return decodeImageURL(str(r.take("image_url")), str(r.take("detail")), r.path)
	case "image", "document":
		if family == "anthropic" {
			return decodeAnthropicSource(r, PartKind(kind))
		}
		r.c.Extensions = append(r.c.Extensions, r.path+"/type")
	default:
		r.c.Extensions = append(r.c.Extensions, r.path+"/type")
	}
	return Part{}, nil
}

func decodeAnthropicSource(r *reader, kind PartKind) (Part, error) {
	source, err := read(r.take("source"), r.path+"/source", r.c)
	if err != nil {
		return Part{}, err
	}
	defer source.finish()
	part := Part{Kind: kind, Path: r.path}
	if kind == PartDocument {
		part.Filename = str(r.take("title"))
	}
	switch str(source.take("type")) {
	case "base64":
		part.MIME = str(source.take("media_type"))
		part.Data = str(source.take("data"))
	case "url":
		part.URL = str(source.take("url"))
		if kind == PartDocument {
			part.MIME = "application/pdf"
		}
	case "text":
		part.MIME = str(source.take("media_type"))
		if kind != PartDocument {
			return Part{}, part.refusal("unsupported text source format " + part.MIME)
		}
		part.Data = base64.StdEncoding.EncodeToString([]byte(str(source.take("data"))))
	case "file":
		source.take("file_id")
		part.providerFile = true
	default:
		r.c.Extensions = append(r.c.Extensions, source.path+"/type")
	}
	return part, nil
}

func decodeOpenAIFile(r *reader, pointer string, urlAllowed bool) Part {
	name := str(r.take("filename"))
	part := Part{Kind: PartDocument, Path: pointer, Filename: name}
	if present(r.take("file_id")) {
		part.providerFile = true
		return part
	}
	if value := r.take("file_data"); present(value) {
		mimeType, data, ok := base64DataURL(str(value))
		if ok {
			part.Kind, part.MIME, part.Data = mimePartKind(mimeType), mimeType, data
		}
		return part
	}
	if !urlAllowed {
		return part
	}
	part.URL = str(r.take("file_url"))

	return part
}

func base64DataURL(value string) (string, string, bool) {
	mimeType, data, encoded, ok := parseDataURL(value)
	if !ok || encoded {
		return mimeType, data, ok
	}
	return mimeType, base64.StdEncoding.EncodeToString([]byte(data)), true
}

func parseDataURL(value string) (string, string, bool, bool) {
	if len(value) < 5 || !strings.EqualFold(value[:5], "data:") {
		return "", "", false, false
	}
	header, data, ok := strings.Cut(value[5:], ",")
	if !ok {
		return "", "", false, false
	}
	parts := strings.Split(header, ";")
	base64Flag := false
	for _, param := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(param), "base64") {
			base64Flag = true
			break
		}
	}
	mimeType := strings.ToLower(strings.TrimSpace(parts[0]))
	if mimeType == "image/jpg" {
		mimeType = "image/jpeg"
	}
	if mimeType == "" {
		mimeType = "text/plain"
	}
	decoded, err := url.PathUnescape(data)
	if err != nil || mediaSubtype(mimeType) == "" {
		return "", "", false, false
	}
	return mimeType, decoded, base64Flag, true
}

func decodeImageURL(value, detail, path string) (Part, error) {
	if len(value) < 5 || !strings.EqualFold(value[:5], "data:") {
		return Part{Kind: PartImage, Path: path, Detail: detail, URL: value}, nil
	}
	mimeType, data, ok := base64DataURL(value)
	if !ok {
		return Part{Kind: PartImage, Path: path, Detail: detail, URL: value}, nil
	}
	return Part{Kind: PartImage, Path: path, Detail: detail, MIME: mimeType, Data: data}, nil
}

func decodeGeminiMedia(r *reader) (Part, error) {
	if value := r.take("text"); present(value) {
		return Part{Kind: PartText, Path: r.path, Text: str(value)}, nil
	}
	for _, field := range []string{"inlineData", "fileData"} {
		value := r.take(field)
		if !present(value) {
			continue
		}
		source, err := read(value, r.path+"/"+field, r.c)
		if err != nil {
			return Part{}, err
		}
		defer source.finish()
		mimeType := str(source.take("mimeType"))
		kind := mimePartKind(mimeType)
		name := str(source.take("displayName"))
		if field == "inlineData" {
			return Part{Kind: kind, Path: r.path, MIME: mimeType, Filename: name, Data: str(source.take("data"))}, nil
		}
		return Part{Kind: kind, Path: r.path, MIME: mimeType, Filename: name, URL: str(source.take("fileUri"))}, nil
	}
	r.c.Extensions = append(r.c.Extensions, r.path)
	return Part{}, nil
}

func mediaSubtype(value string) string {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	_, subtype, _ := strings.Cut(mediaType, "/")
	return subtype
}
