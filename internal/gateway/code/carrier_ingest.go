package code

import (
	"bytes"
	"crypto/cipher"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/code/carrier"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const encryptedReasoning = "reasoning.encrypted_content"

func (a *codeAttempt) carrierEnabled() bool {
	return a.forwarder != nil && a.forwarder.digester != nil
}

func (a *codeAttempt) carrierKey(target wire.Format) (cipher.AEAD, error) {
	if !a.carrierEnabled() || target != wire.Responses && target != wire.Anthropic {
		return nil, nil
	}
	binding := a.permit.Binding
	return carrier.Key(a.forwarder.digester, binding.RouteID, binding.APIKeyID, string(a.adapter))
}

func includesEncryptedReasoning(doc oif.Document) bool {
	include, _ := doc.Lookup("/include")
	return slices.ContainsFunc(include.Elements(), func(value oif.Value) bool { return wire.StringValue(value) == encryptedReasoning })
}

func historyArrays(doc oif.Document, family wire.Format) iter.Seq2[string, oif.Value] {
	return func(yield func(string, oif.Value) bool) {
		switch family {
		case wire.Responses:
			input, _ := doc.Lookup("/input")
			yield("/input", input)
		case wire.Anthropic:
			messages, _ := doc.Lookup("/messages")
			for i, message := range messages.Elements() {
				if wire.StringValue(wire.Field(message, "role")) == "assistant" && !yield(fmt.Sprintf("/messages/%d/content", i), wire.Field(message, "content")) {
					return
				}
			}
		}
	}
}

func historyEnvelope(family wire.Format, item oif.Value) string {
	kind, _ := wire.FieldString(item, "type")
	switch {
	case family == wire.Anthropic && kind == "thinking":
		return wire.StringValue(wire.Field(item, "signature"))
	case family == wire.Responses && kind == "reasoning":
		return wire.StringValue(wire.Field(item, "encrypted_content"))
	default:
		return ""
	}
}

func (a *codeAttempt) openHistory(key cipher.AEAD, doc oif.Document, family wire.Format) []carrier.Payload {
	if key == nil {
		return nil
	}
	var history []carrier.Payload
	for _, array := range historyArrays(doc, family) {
		for _, item := range array.Elements() {
			p, ok := carrier.Open(key, historyEnvelope(family, item))
			if ok && p.Account == a.permit.Account.ID && p.Model == a.model {
				history = append(history, p)
			}
		}
	}
	return history
}

func rawElements(array oif.Value) []string {
	items := make([]string, array.Len())
	for i := range items {
		items[i] = array.Elem(i).Raw()
	}
	return items
}

func arrayJSON(items []string) string { return "[" + strings.Join(items, ",") + "]" }

func withoutCarrier(body []byte, family wire.Format) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte(carrier.Prefix)) {
		return body, false, nil
	}
	return stripCarrier(body, family)
}

func stripCarrier(body []byte, family wire.Format) ([]byte, bool, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return nil, false, err
	}
	var changes []oif.Change
	for path, array := range historyArrays(doc, family) {
		var kept []string
		for _, item := range array.Elements() {
			if !strings.HasPrefix(historyEnvelope(family, item), carrier.Prefix) {
				kept = append(kept, item.Raw())
			}
		}
		if array.Kind() == oif.Array && len(kept) < array.Len() {
			changes = append(changes, mappedField(path, arrayJSON(kept)))
		}
	}
	if len(changes) == 0 {
		return body, false, nil
	}
	result, err := oif.Apply(doc, changes)
	return result.Bytes(), true, err
}

func isToolUse(block oif.Value) bool { return wire.Field(block, "type").Raw() == `"tool_use"` }

func carriedByCall(history []carrier.Payload) map[string][]string {
	byCall := make(map[string][]string)
	for _, p := range history {
		for _, item := range p.Items {
			byCall[item.Before] = append(byCall[item.Before], string(item.Native))
		}
	}
	return byCall
}

func withCarried(entries []oif.Value, carried func(int, oif.Value) []string) []string {
	return slices.Concat(slices.Collect(func(yield func([]string) bool) {
		for i, entry := range entries {
			if !yield(append(slices.Clone(carried(i, entry)), entry.Raw())) {
				return
			}
		}
	})...)
}

func messageContent(blocks []oif.Value, byCall map[string][]string) []string {
	first := slices.IndexFunc(blocks, isToolUse)
	leading := byCall[wire.StringValue(wire.Field(blocks[first], "id"))]
	return slices.Concat(leading, withCarried(blocks, func(i int, block oif.Value) []string {
		if i == first || !isToolUse(block) {
			return nil
		}
		return byCall[wire.StringValue(wire.Field(block, "id"))]
	}))
}

func attachHistory(doc oif.Document, target wire.Format, history []carrier.Payload) (oif.Document, error) {
	byCall := carriedByCall(history)
	if len(byCall) == 0 {
		return doc, nil
	}
	if target == wire.Responses {
		input, _ := doc.Lookup("/input")
		return oif.Apply(doc, []oif.Change{mappedField("/input", arrayJSON(withCarried(input.Elements(), func(_ int, entry oif.Value) []string {
			if wire.Field(entry, "type").Raw() != `"function_call"` {
				return nil
			}
			return byCall[wire.StringValue(wire.Field(entry, "call_id"))]
		})))})
	}
	messages, _ := doc.Lookup("/messages")
	return oif.Apply(doc, slices.Collect(func(yield func(oif.Change) bool) {
		for i, message := range messages.Elements() {
			blocks := wire.Field(message, "content").Elements()
			carries := slices.ContainsFunc(blocks, func(block oif.Value) bool {
				return isToolUse(block) && len(byCall[wire.StringValue(wire.Field(block, "id"))]) > 0
			})
			if wire.Field(message, "role").Raw() == `"assistant"` && carries && !yield(mappedField(fmt.Sprintf("/messages/%d/content", i), arrayJSON(messageContent(blocks, byCall)))) {
				return
			}
		}
	}))
}

func restoreReasoning(encoded []byte, target wire.Format, history []carrier.Payload) ([]byte, error) {
	if target != wire.Anthropic && len(history) == 0 {
		return encoded, nil
	}
	parsed, err := oif.ParseJSON(encoded, oif.Limits{})
	if err != nil {
		return nil, err
	}
	doc, err := attachHistory(parsed, target, history)
	if err != nil {
		return nil, err
	}
	if thinking, _ := doc.Lookup("/thinking"); target != wire.Anthropic || thinking.Kind() != oif.Object {
		return doc.Bytes(), nil
	}
	messages, _ := doc.Lookup("/messages")
	for _, message := range slices.Backward(messages.Elements()) {
		if wire.Field(message, "role").Raw() != `"assistant"` {
			continue
		}
		content := wire.Field(message, "content")
		first := wire.Field(content.Elem(0), "type").Raw()
		if first != `"thinking"` && first != `"redacted_thinking"` && slices.ContainsFunc(content.Elements(), isToolUse) {
			result, err := oif.Apply(doc, []oif.Change{removeClientField("/thinking")})
			return result.Bytes(), err
		}
		break
	}
	return doc.Bytes(), nil
}
