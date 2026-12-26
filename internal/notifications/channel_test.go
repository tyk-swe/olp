package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func loopbackPolicy() egress.Policy {
	return egress.Policy{Strict: true,
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
}

func openDestination(typ DestinationType, rawURL, configuration, secret string) error {
	policy := loopbackPolicy()
	stored, err := DestinationConfiguration(json.RawMessage(configuration))
	if err != nil {
		return err
	}
	if _, err := (Destination{Type: typ, URL: rawURL, Configuration: stored}).open(&policy, []byte(secret)); err != nil {
		return err
	}
	return nil
}

func sendDestination(ctx context.Context, t *testing.T, typ DestinationType, rawURL, secret string) Failure {
	t.Helper()
	m, err := newMessage([]byte(`{"version":1,"event":"worker.stale","evidence":{"task":"usage"}}`),
		EventWorkerStale, "stale workers", "olp:incident:1", false, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return sendErrorCode(NewSender(loopbackPolicy()).send(ctx, Destination{Type: typ, URL: rawURL, Configuration: json.RawMessage(`{}`)}, []byte(secret), m))
}

type openCase struct {
	name, url, configuration, secret string
	ok                               bool
}

func TestOpenWebhookDestination(t *testing.T) {
	t.Parallel()
	for _, test := range []openCase{
		{name: "https", url: "https://hooks.example.com/olp", ok: true},
		{name: "signed", url: "https://hooks.example.com/olp", secret: "signing-key", ok: true},
		{name: "empty configuration object", url: "https://hooks.example.com/olp", configuration: `{}`, ok: true},
		{name: "plain http on allowed host", url: "http://127.0.0.1:8080/olp", ok: true},
		{name: "plain http elsewhere", url: "http://hooks.example.com/olp"},
		{name: "query", url: "https://hooks.example.com/olp?token=1", ok: true},
		{name: "fragment", url: "https://hooks.example.com/olp#section"},
		{name: "userinfo", url: "https://user:pass@hooks.example.com/olp"},
		{name: "blocked network", url: "https://10.0.0.1/olp"},
		{name: "surrounding whitespace", url: " https://hooks.example.com/olp"},
		{name: "configuration fields", url: "https://hooks.example.com/olp", configuration: `{"channel":"ops"}`},
		{name: "configuration not an object", url: "https://hooks.example.com/olp", configuration: `[]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := openDestination(DestinationTypeWebhook, test.url, test.configuration, test.secret); (err == nil) != test.ok {
				t.Fatalf("open() error = %v, want ok %t", err, test.ok)
			}
		})
	}
}

func TestOpenChatDestination(t *testing.T) {
	t.Parallel()
	const hook = `{"webhook_url":"https://hooks.example.com/services/T/B/x"}`
	cases := []openCase{
		{name: "bare origin", url: "https://hooks.example.com", secret: hook, ok: true},
		{name: "hook keeps query", url: "https://hooks.example.com", secret: `{"webhook_url":"https://hooks.example.com/services/x?sig=abc"}`, ok: true},
		{name: "plain http on allowed host", url: "http://127.0.0.1:9000", secret: `{"webhook_url":"http://127.0.0.1:9000/hook"}`, ok: true},
		{name: "origin with path", url: "https://hooks.example.com/services", secret: hook},
		{name: "origin with query", url: "https://hooks.example.com?team=ops", secret: hook, ok: true},
		{name: "origin with fragment", url: "https://hooks.example.com#ops", secret: hook},
		{name: "origin with userinfo", url: "https://user@hooks.example.com", secret: hook},
		{name: "origin with surrounding whitespace", url: "https://hooks.example.com ", secret: hook},
		{name: "plain http elsewhere", url: "http://hooks.example.com", secret: `{"webhook_url":"http://hooks.example.com/services/x"}`},
		{name: "blocked network", url: "https://10.0.0.1", secret: `{"webhook_url":"https://10.0.0.1/hook"}`},
		{name: "configuration fields", url: "https://hooks.example.com", configuration: `{"channel":"#ops"}`, secret: hook},
		{name: "missing secret", url: "https://hooks.example.com"},
		{name: "secret string", url: "https://hooks.example.com", secret: `"https://hooks.example.com/services/x"`},
		{name: "secret key case", url: "https://hooks.example.com", secret: `{"WEBHOOK_URL":"https://hooks.example.com/services/x"}`},
		{name: "secret null value", url: "https://hooks.example.com", secret: `{"webhook_url":null}`},
		{name: "secret empty value", url: "https://hooks.example.com", secret: `{"webhook_url":""}`},
		{name: "secret extra key", url: "https://hooks.example.com", secret: `{"webhook_url":"https://hooks.example.com/services/x","channel":"#ops"}`},
		{name: "hook on another origin", url: "https://hooks.example.com", secret: `{"webhook_url":"https://other.example.com/services/x"}`},
		{name: "hook on another port", url: "https://hooks.example.com", secret: `{"webhook_url":"https://hooks.example.com:8443/services/x"}`},
		{name: "hook with another scheme", url: "https://hooks.example.com", secret: `{"webhook_url":"http://hooks.example.com/services/x"}`},
		{name: "hook with userinfo", url: "https://hooks.example.com", secret: `{"webhook_url":"https://user:pass@hooks.example.com/services/x"}`},
		{name: "hook too long", url: "https://hooks.example.com", secret: `{"webhook_url":"https://hooks.example.com/` + strings.Repeat("x", 2048) + `"}`},
		{name: "origin with default https port", url: "https://hooks.example.com:443", secret: hook, ok: true},
		{name: "hook with default https port", url: "https://hooks.example.com", secret: `{"webhook_url":"https://hooks.example.com:443/services/x"}`, ok: true},
		{name: "origin with default http port", url: "http://127.0.0.1:80", secret: `{"webhook_url":"http://127.0.0.1/hook"}`, ok: true},
		{name: "hook with default http port", url: "http://127.0.0.1", secret: `{"webhook_url":"http://127.0.0.1:80/hook"}`, ok: true},
		{name: "matching custom port", url: "https://hooks.example.com:8443", secret: `{"webhook_url":"https://hooks.example.com:8443/services/x"}`, ok: true},
		{name: "hook host case", url: "https://hooks.example.com", secret: `{"webhook_url":"https://HOOKS.example.com/services/x"}`, ok: true},
		{name: "hook without the custom port", url: "https://hooks.example.com:8443", secret: hook},
	}
	for _, typ := range []DestinationType{DestinationTypeSlack, DestinationTypeMsteams, DestinationTypeDiscord} {
		for _, test := range cases {
			t.Run(string(typ)+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				if err := openDestination(typ, test.url, test.configuration, test.secret); (err == nil) != test.ok {
					t.Fatalf("open() error = %v, want ok %t", err, test.ok)
				}
			})
		}
	}
}

func TestOpenPagerDutyDestination(t *testing.T) {
	t.Parallel()
	const target = "https://events.pagerduty.example/v2/enqueue"
	for _, test := range []openCase{
		{name: "routing key", url: target, secret: `{"routing_key":"R0UT1NG"}`, ok: true},
		{name: "missing secret", url: target},
		{name: "secret key case", url: target, secret: `{"ROUTING_KEY":"R0UT1NG"}`},
		{name: "secret null value", url: target, secret: `{"routing_key":null}`},
		{name: "secret empty value", url: target, secret: `{"routing_key":""}`},
		{name: "secret extra key", url: target, secret: `{"routing_key":"R0UT1NG","service":"ops"}`},
		{name: "secret too long", url: target, secret: `{"routing_key":"` + strings.Repeat("r", 513) + `"}`},
		{name: "query", url: target + "?region=eu", ok: true, secret: `{"routing_key":"R0UT1NG"}`},
		{name: "plain http elsewhere", url: "http://events.pagerduty.example/v2/enqueue", secret: `{"routing_key":"R0UT1NG"}`},
		{name: "configuration fields", url: target, configuration: `{"severity":"critical"}`, secret: `{"routing_key":"R0UT1NG"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := openDestination(DestinationTypePagerduty, test.url, test.configuration, test.secret); (err == nil) != test.ok {
				t.Fatalf("open() error = %v, want ok %t", err, test.ok)
			}
		})
	}
}

func TestOpenEmailDestination(t *testing.T) {
	t.Parallel()
	const (
		target      = "smtps://smtp.example.com:465"
		valid       = `{"from":"OLP <olp@example.com>","to":["ops@example.com"]}`
		credentials = `{"username":"olp","password":"hunter2"}`
	)
	recipients, err := json.Marshal(slices.Repeat([]string{"ops@example.com"}, 51))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []openCase{
		{name: "implicit tls", url: target, configuration: valid, ok: true},
		{name: "starttls with credentials", url: "smtp+starttls://smtp.example.com:587", configuration: `{"from":"olp@example.com","to":["ops@example.com","oncall@example.com"],"subject_prefix":"[OLP]"}`, secret: credentials, ok: true},
		{name: "empty credentials object", url: target, configuration: valid, secret: `{}`, ok: true},
		{name: "allowed loopback host", url: "smtps://127.0.0.1:465", configuration: valid, ok: true},
		{name: "null optional fields", url: target, configuration: `{"from":"olp@example.com","to":["ops@example.com"],"subject_prefix":null,"ca_certificate":null}`, ok: true},
		{name: "configuration key case", url: target, configuration: `{"From":"olp@example.com","TO":["ops@example.com"],"Subject_Prefix":"[OLP]"}`, ok: true},
		{name: "plain smtp", url: "smtp://smtp.example.com:25", configuration: valid},
		{name: "https scheme", url: "https://smtp.example.com:465", configuration: valid},
		{name: "missing port", url: "smtps://smtp.example.com", configuration: valid},
		{name: "userinfo", url: "smtps://olp@smtp.example.com:465", configuration: valid},
		{name: "query", url: target + "?auth=plain", configuration: valid},
		{name: "fragment", url: target + "#relay", configuration: valid},
		{name: "path", url: target + "/relay", configuration: valid},
		{name: "blocked network", url: "smtps://10.0.0.1:465", configuration: valid},
		{name: "missing configuration", url: target},
		{name: "unknown field", url: target, configuration: `{"from":"olp@example.com","to":["ops@example.com"],"cc":["audit@example.com"]}`},
		{name: "null from", url: target, configuration: `{"from":null,"to":["ops@example.com"]}`},
		{name: "null to", url: target, configuration: `{"from":"olp@example.com","to":null}`},
		{name: "no recipients", url: target, configuration: `{"from":"olp@example.com","to":[]}`},
		{name: "too many recipients", url: target, configuration: `{"from":"olp@example.com","to":` + string(recipients) + `}`},
		{name: "invalid from address", url: target, configuration: `{"from":"not an address","to":["ops@example.com"]}`},
		{name: "invalid to address", url: target, configuration: `{"from":"olp@example.com","to":["ops"]}`},
		{name: "crlf in from", url: target, configuration: `{"from":"olp@example.com\r\nBcc: audit@example.com","to":["ops@example.com"]}`},
		{name: "crlf in to", url: target, configuration: `{"from":"olp@example.com","to":["ops@example.com\r\nBcc: audit@example.com"]}`},
		{name: "crlf in subject prefix", url: target, configuration: `{"from":"olp@example.com","to":["ops@example.com"],"subject_prefix":"[OLP]\r\nBcc: audit@example.com"}`},
		{name: "invalid ca certificate", url: target, configuration: `{"from":"olp@example.com","to":["ops@example.com"],"ca_certificate":"not pem"}`},
		{name: "username without password", url: target, configuration: valid, secret: `{"username":"olp"}`},
		{name: "password without username", url: target, configuration: valid, secret: `{"password":"hunter2"}`},
		{name: "empty password", url: target, configuration: valid, secret: `{"username":"olp","password":""}`},
		{name: "null username", url: target, configuration: valid, secret: `{"username":null,"password":"hunter2"}`},
		{name: "credential key case", url: target, configuration: valid, secret: `{"USERNAME":"olp","PASSWORD":"hunter2"}`},
		{name: "credentials extra key", url: target, configuration: valid, secret: `{"username":"olp","password":"hunter2","realm":"ops"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := openDestination(DestinationTypeEmail, test.url, test.configuration, test.secret); (err == nil) != test.ok {
				t.Fatalf("open() error = %v, want ok %t", err, test.ok)
			}
		})
	}
}

func TestOpenRejectsUnsupportedType(t *testing.T) {
	t.Parallel()
	if err := openDestination("sms", "https://hooks.example.com/olp", "", ""); err == nil {
		t.Fatal("open() accepted an unsupported destination type")
	}
}

type capturedRequest struct {
	uri, contentType, signature string
	body                        []byte
}

func captureServer(t *testing.T, respond func(w http.ResponseWriter, body []byte)) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	requests := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- capturedRequest{uri: r.RequestURI, contentType: r.Header.Get("Content-Type"), signature: r.Header.Get(egress.SignatureHeader), body: body}
		respond(w, body)
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func noContent(w http.ResponseWriter, _ []byte) { w.WriteHeader(http.StatusNoContent) }

func TestWebhookSignsBodyWhenSecretIsSet(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, secret string
	}{{"signed", "signing-key"}, {"unsigned", ""}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server, requests := captureServer(t, noContent)
			if code := sendDestination(t.Context(), t, DestinationTypeWebhook, server.URL+"/olp", test.secret); code != "" {
				t.Fatalf("send() failure code %q", code)
			}
			got := <-requests
			want := make(http.Header)
			if test.secret != "" {
				egress.SignBody(want, []byte(test.secret), got.body)
			}
			if got.signature != want.Get(egress.SignatureHeader) {
				t.Errorf("signature = %q, want %q", got.signature, want.Get(egress.SignatureHeader))
			}
			if got.uri != "/olp" || got.contentType != "application/json" {
				t.Errorf("request = %s %s", got.uri, got.contentType)
			}
		})
	}
}

func TestChatPostsRenderedMessageToHook(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		typ        DestinationType
		titleField string
		fields     []string
	}{
		{DestinationTypeSlack, "text", []string{"blocks", "text"}},
		{DestinationTypeMsteams, "type", []string{"attachments", "type"}},
		{DestinationTypeDiscord, "content", []string{"allowed_mentions", "content", "embeds"}},
	} {
		t.Run(string(test.typ), func(t *testing.T) {
			t.Parallel()
			server, requests := captureServer(t, noContent)
			secret := `{"webhook_url":"` + server.URL + `/hooks/T/B?sig=abc"}`
			if code := sendDestination(t.Context(), t, test.typ, server.URL, secret); code != "" {
				t.Fatalf("send() failure code %q", code)
			}
			got := <-requests
			if got.uri != "/hooks/T/B?sig=abc" || got.contentType != "application/json" {
				t.Errorf("request = %s %s", got.uri, got.contentType)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(got.body, &body); err != nil {
				t.Fatal(err)
			}
			if keys := slices.Sorted(maps.Keys(body)); !slices.Equal(keys, test.fields) {
				t.Errorf("body fields = %v, want %v", keys, test.fields)
			}
			if test.typ != DestinationTypeMsteams && !bytes.Contains(body[test.titleField], []byte("worker.stale")) {
				t.Errorf("%s = %s, want the event title", test.titleField, body[test.titleField])
			}
		})
	}
}

func TestSendMapsFailuresToCodes(t *testing.T) {
	t.Parallel()
	status := func(code int) func(http.ResponseWriter, []byte) {
		return func(w http.ResponseWriter, _ []byte) { w.WriteHeader(code) }
	}
	redirect := func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}
	for _, test := range []struct {
		name    string
		respond func(http.ResponseWriter, []byte)
		code    Failure
	}{
		{"bad request", status(http.StatusBadRequest), http4xxCode},
		{"too many requests", status(http.StatusTooManyRequests), http4xxCode},
		{"server error", status(http.StatusInternalServerError), http5xxCode},
		{"unavailable", status(http.StatusServiceUnavailable), http5xxCode},
		{"redirect", redirect, redirectCode},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { test.respond(w, nil) }))
			t.Cleanup(server.Close)
			if code := sendDestination(t.Context(), t, DestinationTypeWebhook, server.URL+"/olp", ""); code != test.code {
				t.Fatalf("send() failure code %q, want %q", code, test.code)
			}
		})
	}
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if code := sendDestination(ctx, t, DestinationTypeWebhook, server.URL+"/olp", ""); code != TimeoutCode {
			t.Fatalf("send() failure code %q, want %q", code, TimeoutCode)
		}
	})
	t.Run("connection closed without response", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}))
		t.Cleanup(server.Close)
		if code := sendDestination(t.Context(), t, DestinationTypeWebhook, server.URL+"/olp", ""); code != NetworkCode {
			t.Fatalf("send() failure code %q, want %q", code, NetworkCode)
		}
	})
	t.Run("invalid destination", func(t *testing.T) {
		t.Parallel()
		if code := sendDestination(t.Context(), t, DestinationTypeWebhook, "https://hooks.example.com/olp#fragment", ""); code != invalidDestinationCode {
			t.Fatalf("send() failure code %q, want %q", code, invalidDestinationCode)
		}
	})
}
