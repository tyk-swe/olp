// Package ocr owns the frozen Mistral OCR document contract. Document bytes are
// fetched by the provider; annotations, provider-retained file documents and
// block-level extraction carry separate pricing or contracts and stay refused.
package ocr

import (
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

const Mistral = "mistral-ocr"

// probeImage is a 1x1 transparent PNG the certification probe reads back.
const probeImage = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func identity(id string) oif.Identity        { return oif.Identity{ID: id, Revision: operations.Revision} }
func member(v oif.Value, k string) oif.Value { return operations.Member(v, k) }
func invalid(p string) error {
	return operations.Invalid(p, "The field is outside the frozen Mistral OCR contract.")
}
func conflict(p string) error {
	return operations.Error("policy_conflict", p, "output_policy_coverage", "The output policy cannot inspect this native OCR result.")
}

type Request struct{ source oif.Request }

func (r Request) Schema() oif.Identity { return identity("ocr") }

type Result struct {
	Source oif.Result
	Usage  *operations.Usage
	azure  *azureResult
}

func (r Result) Schema() oif.Identity { return identity("ocr") }

func Definitions() []operations.Dialect {
	return []operations.Dialect{
		{
			Identity: identity(Mistral), Operation: identity("ocr"), Surface: "openai", Label: "mistral-ocr document OCR", Documentation: "https://docs.mistral.ai/api/endpoint/ocr", Address: operations.Address{RelativePath: "ocr"}, Evidence: "mistral-ocr-pages/1",
			Request:         parseRequest,
			Result:          parseResult,
			BindModel:       operations.ModelChanges,
			BindResultModel: operations.ModelChanges,
			FetchedDocument: mistralFetchedDocument,
			OutputText:      outputText,
			Usage:           operations.OnView(usageOf),
			RequestSchema: operations.ObjectSchema(map[string]any{
				"model":    map[string]any{"type": "string"},
				"document": map[string]any{"type": "object"},
				"pages":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
			}, "model", "document"),
			ResultSchema: operations.ObjectSchema(map[string]any{
				"model":      map[string]any{"type": "string"},
				"pages":      map[string]any{"type": "array"},
				"usage_info": map[string]any{"type": "object"},
			}, "model", "pages", "usage_info"),
			Probe: func(model string) []byte {
				return operations.Raw(map[string]any{"model": model, "document": map[string]any{"type": "image_url", "image_url": probeImage}})
			},
		},
		vertexDefinition(),
		azureDefinition(),
	}
}

func parseRequest(source oif.Request) (oif.View, error) {
	r := Request{source: source}
	root := source.Document().Root()
	if root.Kind() != oif.Object {
		return r, invalid("request")
	}
	for _, m := range root.Members() {
		switch m.Name {
		case "model", "id", "document", "pages", "image_limit", "image_min_size", "include_image_base64", "extract_header", "extract_footer", "table_format":
		default:
			return r, invalid(m.Name)
		}
	}
	if member(root, "model").Kind() != oif.String {
		return r, invalid("model")
	}
	if v := member(root, "id"); !operations.Optional(v) && v.Kind() != oif.String {
		return r, invalid("id")
	}
	if err := document(member(root, "document")); err != nil {
		return r, err
	}
	if v := member(root, "pages"); !operations.Optional(v) {
		if v.Kind() != oif.Array {
			return r, invalid("pages")
		}
		for _, e := range v.Elements() {
			if n, ok := operations.Int(e); !ok || n < 0 {
				return r, invalid("pages")
			}
		}
	}
	for _, name := range []string{"image_limit", "image_min_size"} {
		if v := member(root, name); !operations.Optional(v) {
			if n, ok := operations.Int(v); !ok || n < 0 {
				return r, invalid(name)
			}
		}
	}
	for _, name := range []string{"include_image_base64", "extract_header", "extract_footer"} {
		if v := member(root, name); !operations.Optional(v) && v.Kind() != oif.Boolean {
			return r, invalid(name)
		}
	}
	if v := member(root, "table_format"); !operations.Optional(v) {
		if v.Kind() != oif.String || (operations.String(v) != "markdown" && operations.String(v) != "html") {
			return r, invalid("table_format")
		}
	}
	return r, nil
}

// document admits only inline document and image URLs. Provider-retained
// file IDs, embedded base64 documents and URL-less forms have no contract.
func document(v oif.Value) error {
	if v.Kind() != oif.Object {
		return invalid("document")
	}
	switch operations.String(member(v, "type")) {
	case "document_url":
		if v := member(v, "document_name"); !operations.Optional(v) && v.Kind() != oif.String {
			return invalid("document.document_name")
		}
		if !remoteURL(member(v, "document_url")) {
			return invalid("document.document_url")
		}
	case "image_url":
		u := member(v, "image_url")
		if u.Kind() == oif.Object {
			u = member(u, "url")
		}
		if !remoteURL(u) {
			return invalid("document.image_url")
		}
	default:
		return invalid("document.type")
	}
	return nil
}

func httpURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func remoteURL(v oif.Value) bool {
	if v.Kind() != oif.String {
		return false
	}
	s := operations.String(v)
	return httpURL(s) || strings.HasPrefix(s, "data:")
}

func parseResult(request oif.Request, source oif.Result) (oif.View, error) {
	if _, err := parseRequest(request); err != nil {
		return nil, err
	}
	r := Result{Source: source}
	root := source.Source().Root()
	fail := func(field, requirement string) (oif.View, error) {
		return r, operations.Violation(field, requirement)
	}
	if member(root, "model").Kind() != oif.String {
		return fail("/model", "ocr_model")
	}
	pages := member(root, "pages")
	if pages.Kind() != oif.Array {
		return fail("/pages", "ocr_pages")
	}
	for i, page := range pages.Elements() {
		path := "/pages/" + strconv.Itoa(i)
		index, ok := operations.Int(member(page, "index"))
		if !ok || index < 0 {
			return fail(path+"/index", "ocr_page_index")
		}
		if member(page, "markdown").Kind() != oif.String {
			return fail(path+"/markdown", "ocr_page_markdown")
		}
	}
	processed, ok := operations.Int(member(member(root, "usage_info"), "pages_processed"))
	if !ok || processed < 0 {
		return fail("/usage_info/pages_processed", "ocr_pages_processed")
	}
	units := strconv.FormatInt(processed, 10)
	r.Usage = &operations.Usage{MediaUnits: &units}
	return r, nil
}

func collectTextField(out *[]operations.Text, pointer string, value oif.Value) error {
	if value.Kind() == oif.String {
		*out = append(*out, operations.Text{Pointer: pointer, Value: operations.String(value)})
		return nil
	}
	if !operations.Inert(value) {
		return conflict(pointer)
	}
	return nil
}

func rejectNonInertMembers(pointer string, value oif.Value) error {
	if operations.Inert(value) {
		return nil
	}
	if value.Kind() != oif.Object {
		return conflict(pointer)
	}
	for _, m := range value.Members() {
		if !operations.Inert(m.Value) {
			return conflict(operations.Pointer(pointer, m.Name))
		}
	}
	return nil
}

func checkPageImages(pointer string, value oif.Value) error {
	if value.Kind() != oif.Array && !operations.Inert(value) {
		return conflict(pointer)
	}
	for j, image := range value.Elements() {
		for _, m := range image.Members() {
			mp := operations.Pointer(pointer+"/"+strconv.Itoa(j), m.Name)
			switch m.Name {
			case "id":
			case "image_base64", "image_annotation":
				if m.Value.Kind() != oif.Null && m.Value.Kind() != oif.Absent {
					return conflict(mp)
				}
			default:
				if !operations.Inert(m.Value) {
					return conflict(mp)
				}
			}
		}
	}
	return nil
}

func collectTableText(out *[]operations.Text, pointer string, value oif.Value) error {
	if value.Kind() != oif.Array && !operations.Inert(value) {
		return conflict(pointer)
	}
	for j, table := range value.Elements() {
		tp := pointer + "/" + strconv.Itoa(j)
		for _, m := range table.Members() {
			mp := operations.Pointer(tp, m.Name)
			switch m.Name {
			case "content":
				if err := collectTextField(out, mp, m.Value); err != nil {
					return err
				}
			case "id", "format":
			default:
				if !operations.Inert(m.Value) {
					return conflict(mp)
				}
			}
		}
	}
	return nil
}

// outputText covers the text the OCR result carries: page markdown and its
// header, footer and table content. Reviewed structural fields pass without
// inspection; anything the contract does not name fails closed unless it
// carries no text.
func outputText(result oif.Result) ([]operations.Text, error) {
	out := []operations.Text{}
	root := result.Source().Root()
	for _, f := range root.Members() {
		switch f.Name {
		case "pages", "model", "usage_info":
		case "document_annotation":
			// Annotation output comes from a second model pass; the policy
			// cannot inspect it.
			if f.Value.Kind() != oif.Null && f.Value.Kind() != oif.Absent {
				return nil, conflict("/document_annotation")
			}
		default:
			if !operations.Inert(f.Value) {
				return nil, conflict(operations.Pointer("", f.Name))
			}
		}
	}
	for i, page := range member(root, "pages").Elements() {
		path := "/pages/" + strconv.Itoa(i)
		for _, f := range page.Members() {
			p := operations.Pointer(path, f.Name)
			var err error
			switch f.Name {
			case "markdown", "header", "footer":
				err = collectTextField(&out, p, f.Value)
			case "index":
			case "dimensions":
				err = rejectNonInertMembers(p, f.Value)
			case "images":
				err = checkPageImages(p, f.Value)
			case "tables":
				err = collectTableText(&out, p, f.Value)
			default:
				if !operations.Inert(f.Value) {
					err = conflict(p)
				}
			}
			if err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
