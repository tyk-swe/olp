package traces

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const traceIDHex = "abcdef00112233445566778899abcdef"
const spanIDHex = "1122334455667788"

func jsonBatch(spans string) string {
	return `{"resourceSpans":[{"scopeSpans":[{"spans":[` + spans + `]}]}]}`
}

func TestDecodeOTLPJSON(t *testing.T) {
	t.Parallel()
	const root = `{"traceId":"` + traceIDHex + `","spanId":"` + spanIDHex + `","parentSpanId":"","status":{"code":1},
	"attributes":[
		{"key":"gen_ai.usage.input_tokens","value":{"intValue":"9007199254740993"}},
		{"key":"gen_ai.usage.output_tokens","value":{"intValue":7}},
		{"key":"http.response.status_code","value":{"intValue":200}},
		{"key":"user.prompt","value":{"stringValue":"private"}}
	],"unknown":{"traceId":false}}`
	const child = `{"traceId":"` + traceIDHex + `","spanId":"8877665544332211","parentSpanId":"` + spanIDHex + `",
	"links":[{"traceId":"` + traceIDHex + `","spanId":"` + spanIDHex + `"}],"status":{"code":2},
	"attributes":[{"key":"gen_ai.usage.input_tokens","value":{"intValue":-1}},
	{"key":"gen_ai.usage.reasoning.output_tokens","value":{"intValue":5}},
	{"key":"http.response.status_code","value":{"intValue":99}}]}`
	const nullStatus = `{"traceId":"` + traceIDHex + `","spanId":"0011223344556677","status":null}`
	request, err := decodeOTLPJSON([]byte(jsonBatch(root + "," + child + "," + nullStatus)))
	if err != nil {
		t.Fatal(err)
	}
	spans := traceSpans(request)
	if len(spans) != 3 || !validTraceSpan(spans[0]) || !validTraceSpan(spans[1]) || !validTraceSpan(spans[2]) {
		t.Fatalf("invalid spans: %v", spans)
	}
	first, second, third := makeTraceRecord(spans[0]), makeTraceRecord(spans[1]), makeTraceRecord(spans[2])
	if first.TraceID != traceIDHex || first.SpanID != spanIDHex || first.ParentID != "" || second.ParentID != first.SpanID || first.Status != 1 || second.Status != 2 || third.Status != 0 {
		t.Fatalf("decoded records: %+v, %+v, %+v", first, second, third)
	}
	links := spans[1].GetLinks()
	if len(links) != 1 || hex.EncodeToString(links[0].GetTraceId()) != traceIDHex || hex.EncodeToString(links[0].GetSpanId()) != spanIDHex {
		t.Fatalf("decoded links: %v", links)
	}
	for _, tc := range []struct {
		attrs traceAttributes
		want  map[string]int64
	}{
		{first.Attributes, map[string]int64{"gen_ai.usage.input_tokens": 9007199254740993, "gen_ai.usage.output_tokens": 7, "http.response.status_code": 200}},
		{second.Attributes, map[string]int64{}},
	} {
		data, err := json.Marshal(tc.attrs)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]int64
		if err := json.Unmarshal(data, &got); err != nil || got == nil || !maps.Equal(got, tc.want) {
			t.Fatalf("stored attributes %s, want %v", data, tc.want)
		}
	}
}

func TestDecodeOTLPJSONRejectsInvalidIDs(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{
		`"traceId":"short"`, `"spanId":"0123456789abcdeg"`, `"parentSpanId":null`, `"traceId":23`,
		`"trace_id":"q83vABEiM0RVZneImaq7zQ=="`, `"span_id":"ESIzRFVmd4g="`, `"parent_span_id":"ESIzRFVmd4g="`,
		`"traceId":"` + traceIDHex + `","spanId":"` + spanIDHex + `","status":{"code":"STATUS_CODE_OK"}`,
		`"links":[{"spanId":[] }]`, `"links":[{"traceId":""}]`, `"links":[{"trace_id":"q83vABEiM0RVZneImaq7zQ=="}]`,
	} {
		if _, err := decodeOTLPJSON([]byte(jsonBatch("{" + fields + "}"))); err == nil {
			t.Errorf("accepted %s", fields)
		}
	}
	if _, err := decodeOTLPJSON([]byte(`{"resource_spans":[]}`)); err == nil {
		t.Error("accepted snake_case resource_spans")
	}
}

type traceWriter struct{}

func (traceWriter) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ProjectID: &token, Policy: authority.KeyPolicy{Scopes: []string{token}}}, nil
}

type batchStore struct{ reserveErr error }

func (s batchStore) reserve(context.Context, authority.Authority) ([]*admission.Lease, error) {
	return nil, s.reserveErr
}
func (batchStore) persist(_ context.Context, _ authority.Authority, records []traceRecord) (int64, error) {
	seen := map[string]bool{}
	for _, record := range records {
		seen[record.TraceID+record.SpanID] = true
	}
	return int64(len(seen)), nil
}

func gzipped(t *testing.T, body string) string {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.String()
}

func TestIngestResponsesAndMetrics(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(m)
	const span = `{"traceId":"` + traceIDHex + `","spanId":"` + spanIDHex + `"}`
	const writer = "traces_write"
	cases := []struct {
		name, contentType, encoding, token, body string
		status                                   int
		code                                     codes.Code
	}{
		{"compressed batch", "application/json; charset=utf-8", "gzip", writer, gzipped(t, jsonBatch(strings.Join([]string{span, span, strings.Replace(span, spanIDHex, "8877665544332211", 1)}, ","))), 200, codes.OK},
		{"empty protobuf", protobufType, "identity", writer, "", 200, codes.OK},
		{"invalid hex", jsonType, "", writer, jsonBatch(`{"traceId":"bad"}`), 400, codes.InvalidArgument},
		{"invalid protobuf", protobufType, "", writer, "bad", 400, codes.InvalidArgument},
		{"invalid span", jsonType, "", writer, jsonBatch(span + ",{}"), 400, codes.InvalidArgument},
		{"oversized batch", jsonType, "", writer, jsonBatch(strings.Repeat("{},", traceSpanLimit) + "{}"), 400, codes.InvalidArgument},
		{"compressed body limit", jsonType, "gzip", writer, gzipped(t, strings.Repeat(" ", traceBodyLimit)+"{}"), 413, codes.ResourceExhausted},
		{"unsupported encoding", jsonType, "lz4", writer, "", 415, codes.InvalidArgument},
		{"unsupported type", "text/plain", "", writer, "", 415, codes.InvalidArgument},
		{"json auth", jsonType, "", "", "", 401, codes.Unauthenticated},
		{"default auth", "", "", "", "", 401, codes.Unauthenticated},
		{"forbidden", jsonType, "", "tools", "", 403, codes.PermissionDenied},
		{"rate limit", protobufType, "", writer, "", 429, codes.ResourceExhausted},
		{"missing store", jsonType, "", writer, "", 503, codes.Unavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := New(traceWriter{}, nil, &Store{Metrics: m})
			switch tc.status {
			case http.StatusTooManyRequests:
				handler.store = batchStore{reserveErr: &limits.ExceededError{}}
			case http.StatusServiceUnavailable:
			default:
				handler.store = batchStore{}
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/traces", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			r.Header.Set("Content-Encoding", tc.encoding)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			format, success, unmarshal := protobufType, "", proto.Unmarshal
			if strings.HasPrefix(tc.contentType, jsonType) {
				format, success, unmarshal = jsonType, "{}", protojson.Unmarshal
			}
			if w.Code != tc.status || w.Header().Get("Content-Type") != format {
				t.Fatalf("response %d, %v: %q", w.Code, w.Header(), w.Body)
			}
			if tc.status == http.StatusOK {
				if w.Body.String() != success {
					t.Fatalf("success body %q", w.Body)
				}
				return
			}
			status := &statuspb.Status{}
			if err := unmarshal(w.Body.Bytes(), status); err != nil || status.Code != int32(tc.code) || status.Message == "" {
				t.Fatalf("error response %q: %v", w.Body, err)
			}
		})
	}
	problems, err := testutil.GatherAndLint(registry)
	if err != nil || len(problems) != 0 {
		t.Fatalf("metric lint: %v, %v", problems, err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 3 {
		t.Fatalf("metric families: %v", families)
	}
	for _, family := range families {
		var want map[string]float64
		switch family.GetName() {
		case "olp_trace_ingest_duration_seconds":
			h := family.Metric[0].GetHistogram()
			if h.GetSampleCount() != uint64(len(cases)) || h.GetSampleSum() <= 0 {
				t.Fatalf("request duration: %v", h)
			}
			continue
		case "olp_trace_ingest_requests_total":
			want = map[string]float64{"accepted": 2, "invalid": 4, "too_large": 1, "unsupported_media_type": 2, "unauthenticated": 2, "forbidden": 1, "rate_limited": 1, "unavailable": 1}
		case "olp_trace_ingest_spans_total":
			want = map[string]float64{"accepted": 2, "deduplicated": 1, "rejected": float64(traceSpanLimit + 3)}
		default:
			t.Fatalf("unexpected metric %s", family.GetName())
		}
		got := map[string]float64{}
		for _, metric := range family.Metric {
			if len(metric.Label) != 1 || metric.Label[0].GetName() != "outcome" {
				t.Fatalf("labels: %v", metric.Label)
			}
			got[metric.Label[0].GetValue()] = metric.GetCounter().GetValue()
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s = %v, want %v", family.GetName(), got, want)
		}
	}
}
