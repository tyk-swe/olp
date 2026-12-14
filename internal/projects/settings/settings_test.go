package settings

import "testing"

func TestTraceURLTemplateValidation(t *testing.T) {
	for _, v := range []string{"", "http://traces.example.test/view?filter={query}&id={trace_id}", "https://traces.example.test/view?trace={trace_id}", "https://traces.example.test/#/trace/{trace_id}", "https://traces.example.test:65535/{trace_id}"} {
		if !validTraceURLTemplate(v) {
			t.Errorf("refused template %q", v)
		}
	}
	for _, v := range []string{"ftp://traces.example.test/{trace_id}", "https://traces.example.test", "https:///{trace_id}", "https://user:secret@example.test/{trace_id}", "https://traces.example.test/{trace_id}/{request_id}", "https://traces.example.test:65536/{trace_id}"} {
		if validTraceURLTemplate(v) {
			t.Errorf("accepted template %q", v)
		}
	}
}
