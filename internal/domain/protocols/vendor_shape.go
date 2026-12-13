package protocols

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func omitUnsupportedDefaults(family wire.Format, shape vendors.RequestShape, fields Object) Object {
	neutral := func(name string) bool { return neutralOpenAIControl(family, name, fields[name]) }
	if !slices.ContainsFunc(shape.Unsupported, neutral) {
		return fields
	}
	filtered := maps.Clone(fields)
	for _, name := range shape.Unsupported {
		if neutral(name) {
			delete(filtered, name)
		}
	}
	return filtered
}

func validateProfile(vendor string, family wire.Format, f Object) error {
	return validateProfileWith(vendor, family, func(field string) bool {
		return present(f[field])
	}, func() bool {
		return textInput(f["input"])
	})
}

func validateProfileValue(vendor string, family wire.Format, root oif.Value, defaults Object) error {
	return validateProfileWith(vendor, family, func(field string) bool {
		if value, ok := root.Lookup(field); ok {
			return wire.Present(value)
		}
		return present(defaults[field])
	}, func() bool {
		if input, ok := root.Lookup("input"); ok {
			return textInputValue(input)
		}
		return textInput(defaults["input"])
	})
}

func validateProfileWith(vendor string, family wire.Format, hasField func(string) bool, checkTextInput func() bool) error {
	operation := family.Operation()
	if !vendors.Serves(vendor, operation) {
		return requestError("operation", "Operation is outside the configured vendor contract")
	}
	name, shape, _ := vendors.Shape(vendor, operation)
	for _, field := range shape.Unsupported {
		if hasField(field) {
			return requestError(field, name+" cannot represent "+field)
		}
	}
	if shape.TextInput && !checkTextInput() {
		return requestError("input", name+" requires text input")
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
