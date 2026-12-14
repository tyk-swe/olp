package protocols

import (
	"encoding/base64"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

type InlineMediaLimits struct {
	Items                 int
	ItemBytes, TotalBytes int64
}

// ValidateInlineMedia inspects native media locations without translating the
// request. Native extensions remain valid; prompt text and tool JSON do not count.
// It reads the request's parsed document, so the prompt text it passes over is
// not scanned again, and the media it decodes is read where it lies.
func ValidateInlineMedia(request *wire.Request, limits InlineMediaLimits) error {
	return validateInlineMediaDocument(request.OIF().Document(), request.Family, limits)
}

func ValidateOperationInlineMedia(document oif.Document, dialect oif.Identity, limits InlineMediaLimits) error {
	if dialect.ID != wire.Dialect(wire.GeminiDecisions) {
		return nil
	}
	return validateInlineMediaDocument(document, wire.GeminiDecisions, limits)
}

func validateInlineMediaDocument(document oif.Document, family wire.Format, limits InlineMediaLimits) error {
	if family.Operation() != wire.OperationGeneration && family.Operation() != "token_count" && family != wire.GeminiDecisions {
		return nil
	}
	doc := document.Root()
	messages, partKey := member(doc, "messages").Elements(), "content"
	if family == wire.Responses || family == wire.InputTokens {
		messages = member(doc, "input").Elements()
	}
	switch family {
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		content := doc
		if nested := member(doc, "generateContentRequest"); nested.Kind() == oif.Object {
			content = nested
		}
		messages, partKey = member(content, "contents").Elements(), "parts"
	}
	count, total := 0, int64(0)
	var visit func(parts []oif.Value, depth int) error
	visit = func(parts []oif.Value, depth int) error {
		for _, p := range parts {
			// Tool results nest their own media: Anthropic tool_result content
			// and Gemini functionResponse parts.
			if depth < 2 {
				var nested []oif.Value
				if chars(member(p, "type")) == "tool_result" {
					nested = member(p, "content").Elements()
				} else if response := member(p, "functionResponse"); response.Kind() == oif.Object {
					nested = member(response, "parts").Elements()
				}
				if err := visit(nested, depth+1); err != nil {
					return err
				}
			}
			n, err := inlineMediaSize(p, family, limits.ItemBytes)
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			count++
			if count > limits.Items {
				return requestError("content", "Too many inline media items.")
			}
			total += n
			if n > limits.ItemBytes || total > limits.TotalBytes {
				return requestError("content", "Inline media exceeds the configured decoded byte limit.")
			}
		}
		return nil
	}
	if family == wire.GeminiDecisions {
		input := member(doc, "input")
		if input.Kind() == oif.Object {
			return visit([]oif.Value{input}, 0)
		}
		return visit(input.Elements(), 0)
	}
	for _, message := range messages {
		key := partKey
		if (family == wire.Responses || family == wire.InputTokens) && chars(member(message, "type")) == "function_call_output" {
			key = "output"
		}
		if err := visit(member(message, key).Elements(), 0); err != nil {
			return err
		}
	}
	return nil
}

// member is a member of an object, and no value for one it does not have or for
// a value that is not an object.
func member(v oif.Value, name string) oif.Value {
	m, _ := v.Lookup(name)
	return m
}

// chars is the text of a string, and nothing for any other value.
func chars(v oif.Value) string {
	text, _ := v.Chars()
	return text
}

func inlineMediaSize(p oif.Value, family wire.Format, limit int64) (int64, error) {
	if chars(member(p, "type")) == "document" {
		source := member(p, "source")
		if chars(member(source, "type")) == "text" {
			return int64(len(chars(member(source, "data")))), nil
		}
	}
	encoded, dataURL := inlineMediaData(p, family)
	if dataURL {
		if len(encoded) < 5 || !strings.EqualFold(encoded[:5], "data:") {
			return 0, nil
		}
		_, data, isBase64, ok := parseDataURL(encoded)
		if !ok {
			return 0, requestError("content", "Invalid inline media data URL.")
		}
		if !isBase64 {
			return int64(len(data)), nil
		}
		encoded = data
	}
	if encoded == "" {
		return 0, nil
	}
	n, err := decodedBase64Size(encoded, limit)
	if err != nil {
		return 0, requestError("content", "Invalid base64 inline media.")
	}
	return n, nil
}

func decodedBase64Size(encoded string, limit int64) (int64, error) {
	clean := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, encoded)
	enc := base64.StdEncoding
	if strings.ContainsAny(clean, "-_") {
		enc = base64.URLEncoding
	}
	if !strings.HasSuffix(clean, "=") {
		if enc == base64.URLEncoding {
			enc = base64.RawURLEncoding
		} else {
			enc = base64.RawStdEncoding
		}
	}
	return io.Copy(io.Discard, io.LimitReader(base64.NewDecoder(enc, strings.NewReader(clean)), limit+1))
}

func inlineMediaData(p oif.Value, family wire.Format) (string, bool) {
	if family == wire.GeminiDecisions {
		return chars(member(p, "data")), false
	}
	nested := func(v oif.Value, key string) string { return chars(member(v, key)) }
	switch chars(member(p, "type")) {
	case "image_url":
		return nested(member(p, "image_url"), "url"), true
	case "input_image":
		return chars(member(p, "image_url")), true
	case "input_audio":
		return nested(member(p, "input_audio"), "data"), false
	case "input_file":
		return chars(member(p, "file_data")), true
	case "file":
		return nested(member(p, "file"), "file_data"), true
	case "image", "document":
		if source := member(p, "source"); nested(source, "type") == "base64" {
			return nested(source, "data"), false
		}
	}
	for _, key := range []string{"inlineData", "inline_data"} {
		if data := nested(member(p, key), "data"); data != "" {
			return data, false
		}
	}
	return "", false
}
