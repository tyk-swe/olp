package console

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsoleAssets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "_app/immutable"), 0700); err != nil {
		t.Fatal(err)
	}
	const index = "<script type=module>start()\n</script>"
	for name, data := range map[string]string{
		"index.html":               index,
		"index.html.br":            "br-index",
		"index.html.gz":            "gz-index",
		"_app/immutable/app.js":    "plain",
		"_app/immutable/app.js.gz": "compressed",
		"logo.svg":                 "logo",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.js")); err != nil {
		t.Fatal(err)
	}
	h, closeRoot, err := Handler(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeRoot() }()
	sum := sha256.Sum256([]byte("start()\n"))
	script := "script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	for _, tc := range []struct{ path, accept, body, coding, cache string }{
		{"/", "", index, "", "no-cache"},
		{"/projects/abc", "gzip, br", "br-index", "br", "no-cache"},
		{"/index.html", "br;q=0, *;q=1", "gz-index", "gzip", "no-cache"},
		{"/", "br;q=0,gzip;q=0", index, "", "no-cache"},
		{"/logo.svg", "gzip", "logo", "", "no-cache"},
		{"/_app/immutable/app.js", "br, GZIP;q=0.4", "compressed", "gzip", "immutable"},
		{"/_app/immutable/app.js", "br", "plain", "", "immutable"},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			r := httptest.NewRequest(method, tc.path, nil)
			r.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			header := w.Header()
			if w.Code != 200 || method == "GET" && w.Body.String() != tc.body || method == "HEAD" && w.Body.Len() != 0 ||
				header.Get("Content-Encoding") != tc.coding || !strings.Contains(header.Get("Cache-Control"), tc.cache) {
				t.Errorf("%s %+v got %d %v %s", method, tc, w.Code, header, w.Body)
			}
			if tc.path != "/logo.svg" && header.Get("Vary") != "Accept-Encoding" {
				t.Errorf("missing Vary for %s", tc.path)
			}
			csp := header.Get("Content-Security-Policy")
			if !strings.Contains(csp, script+";") || !strings.Contains(csp, "frame-ancestors 'none'") {
				t.Errorf("unsafe policy %q", csp)
			}
		}
	}
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest("GET", "/", nil))
	etag := plain.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("expected weak index ETag, got %q", etag)
	}
	for _, accept := range []string{"", "br", "gzip"} {
		req := httptest.NewRequest("GET", "/projects/abc", nil)
		req.Header.Set("Accept-Encoding", accept)
		req.Header.Set("If-None-Match", strings.TrimPrefix(etag, "W/"))
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != 304 || res.Body.Len() != 0 || res.Header().Get("ETag") != etag || res.Header().Get("Cache-Control") != "no-cache" ||
			res.Header().Get("Vary") != "Accept-Encoding" || res.Header().Get("Content-Security-Policy") != plain.Header().Get("Content-Security-Policy") {
			t.Errorf("index revalidation with %q got %d %v", accept, res.Code, res.Header())
		}
	}
	for _, path := range []string{"/missing.js", "/_app/missing", "/escape.js"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 || strings.Contains(w.Body.String(), "private") {
			t.Errorf("%s got %d %s", path, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatal(w)
	}
}

func TestUnbuiltConsole(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, _, err := Handler(root); err == nil {
		t.Fatal("accepted incomplete build")
	}
	h, closeRoot, err := Handler(filepath.Join(root, "missing"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeRoot() }()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}
