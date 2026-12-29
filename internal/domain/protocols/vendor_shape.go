package protocols

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func omitUnsupportedFields(family wire.Format, shape vendors.RequestShape, fields Object) (Object, error) {
	if len(shape.Unsupported) == 0 {
		return fields, nil
	}
	hasUnsupported := slices.ContainsFunc(shape.Unsupported, func(name string) bool {
		_, exists := fields[name]
		return exists
	})
	if !hasUnsupported {
		return fields, nil
	}
	filtered := maps.Clone(fields)
	for _, name := range shape.Unsupported {
		if family.Operation() == wire.OperationGeneration && present(fields[name]) && !neutralOpenAIControl(family, name, fields[name]) {
			return nil, unsupported(name)
		}
		delete(filtered, name)
	}
	return filtered, nil
}

func validateProfile(vendor string, family wire.Format, f Object) error {
	name, shape, _ := vendors.Shape(vendor, family.Operation())
	if shape.TextInput && !textInput(f["input"]) {
		return requestError("input", name+" requires text input")
	}
	switch family {
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		if err := validateGeminiContentsObject(f); err != nil {
			return err
		}
	}
	return nil
}

func validateGeminiContentsObject(f Object) error {
	if wrapped := f["generateContentRequest"]; present(wrapped) {
		document, err := oif.ParseJSON(wrapped, oif.Limits{AllowDuplicateKeys: true})
		if err != nil || document.Root().Kind() != oif.Object {
			return requestError("", "expected a JSON object")
		}
		return validateGeminiContents(document.Root())
	}
	rawContents := f["contents"]
	if !present(rawContents) {
		return requestError("contents", "contents must be a non-empty array")
	}
	document, err := oif.ParseJSON(rawContents, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return requestError("contents", "contents must be a non-empty array")
	}
	return validateGeminiContentsArray(document.Root())
}

func textInput(v json.RawMessage) bool {
	document, err := oif.ParseJSON(v, oif.Limits{AllowDuplicateKeys: true})
	return err == nil && textInputValue(document.Root())
}

func textInputValue(v oif.Value) bool {
	if v.Kind() == oif.String {
		return true
	}
	if v.Kind() != oif.Array || v.Len() == 0 {
		return false
	}
	for i := range v.Len() {
		if v.Elem(i).Kind() != oif.String {
			return false
		}
	}
	return true
}

func refuseRewriteConflicts(shape vendors.RequestShape, r *wire.Request) error {
	if len(shape.Rewrites) == 0 {
		return nil
	}
	root := r.OIF().Document().Root()
	for _, rewrite := range shape.Rewrites {
		from, _ := root.Lookup(rewrite.From)
		to, _ := root.Lookup(rewrite.To)
		if wire.Present(from) && wire.Present(to) {
			return requestError(rewrite.From, "Use only one of "+rewrite.From+" and "+rewrite.To)
		}
	}
	return nil
}

func yieldDefaults(shape vendors.RequestShape, r *wire.Request, defaults Object) Object {
	if len(shape.Rewrites) == 0 || len(defaults) == 0 {
		return defaults
	}
	root := r.OIF().Document().Root()
	out := maps.Clone(defaults)
	for _, rewrite := range shape.Rewrites {
		if _, ok := root.Lookup(rewrite.From); ok {
			delete(out, rewrite.To)
		}
		if _, ok := root.Lookup(rewrite.To); ok {
			delete(out, rewrite.From)
		}
	}
	return out
}

// conform drops the fields the vendor documents as having no effect and
// renames the fields it spells differently.
func conform(shape vendors.RequestShape, f Object) {
	for _, field := range shape.Drop {
		delete(f, field)
	}
	for _, rewrite := range shape.Rewrites {
		value, ok := f[rewrite.From]
		if !ok {
			continue
		}
		if rewrite.Value != nil {
			value = rewrite.Value
		}
		f[rewrite.To] = value
		delete(f, rewrite.From)
	}
}
