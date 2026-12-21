package estimate

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const (
	ImageTokens         = 1000
	MediaTokens         = 2000
	DefaultOutputTokens = 4096
	MaxTokens           = 1<<53 - 1
)

const retainBytes = ExactBytes + 2*scanWindow

type segment struct {
	text      string
	rest      int64
	heuristic int64
	category  category
}

type input struct {
	breakdown    *inputBreakdown
	text         []segment
	kept, retain int
	bytes        int64
	heuristic    int64
	roles        []string
	messages     int
	names        int
	flat         int64
	approx       bool
}

func (in *input) addText(text string, view bool, part category) {
	if text == "" {
		return
	}
	charge := heuristicTokens(text)
	if in.breakdown != nil {
		in.breakdown.heuristic[part] = addBounded(in.breakdown.heuristic[part], charge)
	} else {
		part = unclassified
	}
	in.heuristic = addBounded(in.heuristic, charge)
	in.bytes += int64(len(text))
	retain := retainBytes
	if in.retain > 0 {
		retain = in.retain
	}
	room := retain - in.kept
	if room >= len(text) {
		if view {
			text = strings.Clone(text)
		}
		in.text = append(in.text, segment{text: text, heuristic: charge, category: part})
		in.kept += len(text)
		return
	}
	if room > 0 {
		prefix := strings.Clone(prefixOf(text, room))
		if in.breakdown != nil && prefix == "" {
			in.breakdown.overflow[part] += int64(len(text))
		}
		in.text = append(in.text, segment{text: prefix, rest: int64(len(text) - len(prefix)), heuristic: charge, category: part})
		in.kept = retain
		return
	}
	if in.breakdown != nil {
		in.breakdown.overflow[part] += int64(len(text))
	}
	if n := len(in.text); n > 0 && in.text[n-1].text == "" {
		last := &in.text[n-1]
		last.rest += int64(len(text))
		last.heuristic = addBounded(last.heuristic, charge)
		return
	}
	in.text = append(in.text, segment{rest: int64(len(text)), heuristic: charge})
}

func (in *input) addFlat(tokens int64, part category) {
	in.flat = addBounded(in.flat, tokens)
	if in.breakdown != nil {
		in.breakdown.flat[part] = addBounded(in.breakdown.flat[part], tokens)
	}
}

func (in *input) addMedia(tokens int64) {
	in.addFlat(tokens, media)
	in.approx = true
}

func (in *input) empty() bool {
	return len(in.text) == 0 && len(in.roles) == 0 && in.messages == 0 && in.flat == 0
}

func (in *input) equal(other *input) bool {
	if (in.breakdown == nil) != (other.breakdown == nil) {
		return false
	}
	if in.breakdown != nil && *in.breakdown != *other.breakdown {
		return false
	}
	if in.flat != other.flat || in.approx != other.approx || in.messages != other.messages || in.names != other.names ||
		in.bytes != other.bytes || len(in.text) != len(other.text) || len(in.roles) != len(other.roles) {
		return false
	}
	if slices.Equal(in.text, other.text) && slices.Equal(in.roles, other.roles) {
		return true
	}
	if in.bytes+roleBytes(in.roles) > ExactBytes {
		return false
	}
	return sameElements(in.text, other.text, compareSegments) &&
		sameElements(in.roles, other.roles, strings.Compare)
}

func compareSegments(a, b segment) int {
	if a.category != b.category {
		return int(a.category) - int(b.category)
	}
	return strings.Compare(a.text, b.text)
}

func sameElements[T comparable](a, b []T, compare func(T, T) int) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, compare)
	slices.SortFunc(b, compare)
	return slices.Equal(a, b)
}

func roleBytes(roles []string) int64 {
	var n int64
	for _, role := range roles {
		n += int64(len(role))
	}
	return n
}

type walker struct {
	in       *input
	category category
}

func (w walker) with(part category) walker { return walker{in: w.in, category: part} }

var promptFields = []string{
	"messages", "input", "instructions", "system", "contents", "systemInstruction", "generateContentRequest", "tools",
	"toolConfig", "response_format", "text", "output_config", "output_format", "generationConfig", "outputConfig",
}

var promptMembers = map[string][]string{
	"generationConfig": responseSchemas,
	"response_format":  {"json_schema"},
	"text":             {"format"},
	"output_config":    {"format"},
	"output_format":    {"schema"},
	"outputConfig":     {"textFormat"},
}

var responseSchemas = []string{"responseSchema", "responseJsonSchema"}

func requestFields(request *wire.Request) func(string) node {
	root := request.OIF().Document().Root()
	return func(name string) node {
		v, _ := root.Lookup(name)
		return valueNode(v)
	}
}

func walkInput(in *input, family wire.Format, field func(string) node) {
	w := walker{in: in}
	dialogue := w.with(conversation)
	definitions := w.with(toolSchemas)
	switch family {
	case wire.Completions:
		dialogue.embedding(field("prompt"))
	case wire.Chat:
		dialogue.items(field("messages"))
	case wire.Embeddings:
		w.embedding(field("input"))
	case wire.GeminiEmbeddings:
		w.dialect(field("content"))
	case wire.GeminiEmbeddingsBatch:
		w.dialect(field("requests"))
	case wire.VertexEmbeddings:
		w.dialect(field("instances"))
	case wire.BedrockEmbeddings:
		w.text(field("inputText"))
	case wire.Rerank:
		w.text(field("query"))
		for _, document := range field("documents").elements() {
			if !w.text(document) {
				w.schema(document)
			}
		}
	case wire.BedrockRerank:
		for _, query := range field("queries").elements() {
			w.text(query.object().get("textQuery").object().get("text"))
		}
		for _, source := range field("sources").elements() {
			inline := source.object().get("inlineDocumentSource").object()
			w.text(inline.get("textDocument").object().get("text"))
		}
	case wire.BedrockCount:
		converse := field("input").object().get("converse").object()
		dialogue.dialectMessages(converse.get("messages"))
		w.with(instructions).dialectSystem(converse.get("system"))
		definitions.schema(converse.get("toolConfig"))
	case wire.Moderation:
		dialogue.content(field("input"))
	case wire.Responses, wire.InputTokens:
		dialogue.items(field("input"))
		w.with(instructions).instructions(field("instructions"))
	}
	if family.Surface() != "openai" {
		dialogue.dialectMessages(field("messages"))
		w.with(instructions).dialectSystem(field("system"))
		dialogue.dialectMessages(field("contents"))
		w.with(instructions).dialectSystem(field("systemInstruction"))
		dialogue.dialectRequest(field("generateContentRequest"))
		switch family {
		case wire.MistralFIM:
			dialogue.text(field("prompt"))
			dialogue.text(field("suffix"))
		case wire.CohereChat:
			w.schema(field("documents"))
		}
		definitions.schema(field("tools"))
		if family.Surface() == "bedrock" {
			definitions.schema(field("toolConfig"))
		}
		w.structured(family, field)
		return
	}
	definitions.tools(field("tools"))
	w.structured(family, field)
}

func (w walker) structured(family wire.Format, field func(string) node) {
	switch family {
	case wire.Chat:
		w.schema(field("response_format").object().get("json_schema").object().get("schema"))
	case wire.Responses, wire.InputTokens:
		w.schema(field("text").object().get("format").object().get("schema"))
	}
	switch family.Surface() {
	case "anthropic":
		w.schema(field("output_config").object().get("format").object().get("schema"))
		w.schema(field("output_format").object().get("schema"))
	case "gemini":
		w.generationConfig(field("generationConfig"))
	case "bedrock":
		schema := field("outputConfig").object().get("textFormat").object().get("structure").object().get("jsonSchema").object().get("schema")
		if !w.toolText(schema) {
			w.schema(schema)
		}
	}
}

func (w walker) generationConfig(n node) {
	config := n.object()
	for _, member := range responseSchemas {
		w.schema(config.get(member))
	}
}

func (w walker) text(n node) bool {
	text, view, ok := n.text()
	if ok {
		w.in.addText(text, view, w.category)
	}
	return ok
}

func (w walker) toolText(n node) bool {
	ok := w.text(n)
	if ok {
		w.in.approx = true
	}
	return ok
}

func (w walker) items(n node) {
	if w.text(n) {
		w.in.messages++
		w.in.roles = append(w.in.roles, "user")
		return
	}
	for _, n := range n.elements() {
		item := n.object()
		if !item.exists() {
			continue
		}
		w.message(item)
		parts := w.with(itemCategory(item))
		calls := w.with(toolCallsResults)
		if item.get("type").source() == `"reasoning"` {
			w.with(unclassified).reasoning(item)
		}
		if text := wire.ChatReasoningText(item.value); text != "" {
			w.in.addText(text, true, unclassified)
			w.in.approx = true
		}
		parts.content(item.get("content"))
		calls.content(item.get("output"))
		parts.text(item.get("name"))
		for _, name := range [...]string{"tool_call_id", "call_id", "arguments"} {
			calls.toolText(item.get(name))
		}
		for _, n := range item.get("tool_calls").elements() {
			call := n.object()
			if function := call.get("function").object(); function.exists() {
				call = function
			}
			calls.toolText(call.get("name"))
			calls.toolText(call.get("arguments"))
		}
	}
}

func (w walker) reasoning(item object) {
	for _, n := range item.get("summary").elements() {
		w.toolText(n.object().get("text"))
	}
	w.in.approx = true
}

func (w walker) message(item object) {
	w.in.messages++
	if role, ok := roleOf(item.get("role")); ok {
		w.in.roles = append(w.in.roles, role)
	}
	if _, _, ok := item.get("name").text(); ok {
		w.in.names++
	}
}

func roleOf(n node) (string, bool) {
	switch n.source() {
	case `"user"`:
		return "user", true
	case `"assistant"`:
		return "assistant", true
	case `"system"`:
		return "system", true
	case `"tool"`:
		return "tool", true
	case `"developer"`:
		return "developer", true
	}
	text, _, ok := n.text()
	return text, ok
}

func (w walker) instructions(n node) {
	if text, view, ok := n.text(); ok && text != "" {
		w.in.addText(text, view, w.category)
		w.in.messages++
		w.in.roles = append(w.in.roles, "system")
	}
}

func (w walker) content(n node) {
	if w.text(n) {
		return
	}
	for _, n := range n.elements() {
		part := n.object()
		if !part.exists() {
			w.text(n)
			continue
		}
		kind, _, _ := part.get("type").text()
		switch kind {
		case "image_url", "input_image":
			w.in.addMedia(ImageTokens)
		case "input_audio", "input_file", "file":
			w.in.addMedia(MediaTokens)
		default:
			w.text(part.get("text"))
			w.text(part.get("refusal"))
		}
	}
}

func (w walker) tools(n node) {
	for _, n := range n.elements() {
		tool := n.object()
		if function := tool.get("function").object(); function.exists() {
			tool = function
		}
		w.toolText(tool.get("name"))
		w.toolText(tool.get("description"))
		w.schema(tool.get("parameters"))
	}
}

func (w walker) schema(n node) {
	if raw, ok := n.compactDocumentRaw(); ok {
		if raw != "" {
			w.in.addText(raw, true, w.category)
			w.in.approx = true
		}
		return
	}
	if text := schemaText(n.bytes()); text != "" {
		w.in.addText(text, false, w.category)
		w.in.approx = true
	}
}

func schemaText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if isCompactJSON(raw) && json.Valid(raw) {
		return string(raw)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return ""
	}
	return compact.String()
}

func (w walker) embedding(n node) {
	if w.text(n) {
		return
	}
	for _, item := range n.elements() {
		var token uint32
		if json.Unmarshal(item.bytes(), &token) == nil {
			w.in.addFlat(1, w.category)
		} else {
			w.embedding(item)
		}
	}
}
