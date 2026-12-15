package operations

import (
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func value(t *testing.T, raw string) oif.Value {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc.Root()
}

func TestTokenInputCardinalityAndTextPositions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw   string
		count int
		texts []Text
	}{
		{`"one"`, 1, []Text{{Value: "one"}}},
		{`[0,18446744073709551615]`, 1, nil},
		{`["a",[1,2],"b"]`, 3, []Text{{"/0", "a"}, {"/2", "b"}}},
	} {
		n, texts, err := Strings(value(t, tc.raw), true)
		if err != nil || n != tc.count || !slices.Equal(texts, tc.texts) {
			t.Errorf("%s got %d %+v %v", tc.raw, n, texts, err)
		}
	}
	for _, raw := range []string{`[]`, `[[]]`, `[1,"a"]`, `[[-1]]`, `[1.0]`, `[18446744073709551616]`, `null`} {
		if _, _, err := Strings(value(t, raw), true); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, _, err := Strings(value(t, "[[1]]"), false); err == nil {
		t.Fatal("accepted tokens in text-only input")
	}
}

func TestExactNativeValues(t *testing.T) {
	t.Parallel()
	a := value(t, `{"a":["b",1.0],"x":null}`)
	for raw, want := range map[string]bool{`{"x":null,"a":["\u0062",1.0]}`: true, `{"a":["b",1],"x":null}`: false, `{"a":[1.0,"b"],"x":null}`: false, `{"a":["b",1.0]}`: false} {
		if SameValue(a, value(t, raw)) != want {
			t.Errorf("wrong equality for %s", raw)
		}
	}
	if !Number(value(t, "1e999")) || !Number(value(t, strings.Repeat("9", 256))) || Number(value(t, strings.Repeat("9", 257))) || Number(value(t, `"1"`)) {
		t.Fatal("wrong native number bounds")
	}
	for raw, want := range map[string]bool{"null": true, "1": true, "9223372036854775807": true, "9223372036854775808": false, "0": false, "-1": false, "1.0": false} {
		if (PositiveInt(value(t, raw)) == nil) != want {
			t.Errorf("invalid default decision for %s", raw)
		}
	}
}

func TestDefaultFieldValidationDistinguishesNullAndOmission(t *testing.T) {
	t.Parallel()
	required := BooleanField("boolean required")
	nullable := NullableBooleanField()
	enum := EnumField("mode", "invalid mode", []string{"fast", "full"})
	for _, v := range []oif.Value{{}, value(t, "null")} {
		if nullable.Validate(v) != nil || required.Validate(v) == nil || enum.Validate(v) == nil {
			t.Errorf("wrong validation for %s", v.Raw())
		}
	}
	for raw, valid := range map[string]bool{"false": true, "true": true, "0": false, `"true"`: false} {
		v := value(t, raw)
		if (required.Validate(v) == nil) != valid || (nullable.Validate(v) == nil) != valid {
			t.Errorf("boolean validation %s", raw)
		}
	}
	for raw, valid := range map[string]bool{`"fast"`: true, `"FULL"`: false, "1": false} {
		if (enum.Validate(value(t, raw)) == nil) != valid {
			t.Errorf("enum validation %s", raw)
		}
	}
}

func TestModelBindingOnlyReplacesExistingModel(t *testing.T) {
	t.Parallel()
	const model = "served\"\\id"
	for _, raw := range []string{`{"model":"route","n":1.00}`, `{"n":1.00}`} {
		doc, err := oif.ParseJSONString(raw, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		changes, err := ModelChanges(doc, model)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := oif.Apply(doc, changes)
		if err != nil {
			t.Fatal(err)
		}
		_, present := doc.Lookup("/model")
		got, ok := bound.Lookup("/model")
		n, _ := bound.Lookup("/n")
		if present != ok || present && String(got) != model || n.Raw() != "1.00" {
			t.Errorf("bound %s", bound.Raw())
		}
	}
}
