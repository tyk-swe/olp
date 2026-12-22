package admin

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/notifications"
)

func TestDestinationSecret(t *testing.T) {
	t.Parallel()
	longWebhook, err := json.Marshal(strings.Repeat("k", 1025))
	if err != nil {
		t.Fatal(err)
	}
	largeObject, err := json.Marshal(map[string]string{"credential": strings.Repeat("x", 16384)})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		typ     notifications.DestinationType
		raw     json.RawMessage
		want    secretChange
		wantErr bool
	}{
		{name: "absent", typ: "slack", want: secretChange{}},
		{name: "webhook string", typ: "webhook", raw: json.RawMessage(`"k"`), want: secretChange{replace: true, value: []byte("k")}},
		{name: "empty webhook string", typ: "webhook", raw: json.RawMessage(`""`), wantErr: true},
		{name: "long webhook string", typ: "webhook", raw: longWebhook, wantErr: true},
		{name: "webhook object", typ: "webhook", raw: json.RawMessage(`{}`), wantErr: true},
		{name: "slack object", typ: "slack", raw: json.RawMessage(`{"webhook_url":"x"}`), want: secretChange{replace: true, value: []byte(`{"webhook_url":"x"}`)}},
		{name: "oversized slack object", typ: "slack", raw: largeObject, wantErr: true},
		{name: "webhook null", typ: "webhook", raw: json.RawMessage(`null`), want: secretChange{replace: true}},
		{name: "slack null", typ: "slack", raw: json.RawMessage(`null`), want: secretChange{replace: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := destinationSecret(test.typ, test.raw)
			if (err != nil) != test.wantErr {
				t.Fatalf("destinationSecret() error = %v, want error %v", err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Errorf("destinationSecret() = %+v, want %+v", got, test.want)
			}
		})
	}
}
