package guardstream

import (
	"encoding/json"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func (g *Stream) collectBedrock(data []byte, root map[string]json.RawMessage) (bool, error) {
	var event struct {
		Index *int `json:"contentBlockIndex"`
		Start struct {
			Tool *struct{ Name string } `json:"toolUse"`
		} `json:"start"`
		Delta struct {
			Tool *struct{ Input string } `json:"toolUse"`
		} `json:"delta"`
	}
	if json.Unmarshal(data, &event) != nil {
		return false, guardrails.ErrSurface
	}
	if event.Index == nil && (event.Start.Tool != nil || event.Delta.Tool != nil) {
		// Unindexed tool data cannot be associated with an inspected block.
		return false, guardrails.ErrSurface
	}
	if event.Index == nil {
		return false, nil
	}
	touched := false
	id := strconv.Itoa(*event.Index)
	if event.Start.Tool != nil {
		touched = true
		g.tool(id).name = event.Start.Tool.Name
	}
	if event.Delta.Tool != nil {
		touched = true
		g.tool(id).appendArguments(event.Delta.Tool.Input)
	}
	_, start := root["start"]
	_, delta := root["delta"]
	if call := g.calls[id]; !start && !delta && call != nil {
		if call.args.Len() == 0 {
			call.setArguments("{}")
		}
		call.done = true
	}
	return touched, nil
}

func rewriteBedrock(root map[string]any, argument func(string) string) {
	if tool := jsonObject(jsonObject(root["delta"])["toolUse"]); tool != nil {
		tool["input"] = argument(jsonIndex(root["contentBlockIndex"]))
	}
}

func bedrockFields(doc oif.Document) ([]field, error) {
	index, present := wire.FieldCount(doc.Root(), "contentBlockIndex")
	prefix := "bedrock_" + strconv.FormatInt(index, 10) + "_"
	if present && !wire.Present(wire.Field(doc.Root(), "delta")) && !wire.Present(wire.Field(doc.Root(), "start")) {
		return []field{{id: prefix, complete: true}}, nil
	}
	fields := text(doc, prefix+"text", "/delta/text", false)
	return append(fields, text(doc, prefix+"reasoning", "/delta/reasoningContent/text", false)...), nil
}
