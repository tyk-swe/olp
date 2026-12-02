package protocols

import (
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
	if p.Kind == "" {
		return requestError(p.Path, "The media at "+p.Path+" requires a MIME type")
	}
	if (p.URL == "") == (p.Data == "") {
		return p.refusal("exactly one source is required")
	}
	if (p.Data != "" || p.MIME != "") && mimePartKind(p.MIME) != p.Kind {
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
	if family == "gemini" {
		return decodeGeminiMedia(r)
	}
	return decodeTypedPart(r, str(r.take("type")))
}

func decodeTypedPart(r *reader, kind string) (Part, error) {
	switch kind {
	case "text", "input_text", "output_text":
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
		partKind := PartKind(kind)
		source, err := read(r.take("source"), r.path+"/source", r.c)
		if err != nil {
			return Part{}, err
		}
		defer source.finish()
		switch str(source.take("type")) {
		case "base64":
			return Part{Kind: partKind, Path: r.path, MIME: str(source.take("media_type")), Data: str(source.take("data"))}, nil
		case "url":
			return Part{Kind: partKind, Path: r.path, URL: str(source.take("url"))}, nil
		case "file":
			source.take("file_id")
			return Part{Kind: partKind, Path: r.path, providerFile: true}, nil
		default:
			r.c.Extensions = append(r.c.Extensions, source.path+"/type")
		}
	default:
		r.c.Extensions = append(r.c.Extensions, r.path+"/type")
	}
	return Part{}, nil
}

func decodeImageURL(value, detail, path string) (Part, error) {
	if !strings.HasPrefix(value, "data:") {
		return Part{Kind: PartImage, Path: path, Detail: detail, URL: value}, nil
	}
	mimeType, data, ok := strings.Cut(strings.TrimPrefix(value, "data:"), ";base64,")
	if !ok || mimeType == "" {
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
		if field == "inlineData" {
			return Part{Kind: kind, Path: r.path, MIME: mimeType, Data: str(source.take("data"))}, nil
		}
		return Part{Kind: kind, Path: r.path, MIME: mimeType, URL: str(source.take("fileUri"))}, nil
	}
	r.c.Extensions = append(r.c.Extensions, r.path)
	return Part{}, nil
}
