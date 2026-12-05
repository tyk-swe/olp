package guardstream

import (
	"cmp"
	"encoding/json"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func (g *Stream) collectGemini(data []byte) (bool, error) {
	var event struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Function *struct {
						Name string
						Args json.RawMessage
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if json.Unmarshal(data, &event) != nil {
		return false, guardrails.ErrSurface
	}
	touched := false
	for i, candidate := range event.Candidates {
		for j, part := range candidate.Content.Parts {
			if part.Function == nil {
				continue
			}
			touched = true
			call := g.tool(strconv.Itoa(i) + "_" + strconv.Itoa(j))
			call.name, call.done = part.Function.Name, true
			call.setArguments(cmp.Or(string(part.Function.Args), "{}"))
		}
	}
	return touched, nil
}

func (g *Stream) rewriteGemini(root map[string]any) error {
	for ci, value := range jsonArray(root["candidates"]) {
		content := jsonObject(jsonObject(value)["content"])
		for pi, value := range jsonArray(content["parts"]) {
			fn := jsonObject(jsonObject(value)["functionCall"])
			if fn == nil {
				continue
			}
			var args any
			if decodeJSON([]byte(g.calls[strconv.Itoa(ci)+"_"+strconv.Itoa(pi)].arguments()), &args) != nil {
				return guardrails.ErrSurface
			}
			fn["args"] = args
		}
	}
	return nil
}

func geminiFields(doc oif.Document, translated bool) ([]field, error) {
	var fields []field
	candidates, _ := doc.Root().Lookup("candidates")
	for i, candidate := range candidates.Elements() {
		prefix := "gemini_" + index(candidate, i) + "_"
		content, _ := candidate.Lookup("content")
		parts, _ := content.Lookup("parts")
		for j, part := range parts.Elements() {
			id := prefix + strconv.Itoa(j)
			if translated {
				id = prefix + "text"
				if value, ok := part.Lookup("thought"); ok && value.Raw() == "true" {
					id = prefix + "reasoning"
				}
			}
			pointer := "/candidates/" + strconv.Itoa(i) + "/content/parts/" + strconv.Itoa(j) + "/text"
			if translated {
				fields = append(fields, groupedText(doc, id, pointer, false, prefix)...)
			} else {
				fields = append(fields, text(doc, id, pointer, false)...)
			}
		}
		if reason, ok := candidate.Lookup("finishReason"); ok && reason.Kind() == oif.String {
			fields = append(fields, field{id: prefix, complete: true})
		}
	}
	return fields, nil
}
