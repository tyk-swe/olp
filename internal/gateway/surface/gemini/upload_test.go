package gemini

import (
	"encoding/json"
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
