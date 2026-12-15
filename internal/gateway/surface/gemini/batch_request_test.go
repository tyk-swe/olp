package gemini

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/resources"
)

const generate = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

func inline(items ...string) string {
	return `{"batch":{"input_config":{"requests":{"requests":[` + strings.Join(items, ",") + `]}}}}`
}

func item(key string) string {
	return `{"request":` + generate + `,"metadata":{"key":"` + key + `"}}`
}

func TestBatchRequestsAreAcceptedOnlyInTheTwoInputShapesAndTranslatedForTheProvider(t *testing.T) {
	t.Parallel()
	file := "files/" + resources.LocalID(resources.KindGeminiFile, uuid.New())

	accepted, err := validateBatch([]byte(`{"batch":{"display_name":"nightly","inputConfig":{"requests":{"requests":[{"request":`+generate+`},`+item("b")+`]}}}}`), "route")
	if err != nil {
		t.Fatalf("inline batch refused: %+v", err)
	}
	var sent struct {
		Batch struct {
			DisplayName string
			InputConfig struct {
				FileName string
				Requests struct{ Requests []json.RawMessage }
			}
		}
	}
	if json.Unmarshal(accepted.Upstream, &sent) != nil || sent.Batch.DisplayName != "nightly" || len(sent.Batch.InputConfig.Requests.Requests) != 2 {
		t.Fatalf("provider body = %s, want the display name and both requests", accepted.Upstream)
	}
	if accepted.Expected == nil || *accepted.Expected != 2 || !slices.Equal(accepted.Keys, []string{"item-0", "b"}) || accepted.LocalFileID != "" {
		t.Fatalf("inline batch = %+v, want two keyed requests and no file", accepted)
	}

	var first struct{ Metadata struct{ Key string } }
	if json.Unmarshal(sent.Batch.InputConfig.Requests.Requests[0], &first) != nil || first.Metadata.Key != accepted.Keys[0] {
		t.Fatalf("missing generated key in %s", accepted.Upstream)
	}
	bound, err := validateBatch([]byte(`{"batch":{"input_config":{"file_name":"`+file+`"}}}`), "route")
	if err != nil {
		t.Fatalf("file batch refused: %+v", err)
	}
	if json.Unmarshal(bound.Upstream, &sent) != nil || sent.Batch.InputConfig.FileName != file {
		t.Fatalf("provider body = %s, want the file name", bound.Upstream)
	}
	if bound.Expected != nil || bound.Keys != nil || "files/"+bound.LocalFileID != file || bound.UpstreamFile != file || bound.DisplayName != nil {
		t.Fatalf("file batch = %+v, want only the caller's file", bound)
	}
	respelled, err := validateBatch([]byte(`{ "batch" : {"input_config":{"file_name":"`+file+`"}} }`), "route")
	if err != nil {
		t.Fatalf("respelled file batch refused: %+v", err)
	}
	normalizedBound, boundErr := httpwire.NormalizeJSON(bound.Body)
	normalizedRespelled, respelledErr := httpwire.NormalizeJSON(respelled.Body)
	if boundErr != nil || respelledErr != nil || string(normalizedRespelled) != string(normalizedBound) {
		t.Fatalf("the same request spelled with other whitespace normalized differently: %s (%v) and %s (%v)", normalizedRespelled, respelledErr, normalizedBound, boundErr)
	}

	for name, body := range map[string]string{
		"extra batch and item metadata": `{"batch":{"priority":1,"input_config":{"requests":{"requests":[{"request":` + generate + `,"metadata":{"key":"a","tag":"b"},"priority":1}]}}}}`,
		"extra top-level beside batch":  `{"batch":{"input_config":{"file_name":"` + file + `"}},"model":"x"}`,
	} {
		if _, err := validateBatch([]byte(body), "route"); err != nil {
			t.Errorf("%s: unexpectedly rejected with %+v", name, err)
		}
	}

	for name, body := range map[string]string{
		"not an object":                `[]`,
		"batch is not an object":       `{"batch":"x"}`,
		"both display name spellings":  `{"batch":{"display_name":"a","displayName":"b","input_config":{"file_name":"` + file + `"}}}`,
		"display name is not a string": `{"batch":{"display_name":1,"input_config":{"file_name":"` + file + `"}}}`,
		"display name is too long":     `{"batch":{"display_name":"` + strings.Repeat("n", 513) + `","input_config":{"file_name":"` + file + `"}}}`,
		"no input":                     `{"batch":{"display_name":"a"}}`,
		"both input spellings":         `{"batch":{"input_config":{"file_name":"` + file + `"},"inputConfig":{"file_name":"` + file + `"}}}`,
		"input is not an object":       `{"batch":{"input_config":"x"}}`,
		"two input sources":            `{"batch":{"input_config":{"file_name":"` + file + `","requests":{"requests":[` + item("a") + `]}}}}`,
		"unknown input source":         `{"batch":{"input_config":{"gcs_source":"x"}}}`,
		"file name is not a string":    `{"batch":{"input_config":{"file_name":1}}}`,
		"file of the provider":         `{"batch":{"input_config":{"file_name":"files/abc123"}}}`,
		"file without the prefix":      `{"batch":{"input_config":{"file_name":"` + strings.TrimPrefix(file, "files/") + `"}}}`,
		"requests is not wrapped":      `{"batch":{"input_config":{"requests":[` + item("a") + `]}}}`,
		"no requests":                  inline(),
		"empty key":                    inline(item("")),
		"key is too long":              inline(item(strings.Repeat("k", 129))),
		"repeated key":                 inline(item("a"), item("a")),
		"request is not an object":     inline(`{"request":"x","metadata":{"key":"a"}}`),
		"request is not a generation":  inline(`{"request":{"contents":"x"},"metadata":{"key":"a"}}`),
		"request names a file":         inline(`{"request":{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"files/abc"}}]}]},"metadata":{"key":"a"}}`),
	} {
		if got, err := validateBatch([]byte(body), "route"); err == nil || err.Status != 400 {
			t.Errorf("%s: accepted as %+v with %+v, want a 400", name, got, err)
		}
	}
}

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
