package protocols

import (
	"encoding/json"
	"maps"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func validateProfile(vendor string, family wire.Format, f Object) error {
	operation := family.Operation()
	if !vendors.Serves(vendor, operation) {
		return requestError("operation", "Operation is outside the configured vendor contract")
	}
	name, shape, _ := vendors.Shape(vendor, operation)
	for _, field := range shape.Unsupported {
		if present(f[field]) {
			return requestError(field, name+" cannot represent "+field)
		}
	}
	if shape.TextInput {
		if !textInput(f["input"]) {
			return requestError("input", name+" requires text input")
		}
	}
	return nil
}

func validateProfileValue(vendor string, family wire.Format, root oif.Value, defaults Object) error {
	operation := family.Operation()
	if !vendors.Serves(vendor, operation) {
		return requestError("operation", "Operation is outside the configured vendor contract")
	}
	name, shape, _ := vendors.Shape(vendor, operation)
	for _, f := range shape.Unsupported {
		if v, ok := root.Lookup(f); ok {
			if presentValue(v) {
				return requestError(f, name+" cannot represent "+f)
			}
			continue
		}
		if present(defaults[f]) {
			return requestError(f, name+" cannot represent "+f)
		}
	}
	if shape.TextInput {
		in, ok := root.Lookup("input")
		if !ok {
			if !textInput(defaults["input"]) {
				return requestError("input", name+" requires text input")
			}
		} else if !textInputValue(in) {
			return requestError("input", name+" requires text input")
		}
	}
	return nil
}

func textInput(v json.RawMessage) bool {
	document, err := oif.ParseJSON(v, oif.Limits{})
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
		if presentValue(from) && presentValue(to) {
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
