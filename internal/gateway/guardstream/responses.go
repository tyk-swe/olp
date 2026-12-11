package guardstream

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type responsesItem struct{ ID, Type, Name, Arguments string }

func (g *Stream) collectResponses(data []byte) (bool, error) {
	var event struct {
		Type, Delta string
		ItemID      string        `json:"item_id"`
		Arguments   string        `json:"arguments"`
		Item        responsesItem `json:"item"`
		Response    struct {
			Output []responsesItem `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &event) != nil {
		return false, guardrails.ErrSurface
	}
	touched := false
	if event.Item.Type == "function_call" {
		touched = true
		call := g.tool(event.Item.ID)
		call.name = event.Item.Name
		if event.Item.Arguments != "" {
			call.setArguments(event.Item.Arguments)
		}
		if event.Type == "response.output_item.done" {
			call.done = true
		}
	}
	if event.Type == "response.function_call_arguments.delta" {
		touched = true
		call := g.tool(event.ItemID)
		call.appendArguments(event.Delta)
		call.chunks = true
	}
	if event.Type == "response.function_call_arguments.done" {
		touched = true
		call := g.tool(event.ItemID)
		call.setArguments(event.Arguments)
		call.done = true
	}
	// Terminal responses repeat full tool calls, even when their deltas
	// and output_item.done frames have already been inspected and emitted.
	for _, item := range event.Response.Output {
		if item.Type == "function_call" {
			touched = true
			call := g.tool(item.ID)
			call.name, call.done = item.Name, true
			call.setArguments(item.Arguments)
		}
	}
	return touched, nil
}

func (g *Stream) rewriteResponses(root map[string]any, argument func(string) string) {
	typ, id := jsonText(root["type"]), jsonText(root["item_id"])
	if typ == "response.function_call_arguments.delta" && g.calls[id] != nil {
		root["delta"] = argument(id)
	}
	if typ == "response.function_call_arguments.done" && g.calls[id] != nil {
		root["arguments"] = g.calls[id].arguments()
	}
	if item := jsonObject(root["item"]); item != nil && jsonText(item["type"]) == "function_call" {
		if call := g.calls[jsonText(item["id"])]; call != nil {
			item["arguments"] = ""
			if typ == "response.output_item.done" || !call.chunks {
				item["arguments"] = call.arguments()
			}
		}
	}
	for _, value := range jsonArray(jsonObject(root["response"])["output"]) {
		item := jsonObject(value)
		if call := g.calls[jsonText(item["id"])]; call != nil && jsonText(item["type"]) == "function_call" {
			item["arguments"] = call.arguments()
		}
	}
}

func responsesItemFields(doc oif.Document, item oif.Value, prefix, pointer string) []field {
	var fields []field
	for j := range wire.Field(item, "content").Elements() {
		for _, key := range []string{"text", "refusal"} {
			fields = append(fields, text(doc, prefix+strconv.Itoa(j)+"_"+key, pointer+"/content/"+strconv.Itoa(j)+"/"+key, true)...)
		}
	}
	for j := range wire.Field(item, "summary").Elements() {
		fields = append(fields, text(doc, prefix+strconv.Itoa(j)+"_summary", pointer+"/summary/"+strconv.Itoa(j)+"/text", true)...)
	}
	return fields
}

func responsesFields(doc oif.Document) ([]field, error) {
	root := doc.Root()
	event, _ := wire.FieldString(root, "type")
	outputIndex, _ := wire.FieldCount(root, "output_index")
	contentIndex, _ := wire.FieldCount(root, "content_index")
	summaryIndex, _ := wire.FieldCount(root, "summary_index")
	prefix := "responses_" + strconv.FormatInt(outputIndex, 10) + "_"
	id := prefix + strconv.FormatInt(contentIndex, 10)
	summary := prefix + strconv.FormatInt(summaryIndex, 10) + "_summary"
	var fields []field
	switch event {
	case "response.output_text.delta", "response.reasoning_text.delta":
		fields = text(doc, id+"_text", "/delta", false)
	case "response.reasoning_summary_text.delta":
		fields = text(doc, summary, "/delta", false)
	case "response.refusal.delta":
		fields = text(doc, id+"_refusal", "/delta", false)
	case "response.output_text.done", "response.reasoning_text.done":
		fields = text(doc, id+"_text", "/text", true)
	case "response.reasoning_summary_text.done":
		fields = text(doc, summary, "/text", true)
	case "response.refusal.done":
		fields = text(doc, id+"_refusal", "/refusal", true)
	}
	if event == "response.reasoning_summary_part.added" || event == "response.reasoning_summary_part.done" {
		fields = append(fields, text(doc, summary, "/part/text", true)...)
	} else {
		for _, key := range []string{"text", "refusal"} {
			fields = append(fields, text(doc, id+"_"+key, "/part/"+key, true)...)
		}
	}
	fields = append(fields, responsesItemFields(doc, wire.Field(root, "item"), prefix, "/item")...)
	output := wire.Field(wire.Field(root, "response"), "output")
	for i, item := range output.Elements() {
		fields = append(fields, responsesItemFields(doc, item, "responses_"+strconv.Itoa(i)+"_", "/response/output/"+strconv.Itoa(i))...)
	}
	if strings.HasSuffix(event, ".done") || wire.IsTerminalResponseEvent(event) {
		for i := range fields {
			fields[i].complete = fields[i].snapshot
		}
	}
	return fields, nil
}
