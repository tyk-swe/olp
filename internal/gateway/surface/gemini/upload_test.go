package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/resources"
)

func TestResumableUploadProtocol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		protocol, command, length string
		want                      int64
	}{
		{"resumable", "start", "8", 8},
		{"resumable", "start, upload", "1", 1},
		{"resumable", "start, upload, finalize", "", 0},
		{"multipart", "", "", 0},
		{"raw", "start", "1", -1},
		{"resumable", "start", "", -1},
		{"resumable", "start", "9", -1},
		{"resumable", "start", "0", -1},
		{"resumable", "start, finalize", "3", -1},
	} {
		n, err := validateStart(tc.protocol, tc.command, tc.length, 8)
		if (err != nil) != (tc.want < 0) || err == nil && n != tc.want {
			t.Errorf("%+v returned %d %v", tc, n, err)
		}
	}
	for _, cmd := range []string{"query", "upload", "upload, finalize"} {
		parsed, err := parseCommand(cmd)
		if err != nil || parsed.query != (cmd == "query") || parsed.finalize != (cmd == "upload, finalize") {
			t.Errorf("%q returned %+v %v", cmd, parsed, err)
		}
	}
	for _, cmd := range []string{"finalize", "query,upload", "upload,upload"} {
		if _, err := parseCommand(cmd); err == nil {
			t.Errorf("accepted command %s", cmd)
		}
	}
	for _, offset := range []string{"-1", "1.2", "9223372036854775808"} {
		if _, err := parseOffset(offset); err == nil {
			t.Errorf("accepted offset %s", offset)
		}
	}
	for _, tc := range []struct {
		offset, length int64
		final, ok      bool
	}{
		{3, 2, false, true},
		{3, 2, true, false},
		{3, 5, true, true},
		{2, 5, false, false},
		{4, 4, true, false},
		{3, 6, false, false},
		{3, -1, false, false},
	} {
		if err := validateChunk(8, 3, tc.offset, tc.length, tc.final); (err == nil) != tc.ok {
			t.Errorf("chunk %+v returned %v", tc, err)
		}
	}
}

func TestMultipartUploadSeparatesMetadataAndBinary(t *testing.T) {
	t.Parallel()
	const meta = `{"file":{"displayName":"photo","mime_type":"image/png"}}`
	const first = "--x\r\nContent-Type: application/json\r\n\r\n" + meta + "\r\n"
	const full = first + "--x\r\nContent-Type: image/png\r\n\r\n\x00\xff\r\n--x--\r\n"
	body, part, bad := uploadParts(strings.NewReader(full), "x", int64(len(meta)))
	if bad != nil {
		t.Fatal(bad)
	}
	data, err := io.ReadAll(part)
	name, mime, named, failure := parseStartBody(body)
	if err != nil || string(data) != "\x00\xff" || failure != nil || !named || name != "photo" || mime != "image/png" {
		t.Fatalf("metadata %s binary %x, %v %v", body, data, err, failure)
	}
	if _, _, failure := uploadParts(strings.NewReader(first+"--x--\r\n"), "x", 1024); failure == nil {
		t.Error("missing media accepted")
	}
	if _, _, failure := uploadParts(strings.NewReader(full), "x", int64(len(meta)-1)); failure == nil {
		t.Error("oversized metadata accepted")
	}
	for _, raw := range []string{`{"file":1}`, `{"file":{"display_name":2}}`, `{"file":{"displayName":"` + strings.Repeat("é", 257) + `"}}`} {
		if _, _, _, bad := parseStartBody([]byte(raw)); bad == nil {
			t.Errorf("accepted metadata %s", raw)
		}
	}
}

func TestFileProjectionAndPageCursors(t *testing.T) {
	t.Parallel()
	file := resources.LocalID(resources.KindGeminiFile, uuid.New())
	batch := resources.LocalID(resources.KindGeminiBatch, uuid.New())
	const origin = "https://gateway.invalid"
	metadata, state, expiry, err := fileMetadata([]byte(`{"name":"files/native","uri":"private","downloadUri":"private",
"state":"PROCESSING","expirationTime":"2030-01-01T01:00:00+01:00",
"upstream_model":"forged","batch_manifest":{"forged":true},"displayName":"hello"}`), "bound")
	var stored map[string]json.RawMessage
	if err != nil || state != "PROCESSING" || expiry == nil ||
		!expiry.Equal(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)) || json.Unmarshal(metadata, &stored) != nil ||
		string(stored["upstream_model"]) != `"bound"` || stored["batch_manifest"] != nil {
		t.Fatalf("metadata %s, %s %v %v", metadata, state, expiry, err)
	}
	body, err := projectFile(metadata, file, origin)
	var got struct{ Name, URI, DownloadURI, DisplayName string }
	if err != nil || json.Unmarshal(body, &got) != nil || got.Name != "files/"+file ||
		got.URI != origin+"/gemini/v1beta/files/"+file ||
		got.DownloadURI != origin+"/gemini/download/v1beta/files/"+file+":download?alt=media" ||
		got.DisplayName != "hello" || strings.Contains(string(body), "upstream_model") {
		t.Fatalf("projection %s %v", body, err)
	}
	for _, token := range []string{file, batch, pinned.RetainedListCursorPrefix + "cursor", "files/native"} {
		q := url.Values{"pageSize": {"100"}, "pageToken": {token}}
		n, f, fe := filePageCursor(q)
		m, b, be := batchPageCursor(q)
		cursor := strings.HasPrefix(token, pinned.RetainedListCursorPrefix)
		if (fe == nil) != (cursor || token == file) || (be == nil) != (cursor || token == batch) ||
			fe == nil && (f != token || n != 100) || be == nil && (b != token || m != 100) {
			t.Errorf("token %s returned %s %v %s %v", token, f, fe, b, be)
		}
	}
	for _, size := range []string{"0", "101", "1.5"} {
		q := url.Values{"pageSize": {size}}
		_, _, f := filePageCursor(q)
		_, _, b := batchPageCursor(q)
		if f == nil || b == nil {
			t.Errorf("accepted page size %s", size)
		}
	}
}

func TestUploadSessionRequiresConsistentProgress(t *testing.T) {
	t.Parallel()
	state, err := readState(&resources.Resource{Metadata: []byte(`{"expected_length":10,"offset":4}`)})
	if err != nil {
		t.Fatal(err)
	}
	if bad := acceptsChunk(6, "4", state, true, 6); bad != nil {
		t.Fatal(bad)
	}
	if bad := acceptsChunk(6, "4", state, true, 5); bad == nil || bad.Status != 413 {
		t.Fatalf("chunk limit %v", bad)
	}
	if bad := acceptsChunk(-1, "4", state, false, 6); bad == nil || bad.Code != "missing_required_parameter" {
		t.Fatalf("missing length %v", bad)
	}
	for reported, want := range map[string]bool{"": true, "7": true, "6": false, "8": false, "unknown": false} {
		header := http.Header{"X-Goog-Upload-Size-Received": {reported}}
		if offset, ok := receivedOffset(header, state, 3); ok != want || ok && offset != 7 {
			t.Errorf("reported %q yielded %d %t", reported, offset, ok)
		}
	}
	if _, err := readState(&resources.Resource{Metadata: []byte(`{"expected_length":10,"offset":11}`)}); err == nil {
		t.Fatal("resumed beyond declared length")
	}
}
