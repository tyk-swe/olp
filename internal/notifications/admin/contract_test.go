package admin

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/management"
)

func TestNotificationDeliveryOpenAPIContract(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	deliverySchema, ok := doc.Components.Schemas["NotificationDelivery"]
	if !ok {
		t.Fatal("missing schema NotificationDelivery in management.json")
	}
	for _, field := range serializedJSONFields(reflect.TypeFor[notificationDeliveryListItem]()) {
		if _, exists := deliverySchema.Properties[field]; !exists {
			t.Errorf("NotificationDelivery missing property %q from notificationDeliveryListItem", field)
		}
	}

	alertSchema, ok := doc.Components.Schemas["AlertFinding"]
	if !ok {
		t.Fatal("missing schema AlertFinding in management.json")
	}
	for _, field := range serializedJSONFields(reflect.TypeFor[alertFindingItem]()) {
		if _, exists := alertSchema.Properties[field]; !exists {
			t.Errorf("AlertFinding missing property %q from alertFindingItem", field)
		}
	}
}

func serializedJSONFields(typ reflect.Type) []string {
	var fields []string
	var walk func(reflect.Type)
	walk = func(current reflect.Type) {
		for current.Kind() == reflect.Pointer {
			current = current.Elem()
		}
		for field := range current.Fields() {
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if field.Anonymous && name == "" {
				ft := field.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft)
					continue
				}
			}
			if !field.IsExported() {
				continue
			}
			if name == "" {
				name = field.Name
			}
			fields = append(fields, name)
		}
	}
	walk(typ)
	slices.Sort(fields)
	return slices.Compact(fields)
}
