package protocols

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

type nativePatch struct {
	doc    oif.Document
	root   oif.Value
	set    map[string]string
	remove map[string]bool
	nested map[string]map[string]string
}

func newNativePatch(doc oif.Document) *nativePatch {
	return &nativePatch{doc: doc, root: doc.Root()}
}

func (p *nativePatch) exists(key string) bool {
	if p.remove[key] {
		return false
	}
	if _, ok := p.set[key]; ok {
		return true
	}
	_, ok := p.root.Lookup(key)
	return ok
}

func (p *nativePatch) rawValue(key string) (string, bool) {
	if p.remove[key] {
		return "", false
	}
	if v, ok := p.set[key]; ok {
		return v, true
	}
	v, ok := p.root.Lookup(key)
	if !ok {
		return "", false
	}
	if subs := p.nested[key]; len(subs) > 0 && v.Kind() == oif.Object {
		obj, err := object(v.Bytes())
		if err == nil {
			for k, sub := range subs {
				obj[k] = json.RawMessage(sub)
			}
			return string(raw(obj)), true
		}
	}
	return v.Raw(), true
}

func (p *nativePatch) present(key string) bool {
	if p.remove[key] {
		return false
	}
	if v, ok := p.set[key]; ok {
		return present(json.RawMessage(v))
	}
	v, ok := p.root.Lookup(key)
	return ok && wire.Present(v)
}

func (p *nativePatch) setTop(key, rawJSON string) {
	delete(p.remove, key)
	delete(p.nested, key)
	if p.set == nil {
		p.set = make(map[string]string)
	}
	p.set[key] = rawJSON
}

func (p *nativePatch) removeTop(key string) {
	delete(p.set, key)
	delete(p.nested, key)
	if _, ok := p.root.Lookup(key); ok {
		if p.remove == nil {
			p.remove = make(map[string]bool)
		}
		p.remove[key] = true
	}
}

func (p *nativePatch) setNested(parent, child, rawJSON string) {
	if existing, ok := p.set[parent]; ok {
		obj, err := object(json.RawMessage(existing))
		if err != nil {
			obj = Object{}
		}
		obj[child] = json.RawMessage(rawJSON)
		p.set[parent] = string(raw(obj))
		return
	}
	if p.nested == nil {
		p.nested = make(map[string]map[string]string)
	}
	if p.nested[parent] == nil {
		p.nested[parent] = make(map[string]string)
	}
	p.nested[parent][child] = rawJSON
}

func (p *nativePatch) conform(shape vendors.RequestShape) {
	for _, field := range shape.Drop {
		p.removeTop(field)
	}
	for _, rewrite := range shape.Rewrites {
		val, ok := p.rawValue(rewrite.From)
		if !ok {
			continue
		}
		if rewrite.Value != nil {
			val = string(rewrite.Value)
		}
		p.setTop(rewrite.To, val)
		p.removeTop(rewrite.From)
	}
}

func (p *nativePatch) changes() []oif.Change {
	total := len(p.set) + len(p.remove)
	for _, subs := range p.nested {
		total += len(subs)
	}
	if total == 0 {
		return nil
	}
	changes := make([]oif.Change, 0, total)
	for key, val := range p.set {
		changes = append(changes, oif.Change{
			Pointer: oif.Pointer("", key),
			Value:   val,
			Origin:  oif.TransformedMapping,
			Reason:  "transformed route codec",
		})
	}
	for key := range p.remove {
		changes = append(changes, oif.Change{
			Pointer: oif.Pointer("", key),
			Remove:  true,
			Origin:  oif.TransformedMapping,
			Reason:  "transformed route codec",
		})
	}
	for parent, subs := range p.nested {
		parentPtr := oif.Pointer("", parent)
		for child, val := range subs {
			changes = append(changes, oif.Change{
				Pointer: oif.Pointer(parentPtr, child),
				Value:   val,
				Origin:  oif.TransformedMapping,
				Reason:  "transformed route codec",
			})
		}
	}
	slices.SortFunc(changes, func(a, b oif.Change) int {
		return strings.Compare(a.Pointer, b.Pointer)
	})
	return changes
}

func patchNativeTarget(r *wire.Request, vendor, model string, shape vendors.RequestShape, defaults Object, applied *[]oif.Provenance) (oif.Document, error) {
	if err := refuseRewriteConflicts(shape, r); err != nil {
		return oif.Document{}, err
	}
	sourceDefaults := yieldDefaults(shape, r, defaults)
	p := newNativePatch(r.OIF().Document())

	recordDefault := func(pointer string) {
		if applied != nil {
			*applied = append(*applied, oif.Provenance{
				Pointer: pointer,
				Origin:  oif.ProviderDefault,
				Reason:  "absent caller field inherited provider default",
			})
		}
	}

	if r.Family.Surface() != "openai" {
		for key, value := range sourceDefaults {
			current, exists := p.root.Lookup(key)
			if !exists {
				p.setTop(key, string(value))
				recordDefault(oif.Pointer("", key))
				continue
			}
			if key == "generationConfig" && wire.Present(current) && current.Kind() == oif.Object {
				if fallback, err := object(value); err == nil {
					for k, v := range fallback {
						if _, ok := current.Lookup(k); !ok {
							p.setNested("generationConfig", k, string(v))
							recordDefault(oif.Pointer("/generationConfig", k))
						}
					}
				}
			}
		}
	} else {
		if err := patchOpenAINative(r, model, sourceDefaults, p, recordDefault); err != nil {
			return oif.Document{}, err
		}
	}

	if err := patchOmitUnsupported(r.Family, shape, p); err != nil {
		return oif.Document{}, err
	}
	if err := validateProfilePatch(vendor, r.Family, p); err != nil {
		return oif.Document{}, err
	}

	if r.Family.Surface() != "gemini" {
		if r.Family.Surface() != "openai" {
			p.setTop("model", string(raw(model)))
		}
	} else if p.present("generateContentRequest") {
		p.setNested("generateContentRequest", "model", string(raw("models/"+strings.TrimPrefix(model, "models/"))))
	}

	if r.Family == wire.Rerank {
		patchRerank(vendor, p)
	} else {
		p.conform(shape)
	}

	return oif.ApplySorted(r.OIF().Document(), p.changes())
}

func patchOpenAINative(r *wire.Request, upstreamModel string, defaults Object, p *nativePatch, recordDefault func(string)) error {
	for name, value := range defaults {
		if _, exists := p.root.Lookup(name); !exists {
			p.setTop(name, string(value))
		}
	}
	if r.Family == wire.Chat {
		maxTokens, hasMax := p.root.Lookup("max_tokens")
		maxCompletion, hasMaxCompletion := p.root.Lookup("max_completion_tokens")
		// Drop only defaults or nulls. Keep conflicting caller limits visible
		// to ValidateWithChanges so an unvalidated request fails locally.
		switch {
		case hasMax && !wire.Present(maxCompletion):
			p.removeTop("max_completion_tokens")
		case hasMaxCompletion && !wire.Present(maxTokens):
			p.removeTop("max_tokens")
		}
	}
	if r.Family == wire.Responses || r.Family == wire.InputTokens {
		for _, name := range []string{"previous_response_id", "conversation", "background", "store"} {
			if _, injected := defaults[name]; injected {
				if _, caller := p.root.Lookup(name); !caller {
					return &wire.RequestError{Code: "unsupported_stateful_reference", Message: "Provider defaults cannot supply " + name + ".", Param: name}
				}
			}
		}
	}
	for name := range defaults {
		if _, caller := p.root.Lookup(name); !caller && p.exists(name) {
			recordDefault(oif.Pointer("", name))
		}
	}
	if len(defaults) > 0 || !r.IsValidated() {
		var setRaw map[string]json.RawMessage
		if len(p.set) > 0 {
			setRaw = make(map[string]json.RawMessage, len(p.set))
			for k, v := range p.set {
				setRaw[k] = json.RawMessage(v)
			}
		}
		if err := openai.ValidateWithChanges(r, setRaw, p.remove); err != nil {
			return err
		}
	}
	encodedModel, err := json.Marshal(upstreamModel)
	if err != nil {
		return err
	}
	p.setTop("model", string(encodedModel))
	if r.Family == wire.Responses || r.Family == wire.InputTokens {
		if text, ok := p.stringValue("input"); ok {
			encoded, _ := json.Marshal([]map[string]any{{
				"type": "message", "role": "user",
				"content": []map[string]string{{"type": "input_text", "text": text}},
			}})
			p.setTop("input", string(encoded))
		}
	}
	if r.Stream && (r.Family == wire.Chat || r.Family == wire.Completions) {
		if soRaw, inSet := p.set["stream_options"]; inSet {
			if !present(json.RawMessage(soRaw)) {
				p.setTop("stream_options", `{"include_usage":true}`)
			} else {
				options, err := openai.ParseObject(json.RawMessage(soRaw))
				if err != nil {
					return err
				}
				options["include_usage"] = json.RawMessage("true")
				encoded, err := json.Marshal(options)
				if err != nil {
					return err
				}
				p.setTop("stream_options", string(encoded))
			}
		} else if soVal, exists := p.root.Lookup("stream_options"); exists && !p.remove["stream_options"] && wire.Present(soVal) {
			if soVal.Kind() != oif.Object {
				if _, err := openai.ParseObject(soVal.Bytes()); err != nil {
					return err
				}
			}
			p.setNested("stream_options", "include_usage", "true")
		} else {
			p.setTop("stream_options", `{"include_usage":true}`)
		}
	}
	return nil
}

func (p *nativePatch) stringValue(key string) (string, bool) {
	if p.remove[key] {
		return "", false
	}
	if v, ok := p.set[key]; ok {
		var text string
		if json.Unmarshal([]byte(v), &text) == nil {
			return text, true
		}
		return "", false
	}
	v, ok := p.root.Lookup(key)
	if !ok || v.Kind() != oif.String {
		return "", false
	}
	return v.Chars()
}

func patchOmitUnsupported(family wire.Format, shape vendors.RequestShape, p *nativePatch) error {
	if len(shape.Unsupported) == 0 {
		return nil
	}
	for _, name := range shape.Unsupported {
		rawVal, exists := p.rawValue(name)
		if !exists {
			continue
		}
		rawBytes := json.RawMessage(rawVal)
		if family.Operation() == wire.OperationGeneration && present(rawBytes) && !neutralOpenAIControl(family, name, rawBytes) {
			return unsupported(name)
		}
		p.removeTop(name)
	}
	return nil
}

func validateProfilePatch(vendor string, family wire.Format, p *nativePatch) error {
	name, shape, _ := vendors.Shape(vendor, family.Operation())
	if !shape.TextInput {
		return nil
	}
	if p.remove["input"] {
		return requestError("input", name+" requires text input")
	}
	if inRaw, inSet := p.set["input"]; inSet {
		if !textInput(json.RawMessage(inRaw)) {
			return requestError("input", name+" requires text input")
		}
		return nil
	}
	inVal, _ := p.root.Lookup("input")
	if !textInputValue(inVal) {
		return requestError("input", name+" requires text input")
	}
	return nil
}

func patchRerank(vendor string, p *nativePatch) {
	p.removeTop("stream")
	var docsLen int
	if docsRaw, inSet := p.set["documents"]; inSet {
		docsLen = len(arr(json.RawMessage(docsRaw)))
	} else if !p.remove["documents"] {
		if dv, ok := p.root.Lookup("documents"); ok && dv.Kind() == oif.Array {
			docsLen = dv.Len()
		}
	}
	if docsLen > 0 {
		if topNRaw, ok := p.rawValue("top_n"); ok && present(json.RawMessage(topNRaw)) {
			if topN, ok := count(json.RawMessage(topNRaw)); ok && topN > int64(docsLen) {
				p.setTop("top_n", string(raw(docsLen)))
			}
		}
	}
	if _, shape, reviewed := vendors.Shape(vendor, "rerank"); reviewed {
		p.conform(shape)
	}
}
