package promotion

import (
	"testing"

	"github.com/oapi-codegen/nullable"
)

type contractNested struct {
	Value nullable.Nullable[string] `json:"value"`
}

type contractWire struct {
	Name  nullable.Nullable[string] `json:"name"`
	Items []contractNested          `json:"items"`
}

type domainNested struct {
	Value *string `json:"value"`
}

type domainWire struct {
	Name  *string        `json:"name"`
	Items []domainNested `json:"items"`
}

func TestConvertContractTreatsUnspecifiedNullableFieldsAsAbsent(t *testing.T) {
	t.Parallel()
	value := "kept"
	converted, err := ConvertContract[domainWire](contractWire{
		Items: []contractNested{
			{},
			{Value: nullable.NewNullNullable[string]()},
			{Value: nullable.NewNullableWithValue(value)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if converted.Name != nil {
		t.Fatalf("unspecified name = %q, want nil", *converted.Name)
	}
	if len(converted.Items) != 3 {
		t.Fatalf("converted %d items, want 3", len(converted.Items))
	}
	for i := range 2 {
		if converted.Items[i].Value != nil {
			t.Fatalf("unspecified or null item %d = %q, want nil", i, *converted.Items[i].Value)
		}
	}
	if converted.Items[2].Value == nil || *converted.Items[2].Value != value {
		t.Fatalf("specified item value = %v, want %q", converted.Items[2].Value, value)
	}
}
