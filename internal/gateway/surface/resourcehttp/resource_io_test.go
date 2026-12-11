package resourcehttp

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFileDownloadHeadersForceAttachmentForHTML(t *testing.T) {
	t.Parallel()
	const body = "<html><body>hello</body></html>"
	recorder := httptest.NewRecorder()
	setFileDownloadHeaders(recorder.Header(), "text/html; charset=utf-8", int64(len(body)))
	if _, err := recorder.WriteString(body); err != nil {
		t.Fatal(err)
	}
	response := recorder.Result()
	defer func() { _ = response.Body.Close() }()
	if got := response.Header.Get("Content-Disposition"); got != "attachment" {
		t.Errorf("Content-Disposition = %q, want attachment", got)
	}
	if got := response.Header.Get("Content-Security-Policy"); !strings.Contains(got, "sandbox") {
		t.Errorf("Content-Security-Policy = %q, want sandbox policy", got)
	}
	if got := response.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header.Get("Content-Length"); got != fmt.Sprint(len(body)) {
		t.Errorf("Content-Length = %q", got)
	}
}
