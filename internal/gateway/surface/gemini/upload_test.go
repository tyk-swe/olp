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
	for _, tc := range []struct {
		name     string
		declared declaredUpload
		want     uploadCommand
		header   string
	}{
		{"multipart or start upload finalize", declaredUpload{media: strings.NewReader("hello"), finalize: true}, uploadCommand{upload: true, finalize: true}, "upload, finalize"},
		{"start upload", declaredUpload{media: strings.NewReader("hello")}, uploadCommand{upload: true}, "upload"},
		{"start without media", declaredUpload{}, uploadCommand{}, ""},
	} {
		got := tc.declared.command()
		if got != tc.want {
			t.Errorf("%s: command() = %+v, want %+v", tc.name, got, tc.want)
		}
		if tc.header != "" && got.header() != tc.header {
			t.Errorf("%s: command().header() = %q, want %q", tc.name, got.header(), tc.header)
		}
	}
	for _, tc := range []struct {
		raw    string
		want   uploadCommand
		header string
	}{
		{"query", uploadCommand{query: true}, "upload"},
		{"cancel", uploadCommand{cancel: true}, "cancel"},
		{"upload", uploadCommand{upload: true}, "upload"},
		{"finalize", uploadCommand{finalize: true}, "finalize"},
		{"upload, finalize", uploadCommand{upload: true, finalize: true}, "upload, finalize"},
		{"finalize, upload", uploadCommand{upload: true, finalize: true}, "upload, finalize"},
		{"  finalize , upload ", uploadCommand{upload: true, finalize: true}, "upload, finalize"},
	} {
		parsed, err := parseCommand(tc.raw)
		if err != nil || parsed != tc.want {
			t.Errorf("%q returned %+v %v, want %+v", tc.raw, parsed, err, tc.want)
		}
		if !tc.want.query && parsed.header() != tc.header {
			t.Errorf("%q header() = %q, want %q", tc.raw, parsed.header(), tc.header)
		}
	}
	for _, cmd := range []string{"", "query,upload", "upload,upload", "finalize,finalize", "cancel,finalize", "upload,cancel", "cancel,query", "start"} {
		if _, err := parseCommand(cmd); err == nil {
			t.Errorf("accepted command %q", cmd)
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
	for _, tc := range []struct {
		name      string
		length    int64
		rawOffset string
		state     sessionState
		cmd       uploadCommand
		ok        bool
	}{
		{"standalone finalize at expected without offset", 0, "", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, true},
		{"standalone finalize at expected with matching offset", 0, "8", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, true},
		{"standalone finalize with body", 1, "8", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, false},
		{"standalone finalize with unknown length", -1, "8", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, false},
		{"standalone finalize before expected", 0, "5", sessionState{expected: 8, offset: 5}, uploadCommand{finalize: true}, false},
		{"standalone finalize before expected without offset", 0, "", sessionState{expected: 8, offset: 5}, uploadCommand{finalize: true}, false},
		{"standalone finalize with wrong offset", 0, "7", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, false},
		{"standalone finalize with invalid offset", 0, "-1", sessionState{expected: 8, offset: 8}, uploadCommand{finalize: true}, false},
		{"upload finalize completing length", 5, "3", sessionState{expected: 8, offset: 3}, uploadCommand{upload: true, finalize: true}, true},
		{"upload chunk valid", 2, "3", sessionState{expected: 8, offset: 3}, uploadCommand{upload: true}, true},
	} {
		if err := acceptsChunk(tc.length, tc.rawOffset, tc.state, tc.cmd, 16); (err == nil) != tc.ok {
			t.Errorf("%s: acceptsChunk returned %v, want ok=%v", tc.name, err, tc.ok)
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
