package openai

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestResponseEventUsageAgreesWithStreamForCompletedSearches(t *testing.T) {
	t.Parallel()
	const web = `{"type":"web_search_call","status":"completed"}`
	const file = `{"type":"file_search_call","status":"completed"}`
	const first = `data: {"type":"response.output_item.done","output_index":0,"item":` + web + "}\n\n"
	const items = first +
		`data: {"type":"response.output_item.done","output_index":1,"item":` + file + "}\n\n" +
		`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"file_search_call","status":"failed"}}` + "\n\n"
	for _, tc := range []struct {
		name, frames, output string
		want                 map[string]int64
	}{
		{"empty terminal", items, "[]", map[string]int64{"web_search": 1, "file_search": 1}},
		{"repeated index", items + first, "[]", map[string]int64{"web_search": 1, "file_search": 1}},
		{"terminal wins", items, "[" + file + "]", map[string]int64{"file_search": 1}},
		{"terminal without searches", items, `[{"type":"message","content":[]}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := tc.frames + `data: {"type":"response.completed","response":{"id":"r","status":"completed","output":` + tc.output + `,"usage":{"input_tokens":4,"output_tokens":2}}}` + "\n\n"
			var terminal ResponseUsageObservation
			var usage ResponseStreamUsage
			completion, err := StreamMetadataEvents(wire.Responses, wire.Responses, strings.NewReader(frames), 4096, "route", true, func([]byte) error { return nil }, func(event oif.Event) error {
				observed, lifecycle, err := usage.Observe(event)
				if lifecycle {
					terminal = observed
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if !terminal.Complete || !completion.UsageComplete || terminal.Usage == nil || completion.Usage == nil {
				t.Fatal("missing terminal usage")
			}
			if !maps.Equal(terminal.Usage.ToolCalls, tc.want) || !maps.Equal(completion.Usage.ToolCalls, tc.want) {
				t.Fatalf("observer %v, stream %v, want %v", terminal.Usage.ToolCalls, completion.Usage.ToolCalls, tc.want)
			}
		})
	}
}

func TestResponsesStreamMetersCompletedToolsOnceWithOrWithoutTerminalItems(t *testing.T) {
	t.Parallel()
	const search = `{"type":"web_search_call","status":"completed"}`
	const failed = `{"type":"file_search_call","status":"failed"}`
	const items = `data: {"type":"response.output_item.done","output_index":0,"item":` + search + "}\n\n" +
		`data: {"type":"response.output_item.done","output_index":1,"item":` + failed + "}\n\n"
	for _, output := range []string{"[]", "[" + search + "," + failed + "]"} {
		events := items + `data: {"type":"response.completed","response":{"status":"completed","output":` + output + `,"usage":{"input_tokens":4,"output_tokens":2}}}` + "\n\n"
		got, err := Aggregate(wire.Responses, strings.NewReader(events), 4096, 4096)
		if err != nil {
			t.Fatal(err)
		}
		unary, err := DecodeResponse(got.Body, "route")
		if err != nil || !got.UsageComplete || got.Usage == nil || got.Usage.ToolCalls["web_search"] != 1 || !reflect.DeepEqual(got.Usage, unary.Usage) {
			t.Fatalf("stream usage %+v, unary %+v, err %v", got.Usage, unary, err)
		}
	}
}

func TestResponseUsageCountsCompletedToolItems(t *testing.T) {
	body := `{"id":"resp-1","object":"response","status":"completed","model":"gpt",
		"output":[
			{"type":"web_search_call","status":"completed"},
			{"type":"web_search_call","status":"completed"},
			{"type":"file_search_call","status":"completed"},
			{"type":"web_search_call","status":"failed"},
			{"type":"web_search_call","status":"in_progress"},
			{"type":"message","status":"completed","content":[]},
			{"type":"function_call","status":"completed","call_id":"c1","name":"f","arguments":"{}"}
		],
		"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
	for _, decode := range []func([]byte) (*wire.Usage, error){
		func(body []byte) (*wire.Usage, error) {
			observed, err := ObserveResponseUsage(body)
			return observed.Usage, err
		},
		func(body []byte) (*wire.Usage, error) {
			c, err := DecodeResponse(body, "gpt")
			if err != nil {
				return nil, err
			}
			return c.Usage, nil
		},
	} {
		usage, err := decode([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int64{"web_search": 2, "file_search": 1}
		if !reflect.DeepEqual(usage.ToolCalls, want) {
			t.Fatalf("tool calls %v, want %v", usage.ToolCalls, want)
		}
	}
}
