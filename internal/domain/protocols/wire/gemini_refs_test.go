package wire_test

import (
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func parseOIFDoc(t *testing.T, raw string) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return doc
}

func refPointersAndValues(refs []wire.GeminiReference) [][2]string {
	out := make([][2]string, len(refs))
	for i, r := range refs {
		text, _ := r.Value.Text()
		out[i] = [2]string{r.Pointer, text}
	}
	return out
}

func TestInspectGeminiReferences(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		raw        string
		wantCaches [][2]string
		wantFiles  [][2]string
	}{
		{
			name:       "snake_case cached_content and system_instruction file_data",
			raw:        `{"cached_content":"cachedContents/local-1","system_instruction":{"parts":[{"file_data":{"file_uri":"files/sys-1"}}]},"contents":[{"role":"user","parts":[{"file_data":{"file_uri":"gs://bucket/doc.pdf"}}]}]}`,
			wantCaches: [][2]string{{"/cached_content", "cachedContents/local-1"}},
			wantFiles: [][2]string{
				{"/system_instruction/parts/0/file_data/file_uri", "files/sys-1"},
				{"/contents/0/parts/0/file_data/file_uri", "gs://bucket/doc.pdf"},
			},
		},
		{
			name:       "nested functionResponse.parts and function_response.parts",
			raw:        `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"a","parts":[{"fileData":{"fileUri":"files/1"}},{"function_response":{"name":"b","parts":[{"file_data":{"file_uri":"files/2"}}]}}]}},{"function_response":{"name":"c","parts":[{"fileData":{"file_uri":"files/3"}}]}}]}]}`,
			wantCaches: [][2]string{},
			wantFiles: [][2]string{
				{"/contents/0/parts/0/functionResponse/parts/0/fileData/fileUri", "files/1"},
				{"/contents/0/parts/0/functionResponse/parts/1/function_response/parts/0/file_data/file_uri", "files/2"},
				{"/contents/0/parts/1/function_response/parts/0/fileData/file_uri", "files/3"},
			},
		},
		{
			name:       "mixed-case payload emits every present alias",
			raw:        `{"cachedContent":"cachedContents/a","cached_content":"cachedContents/b","systemInstruction":{"parts":[{"fileData":{"fileUri":"files/s1"}}]},"system_instruction":{"parts":[{"file_data":{"file_uri":"files/s2"}}]},"contents":[{"parts":[{"fileData":{"fileUri":"files/c1","file_uri":"files/c2"},"file_data":{"fileUri":"files/c3","file_uri":"files/c4"}}]}]}`,
			wantCaches: [][2]string{{"/cachedContent", "cachedContents/a"}, {"/cached_content", "cachedContents/b"}},
			wantFiles: [][2]string{
				{"/systemInstruction/parts/0/fileData/fileUri", "files/s1"},
				{"/system_instruction/parts/0/file_data/file_uri", "files/s2"},
				{"/contents/0/parts/0/fileData/fileUri", "files/c1"},
				{"/contents/0/parts/0/fileData/file_uri", "files/c2"},
				{"/contents/0/parts/0/file_data/fileUri", "files/c3"},
				{"/contents/0/parts/0/file_data/file_uri", "files/c4"},
			},
		},
		{
			name:       "null cache ignored and non-matching types skipped safely",
			raw:        `{"cachedContent":null,"cached_content":null,"system_instruction":"not-an-object","contents":{"not":"an-array"}}`,
			wantCaches: [][2]string{},
			wantFiles:  [][2]string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := parseOIFDoc(t, tc.raw).Root()
			got := wire.InspectGeminiReferences(root)
			if gotCaches := refPointersAndValues(got.Caches); !reflect.DeepEqual(gotCaches, tc.wantCaches) {
				t.Fatalf("Caches = %v, want %v", gotCaches, tc.wantCaches)
			}
			if gotFiles := refPointersAndValues(got.Files); !reflect.DeepEqual(gotFiles, tc.wantFiles) {
				t.Fatalf("Files = %v, want %v", gotFiles, tc.wantFiles)
			}
			if gotDirect := refPointersAndValues(wire.GeminiCacheReferences(root)); !reflect.DeepEqual(gotDirect, tc.wantCaches) {
				t.Fatalf("GeminiCacheReferences = %v, want %v", gotDirect, tc.wantCaches)
			}
		})
	}
}

func TestIsProviderManagedGeminiURI(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		uri  string
		want bool
	}{
		{"files/123", true},
		{"/files/123", true},
		{"https://generativelanguage.googleapis.com/v1beta/files/abc", true},
		{"https://GENERATIVELANGUAGE.GOOGLEAPIS.COM./v1beta/files/abc", true},
		{"gs://my-bucket/file.pdf", true},
		{"GS://my-bucket/file.pdf", true},
		{"s3://my-bucket/file.pdf", true},
		{"https://example.com/public.png", false},
		{"", false},
		// Malformed URIs must fail closed.
		{"://missing-scheme", true},
		{"http://[::1", true},
		{"http://example.com/%zz", true},
		{"http://example.com/\x7f", true},
	} {
		if got := wire.IsProviderManagedGeminiURI(tc.uri); got != tc.want {
			t.Errorf("IsProviderManagedGeminiURI(%q) = %t, want %t", tc.uri, got, tc.want)
		}
	}
}
