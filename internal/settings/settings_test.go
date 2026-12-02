package settings

import "testing"

func TestTraceURLTemplateValidation(t *testing.T) {
	for _, v := range []string{"", "https://traces.example.test/view?trace={trace_id}", "https://traces.example.test/#/trace/{trace_id}"} {
		if !validTraceURLTemplate(v) {
			t.Errorf("refused template %q", v)
		}
	}
	for _, v := range []string{"http://traces.example.test/{trace_id}", "https://traces.example.test", "https:///{trace_id}", "https://user:secret@example.test/{trace_id}", "https://traces.example.test/{trace_id}/{request_id}"} {
		if validTraceURLTemplate(v) {
			t.Errorf("accepted template %q", v)
		}
	}
}
