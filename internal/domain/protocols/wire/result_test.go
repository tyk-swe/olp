package wire_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func parseTestDoc(t *testing.T, raw string, limits oif.Limits) oif.Document {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, limits)
	if err != nil {
		t.Fatalf("ParseJSONString(%q) failed: %v", raw, err)
	}
	return doc
}

func TestCompletionSetPublishedModel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		raw         string
		field       string
		route       string
		setIfAbsent bool
		wantBody    string
	}{
		{
			name:        "rewrites present field and sorts keys",
			raw:         `{"z":1,"model":"upstream-model","a":true}`,
			field:       "model",
			route:       "published/route",
			setIfAbsent: true,
			wantBody:    `{"a":true,"model":"published/route","z":1}`,
		},
		{
			name:        "rewrites present field when setIfAbsent is false",
			raw:         `{"z":1,"modelVersion":"gemini-2.5","a":true}`,
			field:       "modelVersion",
			route:       "published-gemini",
			setIfAbsent: false,
			wantBody:    `{"a":true,"modelVersion":"published-gemini","z":1}`,
		},
		{
			name:        "inserts absent field when setIfAbsent is true",
			raw:         `{"z":1,"a":true}`,
			field:       "model",
			route:       "published-route",
			setIfAbsent: true,
			wantBody:    `{"a":true,"model":"published-route","z":1}`,
		},
		{
			name:        "skips absent field when setIfAbsent is false",
			raw:         `{"z":1,"a":true}`,
			field:       "modelVersion",
			route:       "published-gemini",
			setIfAbsent: false,
			wantBody:    `{"a":true,"z":1}`,
		},
		{
			name:        "sorts unchanged when field is empty",
			raw:         `{"z":1,"model":"upstream","a":true}`,
			field:       "",
			route:       "published-route",
			setIfAbsent: true,
			wantBody:    `{"a":true,"model":"upstream","z":1}`,
		},
		{
			name:        "writes empty string when route is empty",
			raw:         `{"z":1,"model":"upstream","a":true}`,
			field:       "model",
			route:       "",
			setIfAbsent: true,
			wantBody:    `{"a":true,"model":"","z":1}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := parseTestDoc(t, tc.raw, oif.Limits{})
			var c wire.Completion
			c.SetPublishedModel(doc, tc.field, tc.route, tc.setIfAbsent)
			if string(c.Body) != tc.wantBody {
				t.Fatalf("Body = %s, want %s", c.Body, tc.wantBody)
			}
			if !c.Document.Valid() {
				t.Fatal("Document is not valid after successful ApplySorted")
			}
			if c.Document.Raw() != tc.wantBody {
				t.Fatalf("Document.Raw() = %s, want %s", c.Document.Raw(), tc.wantBody)
			}
		})
	}
}

func TestCompletionSetPublishedModelNilReceiver(t *testing.T) {
	t.Parallel()
	doc := parseTestDoc(t, `{"model":"upstream"}`, oif.Limits{})
	var c *wire.Completion
	c.SetPublishedModel(doc, "model", "published", true)
}

func TestCompletionSetPublishedModelFallbackOnApplySortedError(t *testing.T) {
	t.Parallel()

	t.Run("rewrite fallback clears carried document", func(t *testing.T) {
		t.Parallel()
		raw := `{"z":1,"model":"a"}`
		doc := parseTestDoc(t, raw, oif.Limits{MaxBytes: len(raw)})

		var c wire.Completion
		c.SetDocument(doc)
		c.SetPublishedModel(doc, "model", "much-longer-published-route-name", true)

		want := `{"model":"much-longer-published-route-name","z":1}`
		if string(c.Body) != want {
			t.Fatalf("Body = %s, want %s", c.Body, want)
		}
		if c.Document.Valid() {
			t.Fatal("Document should be cleared when falling back to SortedJSON")
		}
	})

	t.Run("absent field fallback when ApplySorted fails", func(t *testing.T) {
		t.Parallel()
		var c wire.Completion
		c.SetDocument(parseTestDoc(t, `{"a":1}`, oif.Limits{}))
		c.SetPublishedModel(oif.Document{}, "modelVersion", "published", false)

		if string(c.Body) != `{}` {
			t.Fatalf("Body = %s, want {}", c.Body)
		}
		if c.Document.Valid() {
			t.Fatal("Document should be cleared when falling back to SortedJSON")
		}
	})
}
