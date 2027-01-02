//go:build integration

package integration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

func geminiReplies(_ string, nth int) map[string]string {
	now := time.Now().UTC()
	file := fmt.Sprintf(`{"name":"files/%[1]s","displayName":"notes","mimeType":"text/plain","sizeBytes":"5","createTime":%[2]q,"updateTime":%[2]q,"expirationTime":%[3]q,"sha256Hash":"aGFzaA==","uri":"https://provider.invalid/v1beta/files/%[1]s","state":"ACTIVE"}`,
		providerOwned, now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	interaction := func(n int) string {
		return fmt.Sprintf(`{"id":"interaction-%s-%d","status":"completed","model":"gemini-model","steps":[{"type":"model_output","content":[{"type":"text","text":"hello"}]}],"usage":{"total_input_tokens":3,"total_output_tokens":2,"total_tokens":5}}`, providerOwned, n)
	}
	return map[string]string{
		"POST /upload/v1beta/files":                                "",
		"POST /upload/session-" + providerOwned:                    `{"file":` + file + `}`,
		"GET /files/" + providerOwned:                              file,
		"DELETE /files/" + providerOwned:                           `{}`,
		"POST /interactions":                                       interaction(nth),
		"GET /interactions/interaction-" + providerOwned + "-1":    interaction(1),
		"DELETE /interactions/interaction-" + providerOwned + "-1": `{}`,
	}
}

func geminiUploadHeaders(r *http.Request) map[string]string {
	switch r.Header.Get("X-Goog-Upload-Command") {
	case "start":
		return map[string]string{"X-Goog-Upload-URL": "https://" + r.Host + "/upload/session-" + providerOwned, "X-Goog-Upload-Status": "active"}
	case "upload, finalize":
		return map[string]string{"X-Goog-Upload-Status": "final"}
	}
	return nil
}

func geminiKey(key string, extra map[string]string) map[string]string {
	headers := maps.Clone(extra)
	if headers == nil {
		headers = map[string]string{}
	}
	headers["x-goog-api-key"] = key
	return headers
}

type geminiFile struct {
	Name, URI string
}

func TestGeminiUploadResumeAndOffsetMismatch(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	var g *storedGateway
	var interrupted string // session to cancel while the provider holds its next request
	upstream := &retainedUpstream{replies: geminiReplies, headers: func(r *http.Request) map[string]string {
		if session := interrupted; session != "" {
			interrupted = ""
			cancel, err := http.NewRequestWithContext(t.Context(), "POST", g.server.URL+session, nil)
			if err != nil {
				t.Error(err)
				return nil
			}
			for name, value := range geminiKey("owner", map[string]string{"X-OLP-Route": g.plan.slug, "X-Goog-Upload-Command": "cancel"}) {
				cancel.Header.Set(name, value)
			}
			response, err := g.server.Client().Do(cancel)
			if err != nil {
				t.Error(err)
				return nil
			}
			_ = response.Body.Close()
			if response.StatusCode != 200 {
				t.Errorf("cancel during an upload = %d, want 200", response.StatusCode)
			}
		}
		if r.Header.Get("X-Goog-Upload-Command") == "upload" && r.ContentLength == 3 {
			return map[string]string{"X-Goog-Upload-Size-Received": "9"}
		}
		return geminiUploadHeaders(r)
	}}
	g = newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: "gemini-chunks", model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta", secure: true,
		operations: []string{"generation", "batch"}, upstream: upstream,
	})
	g.key(t, "owner")
	start := func() string {
		t.Helper()
		started, _ := g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey("owner", map[string]string{
			"Content-Type": "application/json", "X-Goog-Upload-Protocol": "resumable", "X-Goog-Upload-Command": "start",
			"X-Goog-Upload-Header-Content-Length": "10", "X-Goog-Upload-Header-Content-Type": "text/plain",
		}), `{"file":{"display_name":"notes"}}`, 200)
		session, _ := strings.CutPrefix(started.Get("X-Goog-Upload-URL"), g.server.URL)
		return session
	}
	command := func(session, command, offset, body string, want int) http.Header {
		t.Helper()
		reply, _ := g.send(t, "POST", session, geminiKey("owner", map[string]string{"X-Goog-Upload-Command": command, "X-Goog-Upload-Offset": offset}), body, want)
		return reply
	}
	received := func(session, want, status string) {
		t.Helper()
		reply := command(session, "query", "", "", 200)
		if got := reply.Get("X-Goog-Upload-Size-Received"); got != want || reply.Get("X-Goog-Upload-Status") != status {
			t.Fatalf("session reports %q bytes with status %q, want %q and %q", got, reply.Get("X-Goog-Upload-Status"), want, status)
		}
	}

	session := start()
	received(session, "0", "active")
	command(session, "append", "0", "hello", 400)
	command(session, "query", "", "hello", 400)
	if reply := command(session, "upload", "0", "hello", 200); reply.Get("X-Goog-Upload-Size-Received") != "5" || reply.Get("X-Goog-Upload-Status") != "active" {
		t.Fatalf("first chunk acknowledged as %v, want five bytes on an active session", reply)
	}
	received(session, "5", "active")
	command(session, "upload", "0", "hello", 400)
	command(session, "upload", "5", "far too long", 400)
	command(session, "upload, finalize", "5", "wor", 400)
	received(session, "5", "active")
	if reply := command(session, "upload, finalize", "5", "world", 200); reply.Get("X-Goog-Upload-Size-Received") != "10" || reply.Get("X-Goog-Upload-Status") != "final" {
		t.Fatalf("last chunk acknowledged as %v, want ten bytes on a final session", reply)
	}
	sent := upstream.sent("POST /upload/session-" + providerOwned)
	if len(sent) != 2 || sent[0].body != "hello" || sent[0].upload != "upload@0" || sent[1].body != "world" || sent[1].upload != "upload, finalize@5" {
		t.Fatalf("the provider session received %+v, want the two accepted chunks at offsets 0 and 5", sent)
	}

	broken := start()
	command(broken, "upload", "0", "abc", 502)
	command(broken, "query", "", "", 409)
	command(broken, "upload", "0", "hello", 409)

	for _, last := range []struct{ command, offset, body string }{{"upload", "0", "hello"}, {"finalize", "10", ""}} {
		session := start()
		if last.command == "finalize" {
			command(session, "upload", "0", "helloworld", 200)
		}
		interrupted = session
		command(session, last.command, last.offset, last.body, 409)
		id := session[strings.LastIndex(session, "/")+1:]
		if err := g.store.Update(t.Context(), id, "failed", nil, nil); !errors.Is(err, resources.ErrNotFound) {
			t.Fatalf("marking a cancelled upload failed = %v, want %v", err, resources.ErrNotFound)
		}
		_, raw := g.send(t, "POST", session, geminiKey("owner", map[string]string{"X-Goog-Upload-Command": "query"}), "", 409)
		if !strings.Contains(string(raw), "has been cancelled") {
			t.Fatalf("session after a late %s is %s, want it still cancelled", last.command, raw)
		}
	}
}

func TestGeminiUploadSendsOneChunkPerOffset(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	const send = "POST /upload/session-" + providerOwned
	var g *storedGateway
	var session string
	chunkHeaders := geminiKey("owner", map[string]string{"X-Goog-Upload-Command": "upload", "X-Goog-Upload-Offset": "0"})
	var refuse, overlap atomic.Bool
	upstream := &retainedUpstream{
		replies: geminiReplies,
		headers: func(r *http.Request) map[string]string {
			// A second request for the same offset arrives while the provider holds the first.
			if r.Header.Get("X-Goog-Upload-Command") == "upload" && overlap.CompareAndSwap(true, false) {
				second, err := http.NewRequestWithContext(t.Context(), "POST", g.server.URL+session, strings.NewReader("hello"))
				if err != nil {
					t.Error(err)
					return nil
				}
				second.Header.Set("X-OLP-Route", g.plan.slug)
				for name, value := range chunkHeaders {
					second.Header.Set(name, value)
				}
				response, err := g.server.Client().Do(second)
				if err != nil {
					t.Error(err)
					return nil
				}
				_ = response.Body.Close()
				if response.StatusCode != http.StatusConflict {
					t.Errorf("overlapping chunk = %d, want 409", response.StatusCode)
				}
			}
			return geminiUploadHeaders(r)
		},
		status: func(request string) int {
			if request == send && refuse.CompareAndSwap(true, false) {
				return http.StatusBadRequest
			}
			return http.StatusOK
		},
	}
	g = newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: "gemini-overlap", model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta", secure: true,
		operations: []string{"generation", "batch"}, upstream: upstream,
	})
	g.key(t, "owner")
	started, _ := g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey("owner", map[string]string{
		"Content-Type": "application/json", "X-Goog-Upload-Protocol": "resumable", "X-Goog-Upload-Command": "start",
		"X-Goog-Upload-Header-Content-Length": "10", "X-Goog-Upload-Header-Content-Type": "text/plain",
	}), `{"file":{"display_name":"notes"}}`, 200)
	session, _ = strings.CutPrefix(started.Get("X-Goog-Upload-URL"), g.server.URL)

	// A refused chunk gives up its offset so the client can send it again.
	refuse.Store(true)
	g.send(t, "POST", session, chunkHeaders, "hello", http.StatusBadRequest)
	overlap.Store(true)
	g.send(t, "POST", session, chunkHeaders, "hello", http.StatusOK)
	if sent := upstream.sent(send); len(sent) != 2 {
		t.Fatalf("the provider session received %+v, want the refused chunk and one retry", sent)
	}
	reply, _ := g.send(t, "POST", session, geminiKey("owner", map[string]string{"X-Goog-Upload-Command": "query"}), "", 200)
	if got := reply.Get("X-Goog-Upload-Size-Received"); got != "5" {
		t.Fatalf("session reports %q bytes, want 5", got)
	}
}

func TestGeminiDownloadRetiresProviderDeletedFile(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	// The provider answers the unlisted download with 404.
	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: "gemini-gone", model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta", secure: true,
		operations: []string{"generation", "batch"}, upstream: &retainedUpstream{replies: geminiReplies, headers: geminiUploadHeaders},
	})
	g.key(t, "owner")
	file := g.uploadGeminiFile(t, "owner", "text/plain", "hello")
	_, raw := g.send(t, "GET", "/gemini/download/v1beta/"+file.Name+":download?alt=media", geminiKey("owner", nil), "", http.StatusNotFound)
	if !strings.Contains(string(raw), "No Gemini file with this name exists") {
		t.Fatalf("download of a provider-deleted file = %s, want the missing-file error", raw)
	}
	if _, listed := g.send(t, "GET", "/gemini/v1beta/files", geminiKey("owner", nil), "", 200); strings.Contains(string(listed), file.Name) {
		t.Fatalf("a provider-deleted file is still listed: %s", listed)
	}
}

func TestGeminiStartUploadCommands(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	upstream := &retainedUpstream{
		replies: func(request string, nth int) map[string]string {
			replies := geminiReplies(request, nth)
			const finalize = "POST /upload/session-" + providerOwned
			replies[finalize] = strings.Replace(replies[finalize], "files/"+providerOwned, fmt.Sprintf("files/%s-%d", providerOwned, nth), 1)
			return replies
		},
		headers: geminiUploadHeaders,
	}
	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: "gemini-start-commands", model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta", secure: true,
		operations: []string{"generation", "batch"}, upstream: upstream,
	})
	g.key(t, "owner")

	const boundary = "gemini-boundary"
	multipartBody := "--" + boundary + "\r\n" +
		"Content-Type: application/json; charset=UTF-8\r\n\r\n" +
		`{"file":{"display_name":"notes"}}` + "\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Type: text/plain\r\n\r\n" +
		"hello\r\n" +
		"--" + boundary + "--\r\n"

	reply, _ := g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey("owner", map[string]string{
		"Content-Type":           "multipart/related; boundary=" + boundary,
		"X-Goog-Upload-Protocol": "multipart",
	}), multipartBody, 200)
	if reply.Get("X-Goog-Upload-Status") != "final" || reply.Get("X-Goog-Upload-Size-Received") != "5" {
		t.Fatalf("multipart upload returned headers %v, want final with 5 bytes received", reply)
	}

	reply, _ = g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey("owner", map[string]string{
		"Content-Type":           "text/plain",
		"X-Goog-Upload-Protocol": "resumable",
		"X-Goog-Upload-Command":  "start, upload, finalize",
	}), "hello", 200)
	if reply.Get("X-Goog-Upload-Status") != "final" || reply.Get("X-Goog-Upload-Size-Received") != "5" {
		t.Fatalf("start, upload, finalize returned headers %v, want final with 5 bytes received", reply)
	}

	reply, _ = g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey("owner", map[string]string{
		"Content-Type":                        "text/plain",
		"X-Goog-Upload-Protocol":              "resumable",
		"X-Goog-Upload-Command":               "start, upload",
		"X-Goog-Upload-Header-Content-Length": "10",
		"X-Goog-Upload-Header-Content-Type":   "text/plain",
	}), "hello", 200)
	if reply.Get("X-Goog-Upload-Status") != "active" || reply.Get("X-Goog-Upload-Size-Received") != "5" || !strings.HasPrefix(reply.Get("X-Goog-Upload-URL"), g.server.URL+"/gemini/upload/") {
		t.Fatalf("start, upload returned headers %v, want active session with 5 bytes received", reply)
	}

	sent := upstream.sent("POST /upload/session-" + providerOwned)
	want := []string{"upload, finalize@0", "upload, finalize@0", "upload@0"}
	if len(sent) != len(want) {
		t.Fatalf("provider session received %d calls (%+v), want %d", len(sent), sent, len(want))
	}
	for i, w := range want {
		if sent[i].body != "hello" || sent[i].upload != w {
			t.Errorf("call %d = %+v, want body %q and upload %q", i, sent[i], "hello", w)
		}
	}
}

func TestGeminiInteractionsReserveOutputTokens(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	const slug, model = "gemini-interactions", "gemini-model"
	upstream := &retainedUpstream{replies: geminiReplies}
	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: slug, model: model, kind: "gemini", surface: "gemini", profile: "gemini-interactions", version: "/v1beta", secure: true,
		operations: []string{"generation"}, upstream: upstream, limits: &routing.Limits{OutputTokensPerMinute: new(int64(100))},
	})
	g.key(t, "owner")
	const interactions = "/gemini/v1beta/interactions"
	headers := geminiKey("owner", map[string]string{"Content-Type": "application/json"})
	create := func(replyBound string) string {
		return `{"model":"` + slug + `","input":"hi","generation_config":{"max_output_tokens":` + replyBound + `}}`
	}

	g.send(t, "POST", interactions, headers, create("500"), 429)
	if sent := upstream.sent("POST /interactions"); len(sent) != 0 {
		t.Fatalf("an Interaction allowed 500 output tokens reached the provider under a 100 token output limit: %+v", sent)
	}
	g.send(t, "POST", interactions, headers, create("50"), 200)
}

func geminiBatchReplies(request string, nth int) map[string]string {
	const native = "batches/batch-" + providerOwned
	batch := func(state, extra string) string {
		return `{"name":"` + native + `","metadata":{"state":"` + state + `","model":"models/gemini-model","displayName":"nightly","createTime":"2026-01-01T00:00:00Z","batchStats":{"requestCount":"2"},"inputConfig":{"fileName":"files/` + providerOwned + `-2"}` + extra + `}}`
	}
	replies := geminiReplies(request, nth)
	const finalize = "POST /upload/session-" + providerOwned
	replies[finalize] = strings.Replace(replies[finalize], "files/"+providerOwned, fmt.Sprintf("files/%s-%d", providerOwned, nth), 1)
	replies["POST /models/gemini-model:batchGenerateContent"] = batch("BATCH_STATE_PENDING", "")
	replies["GET /"+native] = batch("BATCH_STATE_SUCCEEDED", `,"output":{"responsesFile":"files/output-`+providerOwned+`"}`)
	replies["POST /"+native+":cancel"] = `{}`
	replies["DELETE /"+native] = `{}`
	return replies
}

type geminiBatch struct {
	Name     string
	Metadata struct {
		Model, State string
		InputConfig  struct{ FileName string }
		Output       struct{ ResponsesFile string }
	}
}

func geminiBatchLine(key string) string {
	return `{"key":"` + key + `","request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}}`
}

func (g *storedGateway) uploadGeminiFile(t *testing.T, key, contentType, content string) geminiFile {
	t.Helper()
	started, _ := g.send(t, "POST", "/gemini/upload/v1beta/files", geminiKey(key, map[string]string{
		"Content-Type": "application/json", "X-Goog-Upload-Protocol": "resumable", "X-Goog-Upload-Command": "start",
		"X-Goog-Upload-Header-Content-Length": strconv.Itoa(len(content)), "X-Goog-Upload-Header-Content-Type": contentType,
	}), `{"file":{"display_name":"notes"}}`, 200)
	session, found := strings.CutPrefix(started.Get("X-Goog-Upload-URL"), g.server.URL)
	if !found {
		t.Fatalf("upload session is %q, want a session on the gateway", started.Get("X-Goog-Upload-URL"))
	}
	_, raw := g.send(t, "POST", session, geminiKey(key, map[string]string{"X-Goog-Upload-Command": "upload, finalize", "X-Goog-Upload-Offset": "0"}), content, 200)
	var uploaded struct{ File geminiFile }
	if err := json.Unmarshal(raw, &uploaded); err != nil {
		t.Fatal(err)
	}
	return uploaded.File
}

func TestGeminiBatchesBindFilesAndIsolateKeys(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	const slug = "gemini-batches"
	const create = "/gemini/v1beta/models/" + slug + ":batchGenerateContent"
	const native = "batches/batch-" + providerOwned
	upstream := &retainedUpstream{replies: geminiBatchReplies, headers: geminiUploadHeaders}
	g := newStoredGateway(t, newUsageFixture(t, pool), storedPlan{
		slug: slug, model: "gemini-model", kind: "gemini", surface: "gemini", version: "/v1beta", secure: true,
		operations: []string{"generation", "batch"}, upstream: upstream,
	})
	g.key(t, "owner")
	g.key(t, "stranger")
	owner := geminiKey("owner", map[string]string{"Content-Type": "application/json"})
	stranger := geminiKey("stranger", map[string]string{"Content-Type": "application/json"})
	fromFile := func(name string) string {
		return `{"batch":{"display_name":"nightly","input_config":{"file_name":"` + name + `"}}}`
	}
	inline := func(first, second string) string {
		item := func(key string) string {
			return `{"request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}]},"metadata":{"key":"` + key + `"}}`
		}
		return `{"batch":{"display_name":"nightly","input_config":{"requests":{"requests":[` + item(first) + `,` + item(second) + `]}}}}`
	}

	g.send(t, "POST", create, owner, inline("a", "a"), 400)
	g.send(t, "POST", create, geminiKey("owner", map[string]string{"X-OLP-Route": "another-route"}), inline("a", "b"), 400)
	prose := g.uploadGeminiFile(t, "owner", "text/plain", "hello")
	g.send(t, "POST", create, owner, fromFile(prose.Name), 422)
	input := g.uploadGeminiFile(t, "owner", "application/jsonl", geminiBatchLine("a")+"\n"+geminiBatchLine("b")+"\n")
	g.send(t, "POST", create, stranger, fromFile(input.Name), 404)
	repeated := g.uploadGeminiFile(t, "owner", "application/jsonl", geminiBatchLine("a")+"\n"+geminiBatchLine("a")+"\n")
	g.send(t, "POST", create, owner, fromFile(repeated.Name), 422)
	if sent := upstream.sent("POST /models/gemini-model:batchGenerateContent"); len(sent) != 0 {
		t.Fatalf("refused batches reached the provider: %+v", sent)
	}

	var created geminiBatch
	_, raw := g.send(t, "POST", create, owner, fromFile(input.Name), 200)
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Name, "batches/gemini_batch_") || created.Metadata.Model != "models/"+slug || created.Metadata.InputConfig.FileName != input.Name {
		t.Fatalf("created batch is %s, want a gateway batch on the route naming the caller's input file", raw)
	}
	sent := upstream.sent("POST /models/gemini-model:batchGenerateContent")
	if len(sent) != 1 || sent[0].key != "listed-secret" || !strings.Contains(sent[0].body, `"fileName":"files/`+providerOwned+`-2"`) || strings.Contains(sent[0].body, input.Name) {
		t.Fatalf("provider received %+v, want one batch under the provider credential naming the provider's file", sent)
	}

	batch := "/gemini/v1beta/" + created.Name
	g.send(t, "GET", batch, stranger, "", 404)
	g.send(t, "POST", batch+":cancel", stranger, "", 404)
	g.send(t, "DELETE", batch, stranger, "", 404)
	if _, listed := g.send(t, "GET", "/gemini/v1beta/batches", stranger, "", 200); strings.Contains(string(listed), created.Name) {
		t.Fatalf("another key listed the batch: %s", listed)
	}

	var finished geminiBatch
	_, raw = g.send(t, "GET", batch, owner, "", 200)
	if err := json.Unmarshal(raw, &finished); err != nil {
		t.Fatal(err)
	}
	output := finished.Metadata.Output.ResponsesFile
	if finished.Name != created.Name || finished.Metadata.State != "BATCH_STATE_SUCCEEDED" || !strings.HasPrefix(output, "files/gemini_file_") || output == input.Name {
		t.Fatalf("finished batch is %s, want the same batch with a gateway output file of its own", raw)
	}
	var again geminiBatch
	_, raw = g.send(t, "GET", batch, owner, "", 200)
	if err := json.Unmarshal(raw, &again); err != nil {
		t.Fatal(err)
	}
	if again.Metadata.Output.ResponsesFile != output {
		t.Fatalf("output file changed from %q to %q between reads", output, again.Metadata.Output.ResponsesFile)
	}
	g.send(t, "GET", "/gemini/v1beta/"+output, stranger, "", 404)
	if _, listed := g.send(t, "GET", "/gemini/v1beta/batches", owner, "", 200); !strings.Contains(string(listed), created.Name) || !strings.Contains(string(listed), output) {
		t.Fatalf("owner listing is %s, want the batch and its output file", listed)
	}

	g.send(t, "POST", batch+":cancel", owner, "", 200)
	g.send(t, "DELETE", batch, owner, "", 409)
	if cancelled, deleted := upstream.sent("POST /"+native+":cancel"), upstream.sent("DELETE /"+native); len(cancelled) != 1 || len(deleted) != 0 {
		t.Fatalf("provider saw %d cancels and %d deletes, want one cancel and no delete while the batch is unsettled", len(cancelled), len(deleted))
	}
}
