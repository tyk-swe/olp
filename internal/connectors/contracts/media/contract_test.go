package media

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func mediaTemplate(t *testing.T, op string, defaults map[string]json.RawMessage) *Template {
	t.Helper()
	c := connectors.Config{Kind: connectors.KindOpenAI, AuthMode: connectors.AuthAPIKey}
	p, err := c.Profile()
	if err != nil {
		t.Fatal(err)
	}
	if defaults != nil {
		c.OperationDefaults = map[string]connectors.DefaultSet{op: {Dialect: p.OperationDialect(op), Values: defaults}}
	}
	template, err := Compile(Config{Provider: c, ProviderID: "provider", RevisionID: "revision", Model: "served", Operation: op})
	if err != nil {
		t.Fatal(err)
	}
	return template
}

func mediaDocument(t *testing.T, raw string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func requireRefusal(t *testing.T, err error, requirement string) {
	t.Helper()
	var failure *oif.Incompatibility
	if !errors.As(err, &failure) || failure.Requirement != requirement {
		t.Errorf("expected %s, got %#v", requirement, err)
	}
}

func TestJSONBindingOnlyAdmitsDeclaredOverlays(t *testing.T) {
	t.Parallel()
	defaults := map[string]json.RawMessage{"n": []byte("2")}
	template := mediaTemplate(t, "image_generation", defaults)
	defaults["n"][0] = '3'
	source := mediaDocument(t, `{"model":"route","p":1.00,"style":null}`)
	bind := func(raw string) (Bound, error) {
		return template.Bind(Input{Route: "route", Mode: "streaming", Source: source, JSON: []byte(raw)})
	}
	const valid = `{"model":"served","p":1.00,"style":null,"n":2}`
	got, err := bind(valid)
	if err != nil {
		t.Fatal(err)
	}
	history := got.Effective.Provenance()
	if got.Source.Document().Raw() != source.Raw() || got.Effective.Document().Raw() != valid || len(history) != 2 ||
		history[0].Origin != oif.IdentityBinding || history[1].Origin != oif.ProviderDefault || history[1].Pointer != "/n" {
		t.Fatalf("overlay %s %+v", got.Effective.Document().Raw(), history)
	}
	if got.Receipt.Serving != template.Serving() || got.Receipt.Serving.Model != "served" ||
		got.Receipt.Class != "native_identity" || got.Receipt.Obligations.Delivery != "incremental" || !got.Receipt.Obligations.GuardResults {
		t.Fatal(got.Receipt)
	}
	for raw, want := range map[string]string{
		`{"model":"served","p":1.0,"style":null}`:        "source_identity",
		`{"model":"served","p":1.00}`:                    "source_identity",
		`{"p":1.00,"model":"served","style":null}`:       "source_order",
		`{"model":"served","p":1.00,"style":null,"n":3}`: "absent_only_default",
		`{"model":"route"}`:                              "serving_binding",
		`{"model":"served","model":"served"}`:            "unambiguous_media_json",
	} {
		_, err := bind(raw)
		requireRefusal(t, err, want)
	}
}

func staged(t *testing.T, name, id, kind string) Part {
	t.Helper()
	blob, err := oif.NewBlobReference(id, strings.Repeat("ab", 32), kind, 10)
	if err != nil {
		t.Fatal(err)
	}
	return Part{Name: name, Blob: blob, ContentType: kind, Filename: "input"}
}

func multipartInput(mode string, assets ...Part) Input {
	return Input{
		Mode:  mode,
		Route: "route",
		CallerParts: append([]Part{{Name: "model", Text: new("route")}},
			assets...),
		Parts: append([]Part{{Name: "model", Text: new("served")}},
			assets...),
	}
}

func TestMultipartPreservesOrderedAssetsAndRepeatedDefaults(t *testing.T) {
	t.Parallel()
	template := mediaTemplate(t, "transcription", map[string]json.RawMessage{"timestamp_granularities": []byte(`["word","segment"]`)})
	file := staged(t, "file", "original", "audio/wav")
	in := multipartInput("unary", file)
	_, err := template.Bind(in)
	requireRefusal(t, err, "absent_only_default")
	in.Parts = append(in.Parts, Part{Name: "timestamp_granularities[]", Text: new("word")}, Part{Name: "timestamp_granularities[]", Text: new("segment")})
	bound, err := template.Bind(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Parts[1] = staged(t, "file", "other", "audio/wav")
	_, err = template.Bind(in)
	requireRefusal(t, err, "source_order")
	if !slices.Equal(bound.Parts[:2], []Part{in.Parts[0], file}) || *bound.Parts[2].Text != "word" || *bound.Parts[3].Text != "segment" {
		t.Fatal("asset or defaults changed")
	}
	in.Parts[1] = file
	in.Parts[2], in.Parts[3] = in.Parts[3], in.Parts[2]
	_, err = template.Bind(in)
	requireRefusal(t, err, "absent_only_default")
}

func TestImageAssetRequirements(t *testing.T) {
	t.Parallel()
	edit := mediaTemplate(t, "image_edit", nil)
	image := staged(t, "image[]", "a", "image/png")
	mask := staged(t, "mask", "m", "image/png")
	if _, err := edit.Bind(multipartInput("unary", image, mask)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		assets []Part
		want   string
	}{
		{[]Part{mask}, "media_assets"}, {[]Part{image, mask, mask}, "media_assets"},
		{[]Part{{Name: "image", Blob: image.Blob}}, "asset_media_type"},
		{[]Part{{Name: "image", Blob: image.Blob, Text: new("both")}}, "multipart_member"},
		{[]Part{staged(t, "file", "a", "image/png")}, "image_input"},
	} {
		_, err := edit.Bind(multipartInput("unary", tc.assets...))
		requireRefusal(t, err, tc.want)
	}
}

func TestVideoJobLifecycle(t *testing.T) {
	t.Parallel()
	create := mediaTemplate(t, "video_create", nil)
	_, err := create.Bind(multipartInput("unary"))
	requireRefusal(t, err, "video_submission")
	_, err = create.Bind(multipartInput("async", staged(t, "input_reference", "a", "audio/wav")))
	requireRefusal(t, err, "video_reference")
	bound, err := create.Bind(multipartInput("async", staged(t, "input_reference", "a", "image/png")))
	if err != nil {
		t.Fatal(err)
	}
	execution := bound.Descriptor.Execution
	obligations := bound.Receipt.Obligations
	if execution.Submission != "queued" || execution.Lifetime != "durable" || !slices.Contains(execution.Effects, "resource_mutation") ||
		obligations.Submission != execution.Submission || obligations.Lifetime != execution.Lifetime || !obligations.RejectAmbiguousFailover || bound.Receipt.Class != "qualified_translation" {
		t.Fatal(bound.Receipt)
	}
	const raw = `{"object":"video","id":"job","model":"served","status":"queued","extra":1.00}`
	result, err := create.JSONResult(bound.Descriptor, mediaDocument(t, raw))
	if err != nil || result.Source().Raw() != raw {
		t.Fatalf("job %s, %v", result.Source().Raw(), err)
	}
	for _, field := range []string{"served", "queued", "job", "video"} {
		_, err := create.JSONResult(bound.Descriptor, mediaDocument(t, strings.Replace(raw, field, "", 1)))
		requireRefusal(t, err, "video_job_identity")
	}
}

func TestMediaResultAndEventGuards(t *testing.T) {
	t.Parallel()
	template := mediaTemplate(t, "image_generation", nil)
	d := template.Descriptor("streaming")
	_, err := template.JSONResult(d, mediaDocument(t, `{"data":{}}`))
	requireRefusal(t, err, "image_set")
	const raw = `{"type":"partial","extra":9007199254740993}`
	event, err := template.Event(d, raw, "", 7)
	if err != nil || event.Name() != "partial" || event.Sequence() != 7 || event.Source().Raw() != raw {
		t.Fatalf("event %s, %v", event.Source().Raw(), err)
	}
	for _, bad := range []string{raw, `{"type":"done","type":"done"}`, `{"type":1}`, "[]"} {
		_, err := template.Event(d, bad, "done", 7)
		requireRefusal(t, err, "media_event")
	}
}
