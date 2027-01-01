package wire

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

const maxGeminiPartDepth = 128

// GeminiReference identifies a cache or file reference inside a Gemini request
// by its exact RFC 6901 JSON pointer and underlying OIF value.
type GeminiReference struct {
	Pointer string
	Value   oif.Value
}

// GeminiReferences holds all cache and file URI references discovered in a
// Gemini request in document order.
type GeminiReferences struct {
	Caches []GeminiReference
	Files  []GeminiReference
}

// GeminiCacheReferences inspects root-level cachedContent and cached_content
// members in document order, skipping null values.
func GeminiCacheReferences(root oif.Value) []GeminiReference {
	if root.Kind() != oif.Object {
		return nil
	}
	var caches []GeminiReference
	for i := range root.Len() {
		m := root.MemberAt(i)
		if (m.Name == "cachedContent" || m.Name == "cached_content") && m.Value.Kind() != oif.Null {
			caches = append(caches, GeminiReference{Pointer: "/" + m.Name, Value: m.Value})
		}
	}
	return caches
}

// InspectGeminiReferences walks a Gemini request root and collects exact JSON
// pointers for every present cache reference (cachedContent, cached_content)
// and file URI reference across contents, systemInstruction, and
// system_instruction, recursing into nested functionResponse.parts and
// function_response.parts.
func InspectGeminiReferences(root oif.Value) GeminiReferences {
	if root.Kind() != oif.Object {
		return GeminiReferences{}
	}
	var refs GeminiReferences
	for i := range root.Len() {
		m := root.MemberAt(i)
		switch m.Name {
		case "cachedContent", "cached_content":
			if m.Value.Kind() != oif.Null {
				refs.Caches = append(refs.Caches, GeminiReference{Pointer: "/" + m.Name, Value: m.Value})
			}
		case "contents":
			if m.Value.Kind() != oif.Array {
				continue
			}
			for idx := range m.Value.Len() {
				walkGeminiContent(m.Value.Elem(idx), "/contents/"+strconv.Itoa(idx), &refs)
			}
		case "systemInstruction", "system_instruction":
			walkGeminiContent(m.Value, "/"+m.Name, &refs)
		}
	}
	return refs
}

func walkGeminiContent(content oif.Value, path string, refs *GeminiReferences) {
	if content.Kind() != oif.Object {
		return
	}
	for i := range content.Len() {
		m := content.MemberAt(i)
		if m.Name == "parts" {
			walkGeminiParts(m.Value, path+"/parts", 0, refs)
		}
	}
}

func walkGeminiParts(parts oif.Value, path string, depth int, refs *GeminiReferences) {
	if depth >= maxGeminiPartDepth || parts.Kind() != oif.Array {
		return
	}
	for idx := range parts.Len() {
		part := parts.Elem(idx)
		if part.Kind() != oif.Object {
			continue
		}
		partPath := path + "/" + strconv.Itoa(idx)
		for i := range part.Len() {
			m := part.MemberAt(i)
			switch m.Name {
			case "fileData", "file_data":
				if m.Value.Kind() != oif.Object {
					continue
				}
				dataPath := partPath + "/" + m.Name
				for j := range m.Value.Len() {
					field := m.Value.MemberAt(j)
					if field.Name == "fileUri" || field.Name == "file_uri" {
						refs.Files = append(refs.Files, GeminiReference{
							Pointer: dataPath + "/" + field.Name,
							Value:   field.Value,
						})
					}
				}
			case "functionResponse", "function_response":
				if m.Value.Kind() != oif.Object {
					continue
				}
				respPath := partPath + "/" + m.Name
				for j := range m.Value.Len() {
					field := m.Value.MemberAt(j)
					if field.Name == "parts" {
						walkGeminiParts(field.Value, respPath+"/parts", depth+1, refs)
					}
				}
			}
		}
	}
}

// IsProviderManagedGeminiURI reports whether uri refers to a provider-managed
// Gemini file resource. Malformed URIs fail closed and return true.
func IsProviderManagedGeminiURI(uri string) bool {
	if uri == "" {
		return false
	}
	if strings.HasPrefix(strings.TrimPrefix(uri, "/"), "files/") {
		return true
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), "generativelanguage.googleapis.com") ||
		strings.EqualFold(parsed.Scheme, "gs") ||
		strings.EqualFold(parsed.Scheme, "s3")
}
