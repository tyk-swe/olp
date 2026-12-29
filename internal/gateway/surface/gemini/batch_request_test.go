package gemini

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

const generate = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

func TestQualifiedJSONLInputBinding(t *testing.T) {
	t.Parallel()
	digest := func(key string) ([]byte, bool) {
		sum := sha256.Sum256([]byte(key))
		return sum[:], true
	}
	first := `{"key":"a","request":` + generate + `}`
	last := `{"key":"b","request":` + generate + `}`
	manifest, err := qualifyJSONL(strings.NewReader(first+"\n\n"+last), "route", digest)
	if err != nil || manifest.LineCount != 2 || manifest.ManifestDigest == "" {
		t.Fatalf("manifest %+v %v", manifest, err)
	}
	reversed, err := qualifyJSONL(strings.NewReader(last+"\n"+first), "route", digest)
	if err != nil || manifest.ManifestDigest == reversed.ManifestDigest {
		t.Fatalf("ordered digest lost %v", err)
	}
	for _, raw := range []string{" ", first + "\n" + first, first + "\n{", `{"key":"a"}`, `{"request":` + generate + `}`} {
		if _, err := qualifyJSONL(strings.NewReader(raw), "route", digest); err == nil {
			t.Errorf("qualified %q", raw)
		}
	}
	if _, err := qualifyJSONL(strings.NewReader(first), "route", func(string) ([]byte, bool) { return nil, false }); err == nil {
		t.Error("qualified without digester")
	}
	local := resources.LocalID(resources.KindGeminiFile, uuid.New())
	input, failure := validateBatch([]byte(`{"batch":{"inputConfig":{"fileName":"files/`+local+`"}}}`), "route")
	if failure != nil {
		t.Fatal(failure)
	}
	metadata, err := json.Marshal(map[string]any{"batch_manifest": manifest})
	if err != nil {
		t.Fatal(err)
	}
	got, bad := bindInputFile(input, &resources.Resource{UpstreamID: "native", Metadata: metadata})
	if bad != nil || got.Expected == nil || *got.Expected != 2 ||
		!strings.Contains(string(got.Upstream), "files/native") || strings.Contains(string(got.Upstream), local) ||
		!strings.Contains(string(got.Body), local) {
		t.Fatalf("binding %+v %v", got, bad)
	}
	if _, bad := bindInputFile(input, &resources.Resource{Metadata: []byte("{}")}); bad == nil || bad.Code != "target_capability" {
		t.Fatalf("unqualified input %v", bad)
	}
}

func TestQualifyJSONLLineSizeBoundaries(t *testing.T) {
	t.Parallel()
	digest := func(key string) ([]byte, bool) {
		sum := sha256.Sum256([]byte(key))
		return sum[:], true
	}
	const (
		prefix = `{"key":"a","request":{"contents":[{"role":"user","parts":[{"text":"`
		suffix = `"}]}]}}`
	)
	makeLine := func(size int) string {
		return prefix + strings.Repeat("a", size-len(prefix)-len(suffix)) + suffix
	}

	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:  "exact MaxLineBytes with LF",
			input: makeLine(batches.MaxLineBytes) + "\n",
		},
		{
			name:  "exact MaxLineBytes with CRLF",
			input: makeLine(batches.MaxLineBytes) + "\r\n",
		},
		{
			name:    "MaxLineBytes plus padding before LF",
			input:   makeLine(batches.MaxLineBytes) + " \n",
			wantErr: true,
		},
		{
			name:    "MaxLineBytes+1 with LF",
			input:   makeLine(batches.MaxLineBytes+1) + "\n",
			wantErr: true,
		},
		{
			name:    "MaxLineBytes+1 with CRLF",
			input:   makeLine(batches.MaxLineBytes+1) + "\r\n",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			manifest, err := qualifyJSONL(strings.NewReader(tc.input), "route", digest)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got manifest %+v", manifest)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if manifest.LineCount != 1 {
				t.Fatalf("got LineCount %d, want 1", manifest.LineCount)
			}
		})
	}
}

func TestBatchCancellationAndOutputFiles(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{" ": true, "{}": true, "null": false, "[]": false, `{"error":{}}`: false} {
		if cancelAcknowledged([]byte(body)) != want {
			t.Errorf("wrong cancel decision for %s", body)
		}
	}
	for _, field := range []string{"output", "response"} {
		names, err := outputNames(map[string]json.RawMessage{field: []byte(`{"responsesFile":"files/result"}`)})
		if err != nil || !slices.Equal(names, []string{"files/result"}) {
			t.Fatalf("%s files %v %v", field, names, err)
		}
		if _, err := outputNames(map[string]json.RawMessage{field: []byte(`{"responsesFile":"batches/result"}`)}); err == nil {
			t.Errorf("%s accepted a batch as a file", field)
		}
	}
}

func BenchmarkValidateBatchInline(b *testing.B) {
	item := `{"request":` + generate + `}`
	body := []byte(`{"batch":{"inputConfig":{"requests":{"requests":[` + strings.Repeat(item+",", 999) + item + `]}}}}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := validateBatch(body, "route"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQualifyJSONL(b *testing.B) {
	var buf strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&buf, "{\"key\":\"%d\",\"request\":%s}\n", i, generate)
	}
	digest := func(key string) ([]byte, bool) {
		sum := sha256.Sum256([]byte(key))
		return sum[:], true
	}
	input := buf.String()
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := qualifyJSONL(strings.NewReader(input), "route", digest); err != nil {
			b.Fatal(err)
		}
	}
}

func TestValidateBatchSplicesMetadata(t *testing.T) {
	t.Parallel()
	const existing = `{"request":` + generate + `, "metadata":{"key":"custom","extra":"keep"}}`
	body := `{"batch":{"display_name":"demo","input_config":{"requests":{"requests":[` +
		`{"request":` + generate + `  },` +
		`{"metadata":{  },"request":` + generate + `},` +
		`{"metadata":{"nested":[1,2]  }, "request":` + generate + `},` + existing + `]}}}}`
	input, err := validateBatch([]byte(body), "route")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(input.Upstream) || !strings.Contains(string(input.Upstream), existing) || input.Source.Raw() != body || string(input.Body) != body {
		t.Fatalf("unexpected upstream or source: %s", input.Upstream)
	}
	var payload struct {
		Batch struct {
			DisplayName string
			InputConfig struct {
				Requests struct {
					Requests []struct{ Metadata map[string]json.RawMessage }
				}
			}
		}
	}
	if err := json.Unmarshal(input.Upstream, &payload); err != nil {
		t.Fatal(err)
	}
	items := payload.Batch.InputConfig.Requests.Requests
	want := []string{"item-0", "item-1", "item-2", "custom"}
	if payload.Batch.DisplayName != "demo" || len(items) != 4 || !slices.Equal(input.Keys, want) || string(items[2].Metadata["nested"]) != "[1,2]" {
		t.Fatalf("unexpected metadata: %s", input.Upstream)
	}
	for i, item := range items {
		if string(item.Metadata["key"]) != fmt.Sprintf("%q", want[i]) {
			t.Fatalf("item %d key %s", i, item.Metadata["key"])
		}
	}
	for _, bad := range []string{
		strings.Replace(body, `"custom"`, `"item-2"`, 1),
		strings.Replace(body, `"display_name":"demo"`, `"display_name":"demo","displayName":"alias"`, 1),
		strings.Replace(body, `"input_config"`, `"inputConfig":{},"input_config"`, 1),
		strings.Replace(body, `"contents"`, `"generationConfig":{"topP":2},"contents"`, 1),
	} {
		if _, err := validateBatch([]byte(bad), "route"); err == nil {
			t.Fatalf("accepted invalid batch %s", bad)
		}
	}
}
