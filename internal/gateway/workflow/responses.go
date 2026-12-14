package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/routing"
)

type workflowResponseMCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type workflowResponseMCPError struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

func ResponseMCPContractCertified(provider routing.Provider) bool {
	if provider.Plugin != nil {
		return false
	}
	profile, err := connectors.LookupProfile(provider.ProfileID, provider.ProfileRevision)
	return err == nil && profile.ID == "openai-responses" && profile.Revision == connectors.ProfileRevision && provider.Kind == profile.Kind
}

type workflowResponseMCPItem struct {
	Type        string                     `json:"type"`
	ID          string                     `json:"id"`
	ServerLabel string                     `json:"server_label"`
	Tools       *[]workflowResponseMCPTool `json:"tools,omitempty"`
	Name        string                     `json:"name,omitempty"`
	Arguments   string                     `json:"arguments,omitempty"`
	Output      string                     `json:"output,omitempty"`
	Status      string                     `json:"status,omitempty"`
	Error       *workflowResponseMCPError  `json:"error,omitempty"`
}

func responseMCPCall(tool Tool, call wire.ToolCall, result json.RawMessage) (workflowResponseMCPItem, error) {
	var outcome struct {
		IsError bool            `json:"isError"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(result, &outcome); err != nil {
		return workflowResponseMCPItem{}, err
	}
	if outcome.IsError {
		return workflowResponseMCPItem{Type: "mcp_call", ID: "mcp_" + uuid.NewString(), ServerLabel: tool.ToolsetID, Name: call.Name, Arguments: call.Arguments, Status: "failed", Error: &workflowResponseMCPError{Type: "mcp_tool_execution_error", Content: outcome.Content}}, nil
	}
	return workflowResponseMCPItem{Type: "mcp_call", ID: "mcp_" + uuid.NewString(), ServerLabel: tool.ToolsetID, Name: call.Name, Arguments: call.Arguments, Output: string(result), Status: "completed"}, nil
}

func responseMCPListings(toolsets []string, tools []Tool) []workflowResponseMCPItem {
	return slices.Collect(func(yield func(workflowResponseMCPItem) bool) {
		for _, id := range toolsets {
			listed := append([]workflowResponseMCPTool{}, slices.Collect(func(yieldTool func(workflowResponseMCPTool) bool) {
				for _, tool := range tools {
					if tool.ToolsetID == id && !yieldTool(workflowResponseMCPTool{Name: tool.Definition.Alias, Description: tool.Definition.Description, InputSchema: tool.Definition.InputSchema}) {
						return
					}
				}
			})...)
			if !yield(workflowResponseMCPItem{Type: "mcp_list_tools", ID: "mcpl_" + uuid.NewString(), ServerLabel: id, Tools: &listed}) {
				return
			}
		}
	})
}

func projectResponseMCPItems(body []byte, items []workflowResponseMCPItem, maxBytes int64) ([]byte, error) {
	source, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: int(maxBytes)})
	if err != nil {
		return nil, err
	}
	field, ok := source.Root().Lookup("output")
	if !ok {
		return nil, fmt.Errorf("response output is missing")
	}
	var output []json.RawMessage
	if err := json.Unmarshal([]byte(field.Raw()), &output); err != nil {
		return nil, err
	}
	projected, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	var prefix []json.RawMessage
	if err := json.Unmarshal(projected, &prefix); err != nil {
		return nil, err
	}
	combined, err := json.Marshal(slices.Concat(prefix, output))
	if err != nil {
		return nil, err
	}
	result, err := oif.Apply(source, []oif.Change{{Pointer: "/output", Value: string(combined), Origin: oif.ExplicitTransform, Reason: "gateway MCP output"}})
	if err != nil {
		return nil, err
	}
	if int64(len(result.Bytes())) > maxBytes {
		return nil, invoke.ErrResponseTooLarge
	}
	return result.Bytes(), nil
}

type responseMCPStreamEvent struct {
	Type           string                  `json:"type"`
	SequenceNumber int                     `json:"sequence_number"`
	OutputIndex    int                     `json:"output_index"`
	Item           workflowResponseMCPItem `json:"item"`
}

func responseMCPFrameChanges(source oif.Document, kind string, sequence, offset int, terminal []byte) ([]oif.Change, error) {
	base := []oif.Change{{Pointer: "/sequence_number", Value: strconv.Itoa(sequence), Origin: oif.ExplicitTransform, Reason: "gateway MCP output"}}
	index, ok := source.Root().Lookup("output_index")
	if !ok {
		return slices.Concat(base, responseMCPTerminalChange(kind, terminal)), nil
	}
	value, err := strconv.Atoi(index.Raw())
	if err != nil {
		return nil, err
	}
	return slices.Concat(base, []oif.Change{{Pointer: "/output_index", Value: strconv.Itoa(value + offset), Origin: oif.ExplicitTransform, Reason: "gateway MCP output"}}, responseMCPTerminalChange(kind, terminal)), nil
}

func responseMCPTerminalChange(kind string, terminal []byte) []oif.Change {
	if kind != "response.completed" && kind != "response.incomplete" {
		return nil
	}
	return []oif.Change{{Pointer: "/response", Value: string(terminal), Origin: oif.ExplicitTransform, Reason: "gateway MCP output"}}
}

func projectResponseMCPFrames(raw []byte, items []workflowResponseMCPItem, maxEvent int, maxBytes int64) ([]byte, error) {
	final, err := openai.Aggregate(wire.Responses, bytes.NewReader(raw), maxEvent, int(maxBytes))
	if err != nil {
		return nil, err
	}
	terminal, err := projectResponseMCPItems(final.Body, items, maxBytes)
	if err != nil {
		return nil, err
	}
	// The decoder emits frames incrementally, so the buffer and sequence persist across callbacks.
	var out bytes.Buffer
	sequence, injected := 0, false
	write := func(frame sse.Frame) error {
		encoded := frame.Encode()
		if len(frame.Data) > maxEvent || int64(out.Len()+len(encoded)) > maxBytes {
			return invoke.ErrResponseTooLarge
		}
		_, err := out.Write(encoded)
		return err
	}
	inject := func() error {
		for index, item := range items {
			for _, kind := range []string{"response.output_item.added", "response.output_item.done"} {
				data, err := json.Marshal(responseMCPStreamEvent{Type: kind, SequenceNumber: sequence, OutputIndex: index, Item: item})
				if err != nil {
					return err
				}
				if err := write(sse.Frame{Event: &kind, Data: string(data)}); err != nil {
					return err
				}
				sequence++
			}
		}
		injected = true
		return nil
	}
	err = sse.Decode(bytes.NewReader(raw), maxEvent, func(frame sse.Frame) error {
		if frame.Control {
			return write(frame)
		}
		source, err := oif.ParseJSON([]byte(frame.Data), oif.Limits{AllowDuplicateKeys: true, MaxBytes: maxEvent})
		if err != nil {
			return err
		}
		kindValue, ok := source.Root().Lookup("type")
		if !ok {
			return fmt.Errorf("response stream event type is missing")
		}
		kind, _ := kindValue.Text()
		if kind != "response.created" && !injected {
			if err := inject(); err != nil {
				return err
			}
		}
		changes, err := responseMCPFrameChanges(source, kind, sequence, len(items), terminal)
		if err != nil {
			return err
		}
		updated, err := oif.Apply(source, changes)
		if err != nil {
			return err
		}
		if err := write(sse.Frame{Event: frame.Event, ID: frame.ID, RetryMS: frame.RetryMS, Data: updated.Raw()}); err != nil {
			return err
		}
		sequence++
		if kind == "response.created" && !injected {
			return inject()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type advertisedTool struct {
	Type     string             `json:"type"`
	Function advertisedFunction `json:"function"`
}

type advertisedFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type responseAdvertisedTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}
