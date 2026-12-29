package gemini

import (
	"crypto/sha256"
	"encoding/json"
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
