package code

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type customToolNames []string

func responseCustomTools(family wire.Format, names []string) customToolNames {
	if family != wire.Responses {
		return nil
	}
	return names
}

func (names customToolNames) matches(item oif.Value) bool {
	if wire.Field(item, "type").Raw() != `"function_call"` {
		return false
	}
	_, ok := slices.BinarySearch(names, wire.StringValue(wire.Field(item, "name")))
	return ok
}

func customInputChanges(item oif.Value, path, kind string, opening bool) ([]oif.Change, error) {
	input, err := customCallInput(item, opening)
	if err != nil {
		return nil, err
	}
	return []oif.Change{mappedField(path+"/type", wire.QuoteJSON(kind)), removeClientField(path + "/arguments"), mappedField(path+"/input", input)}, nil
}

func customCallInput(item oif.Value, opening bool) (string, error) {
	if opening {
		return `""`, nil
	}
	args, err := oif.ParseJSONString(wire.StringValue(wire.Field(item, "arguments")), oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return "", err
	}
	value := wire.Field(args.Root(), "input")
	if value.Kind() != oif.String {
		return "", errors.New("custom tool arguments require a string input")
	}
	return value.Raw(), nil
}

func (names customToolNames) outputChanges(doc oif.Document, path string) ([]oif.Change, error) {
	output, _ := doc.Lookup(path)
	items := output.Elements()
	changes := make([][]oif.Change, len(items))
	for i, item := range items {
		if !names.matches(item) {
			continue
		}
		fields, err := customInputChanges(item, fmt.Sprintf("%s/%d", path, i), "custom_tool_call", false)
		if err != nil {
			return nil, err
		}
		changes[i] = fields
	}
	return slices.Concat(changes...), nil
}

func (names customToolNames) replyBody(completion *wire.Completion, stream bool, upstreamErr error) ([]byte, error) {
	if upstreamErr != nil || stream {
		return nil, upstreamErr
	}
	if len(names) == 0 {
		return completion.Body, nil
	}
	doc, err := oif.ParseJSON(completion.Body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, err
	}
	changes, changesErr := names.outputChanges(doc, "/output")
	if changesErr != nil {
		return nil, changesErr
	}
	result, applyErr := oif.Apply(doc, changes)
	return result.Bytes(), applyErr
}

type customToolStream struct {
	names customToolNames
	items map[string]bool
}

type customEvent struct {
	kind     string
	opened   string
	changes  []oif.Change
	suppress bool
}

func (names customToolNames) emitter(emit wire.Emit) wire.Emit {
	if len(names) == 0 {
		return emit
	}
	stream := customToolStream{names: names, items: make(map[string]bool)}
	var skipped int64
	return func(frame []byte) error {
		header, data, found := bytes.Cut(frame, []byte("\ndata: "))
		if !found {
			return emit(frame)
		}
		kind := string(bytes.TrimPrefix(header, []byte("event: ")))
		switch kind {
		case "response.output_item.added", "response.output_item.done", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.completed", "response.incomplete":
		default:
			if skipped == 0 {
				return emit(frame)
			}
		}
		doc, parseErr := oif.ParseJSON(data, oif.Limits{AllowDuplicateKeys: true})
		if parseErr != nil {
			return parseErr
		}
		event, err := stream.rewrite(doc, kind)
		if err != nil {
			return err
		}
		if event.suppress {
			skipped++
			return nil
		}
		if skipped != 0 {
			seq, _ := wire.FieldCount(doc.Root(), "sequence_number")
			event.changes = append(event.changes, mappedField("/sequence_number", strconv.FormatInt(seq-skipped, 10)))
			if event.kind == "" {
				event.kind = kind
			}
		}
		if len(event.changes) == 0 {
			return emit(frame)
		}
		result, applyErr := oif.Apply(doc, event.changes)
		if applyErr != nil {
			return applyErr
		}
		if event.opened != "" {
			stream.items[event.opened] = true
		}
		return emit(wire.SSEFrame(event.kind, result.Raw()))
	}
}

func (stream customToolStream) rewrite(doc oif.Document, kind string) (customEvent, error) {
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		item := wire.Field(doc.Root(), "item")
		if !stream.names.matches(item) {
			return customEvent{}, nil
		}
		opening := kind == "response.output_item.added"
		changes, err := customInputChanges(item, "/item", "custom_tool_call", opening)
		if opening {
			return customEvent{kind: kind, changes: changes, opened: wire.StringValue(wire.Field(item, "id"))}, err
		}
		return customEvent{kind: kind, changes: changes}, err
	case "response.completed", "response.incomplete":
		changes, err := stream.names.outputChanges(doc, "/response/output")
		return customEvent{kind: kind, changes: changes}, err
	default:
		if !stream.items[wire.StringValue(wire.Field(doc.Root(), "item_id"))] {
			return customEvent{}, nil
		}
		if kind == "response.function_call_arguments.delta" {
			return customEvent{suppress: true}, nil
		}
		const done = "response.custom_tool_call_input.done"
		changes, err := customInputChanges(doc.Root(), "", done, false)
		return customEvent{kind: done, changes: changes}, err
	}
}
